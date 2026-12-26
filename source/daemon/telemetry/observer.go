package telemetry

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"go.vipengele.org/commons/execctx"
	"go.vipengele.org/commons/redaction"
	"go.vipengele.org/daemon"
	"go.vipengele.org/daemon/internal/urlredact"
	"go.vipengele.org/host"
	"go.vipengele.org/httpserver"
)

// Span names and attribute keys of the observer.
const (
	spanMemberStart = "daemon.member.start"
	spanMemberStop  = "daemon.member.stop"
	spanMemberFail  = "daemon.member.failure"
	spanReload      = "daemon.reload"
	spanUpdate      = "daemon.update"

	attrMember  = "daemon.member"
	attrMembers = "daemon.reload.members"
	attrEvent   = "daemon.event"
	attrErrType = "error.type"
)

// observer turns a Host's events into spans, each started and ended at the time of its events:
//
//   - daemon.member.start, from a member's starting to its started or failed, or to its stopping when
//     the stop phase begins while it is still starting;
//   - daemon.member.stop, from a member's stopping to the first stopped or failed event of the stop. A
//     Start failure the stop phase reads late is recorded on the stop span when Stop returned nil; when
//     Stop failed or panicked first, that failure ends the stop span and the late Start failure gets a
//     daemon.member.failure span of its own;
//   - daemon.member.failure, a span of no duration for a failure with no start or stop under way,
//     such as an exit before the stop phase;
//   - daemon.reload, from a reload's started to its applied, rejected or failed, or to the stop phase
//     that interrupts it;
//   - daemon.update, a span of no duration for each Boot and Confirm of the update guard.
//
// Members of a Group are observed as the Host's own are. A name is unique only within the Group or
// Host that holds the member, so a member's events are told apart by the name together with the
// execution context they carry, which each Group and Host has one of.
//
// A span carries the member's name as daemon.member and the kind of the event that ended it as
// daemon.event. A failure, rejection or update error ends it with the Error status and, as
// error.type, the name of the sentinel, *host.PanicError or context error the error wraps, else the
// type of the first error in its chain that is not a generic wrapper. With a redactor, the observer
// of a Setup given WithRedaction, the Error status description is the error's text as
// urlredact.Error gives it, redacted by the Redaction the tool's logger applies: the Host gives its
// observers the error with any URL credentials left in, and a Redaction has no rule for those.
// Without a redactor the status has no description and a span carries no error text, since nothing
// redacts it. A rejected reload has no description with a redactor either: its error may quote a
// configuration value that no redaction rule recognises. An event that ends a span none started is
// dropped, as a started that follows the stopping which ended its start span. Each span is a child
// of the span the context of its first event holds, if any.
//
// The Host calls Observe on several goroutines and waits for it, so every call holds the lock
// only to update the open spans and never waits on an export: the tracer provider's batcher exports
// in the background.
type observer struct {
	tracer   trace.Tracer
	redactor *redaction.Redactor

	mu     sync.Mutex
	starts map[memberKey]trace.Span
	stops  map[memberKey]trace.Span
	reload trace.Span
}

// memberKey identifies a member across its events: node is the ID of the execution context of the
// Group or Host that holds it.
type memberKey struct{ node, name string }

// newObserver returns an observer emitting spans through tracer. A nil redactor keeps error text off
// every span; that of a rejected reload is kept off with any redactor.
func newObserver(tracer trace.Tracer, redactor *redaction.Redactor) *observer {
	return &observer{tracer: tracer, redactor: redactor, starts: map[memberKey]trace.Span{}, stops: map[memberKey]trace.Span{}}
}

// Observe starts or ends the span of e.
func (o *observer) Observe(ctx context.Context, e host.Event) {
	o.mu.Lock()
	defer o.mu.Unlock()

	key := memberKey{execctx.ID(ctx), e.Member}
	switch e.Kind {
	case host.EventMemberStarting:
		o.starts[key] = o.start(ctx, spanMemberStart, e)
	case host.EventMemberStarted:
		o.end(take(o.starts, key), e)
	case host.EventMemberStopping:
		o.end(take(o.starts, key), e)
		o.end(o.reload, e)
		o.reload = nil
		o.stops[key] = o.start(ctx, spanMemberStop, e)
	case host.EventMemberStopped:
		o.end(take(o.stops, key), e)
	case host.EventMemberFailed:
		s := take(o.stops, key)
		if s == nil {
			s = take(o.starts, key)
		}
		if s == nil {
			s = o.start(ctx, spanMemberFail, e)
		}
		o.end(s, e)
	case host.EventReloadStarted:
		o.reload = o.start(ctx, spanReload, e)
	case host.EventReloadApplied, host.EventReloadRejected, host.EventReloadFailed:
		s := o.reload
		o.reload = nil
		if s != nil && e.Member != "" {
			s.SetAttributes(attribute.String(attrMember, e.Member))
		}
		if s != nil && e.Members != nil {
			s.SetAttributes(attribute.StringSlice(attrMembers, e.Members))
		}
		o.end(s, e)
	case host.EventUpdateBooted, host.EventUpdateRolledBack, host.EventUpdateConfirmed:
		o.end(o.start(ctx, spanUpdate, e), e)
	}
}

// start starts the span name for e at e.Time.
func (o *observer) start(ctx context.Context, name string, e host.Event) trace.Span {
	var attrs []attribute.KeyValue
	if e.Member != "" {
		attrs = append(attrs, attribute.String(attrMember, e.Member))
	}
	_, s := o.tracer.Start(ctx, name, trace.WithTimestamp(e.Time), trace.WithAttributes(attrs...))
	return s
}

// take removes and returns the span of key in spans, nil when it has none.
func take(spans map[memberKey]trace.Span, key memberKey) trace.Span {
	s := spans[key]
	delete(spans, key)
	return s
}

// end ends s at e.Time, recording e's kind, the errType of its error and, when o has a redactor and
// e is not a rejected reload, the error text without URL credentials, redacted by it, as the Error
// status description. A nil s is ignored.
func (o *observer) end(s trace.Span, e host.Event) {
	if s == nil {
		return
	}
	s.SetAttributes(attribute.String(attrEvent, string(e.Kind)))
	if e.Err != nil {
		s.SetAttributes(attribute.String(attrErrType, errType(e.Err)))
		var description string
		if o.redactor != nil && e.Kind != host.EventReloadRejected {
			description = o.redactor.Text(urlredact.Error(e.Err).Error())
		}
		s.SetStatus(codes.Error, description)
	}
	s.End(trace.WithTimestamp(e.Time))
}

// errType names err without its text. It returns the name of the first sentinel of daemon, host or
// httpserver err wraps, else *host.PanicError, context.DeadlineExceeded or context.Canceled, else the type of the first error in
// the chain that is not a generic wrapper (errors.New, fmt.Errorf and errors.Join results), following a
// joined or multiply wrapped error through its first error only. A chain of generic errors only is named
// by the type of err itself. host.ErrStopTimeout is checked first because the stop error also wraps
// the member's own error.
func errType(err error) string {
	for _, s := range []struct {
		err  error
		name string
	}{
		{host.ErrStopTimeout, "host.ErrStopTimeout"},
		{host.ErrStartTimeout, "host.ErrStartTimeout"},
		{daemon.ErrReloadTimeout, "daemon.ErrReloadTimeout"},
		{host.ErrServiceExited, "host.ErrServiceExited"},
		{daemon.ErrRestartRequired, "daemon.ErrRestartRequired"},
		{host.ErrGroupStarted, "host.ErrGroupStarted"},
		{daemon.ErrAlreadyRunning, "daemon.ErrAlreadyRunning"},
		{host.ErrNilFunc, "host.ErrNilFunc"},
		{httpserver.ErrNilServer, "httpserver.ErrNilServer"},
		{httpserver.ErrNilListener, "httpserver.ErrNilListener"},
		{httpserver.ErrNoCertificate, "httpserver.ErrNoCertificate"},
	} {
		if errors.Is(err, s.err) {
			return s.name
		}
	}
	if errors.As(err, new(*host.PanicError)) {
		return "*host.PanicError"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "context.DeadlineExceeded"
	}
	if errors.Is(err, context.Canceled) {
		return "context.Canceled"
	}
	for e := err; e != nil; {
		switch name := fmt.Sprintf("%T", e); name {
		case "*errors.errorString", "*fmt.wrapError", "*fmt.wrapErrors", "*errors.joinError":
		default:
			return name
		}
		switch u := e.(type) {
		case interface{ Unwrap() error }:
			e = u.Unwrap()
		case interface{ Unwrap() []error }:
			e = nil
			if errs := u.Unwrap(); len(errs) > 0 {
				e = errs[0]
			}
		default:
			e = nil
		}
	}
	return fmt.Sprintf("%T", err)
}
