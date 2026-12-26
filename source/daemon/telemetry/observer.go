package telemetry

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"go.vipengele.org/commons/redaction"
	"go.vipengele.org/daemon"
)

// Span names and attribute keys of the observer.
const (
	spanRunnerStart = "daemon.runner.start"
	spanRunnerStop  = "daemon.runner.stop"
	spanRunnerFail  = "daemon.runner.failure"
	spanReload      = "daemon.reload"
	spanUpdate      = "daemon.update"

	attrRunner  = "daemon.runner"
	attrRunners = "daemon.reload.runners"
	attrEvent   = "daemon.event"
	attrErrType = "error.type"
)

// observer is the daemon.Observer that turns a Supervisor's events into spans, each started and
// ended at the time of its events:
//
//   - daemon.runner.start, from a Runner's starting to its started or failed, or to its stopping when
//     the stop phase begins while it is still starting;
//   - daemon.runner.stop, from a Runner's stopping to the first stopped or failed event of the stop. A
//     Start failure the stop phase reads late is recorded on the stop span when Stop returned nil; when
//     Stop failed or panicked first, that failure ends the stop span and the late Start failure gets a
//     daemon.runner.failure span of its own;
//   - daemon.runner.failure, a span of no duration for a failure with no start or stop under way,
//     such as an exit before shutdown;
//   - daemon.reload, from a reload's started to its applied, rejected or failed, or to the stop phase
//     that interrupts it;
//   - daemon.update, a span of no duration for each Boot and Confirm of the update guard.
//
// A span carries the Runner's name as daemon.runner and the kind of the event that ended it as
// daemon.event. A failure, rejection or update error ends it with the Error status and, as error.type,
// the name of the daemon sentinel, *daemon.PanicError or context error the error wraps, else the type of
// the first error in its chain that is not a generic wrapper. With a redactor, the observer of a Setup
// given WithRedaction, the Error status description is the error's text redacted by it, the
// Redaction the tool's logger applies. The error is the one the Supervisor gives its observers,
// whose URL credentials it does not strip as it does in the log record, so a token in a URL query
// that no Pattern rule names is exported in the span though not in the record. Without one the
// status has no description and a span carries no error text, since nothing redacts it: the text
// stays in the log record the Supervisor writes for the event. A rejected reload has no description
// with a redactor either: its error may quote a configuration value that no redaction rule
// recognises, and the Supervisor's log record leaves that text out too.
// An event that ends a span none started is dropped, as a started that follows the stopping which
// ended its start span. Each span is a child of the span the context of
// its first event holds, if any.
//
// The Supervisor calls Observe on several goroutines and waits for it, so every call holds the lock
// only to update the open spans and never waits on an export: the tracer provider's batcher exports
// in the background.
type observer struct {
	tracer   trace.Tracer
	redactor *redaction.Redactor

	mu     sync.Mutex
	starts map[string]trace.Span
	stops  map[string]trace.Span
	reload trace.Span
}

// newObserver returns an observer emitting spans through tracer. A nil redactor keeps error text off
// every span; that of a rejected reload is kept off with any redactor.
func newObserver(tracer trace.Tracer, redactor *redaction.Redactor) *observer {
	return &observer{tracer: tracer, redactor: redactor, starts: map[string]trace.Span{}, stops: map[string]trace.Span{}}
}

// Observe starts or ends the span of e.
func (o *observer) Observe(ctx context.Context, e daemon.Event) {
	o.mu.Lock()
	defer o.mu.Unlock()

	switch e.Kind {
	case daemon.EventRunnerStarting:
		o.starts[e.Runner] = o.start(ctx, spanRunnerStart, e)
	case daemon.EventRunnerStarted:
		o.end(take(o.starts, e.Runner), e)
	case daemon.EventRunnerStopping:
		o.end(take(o.starts, e.Runner), e)
		o.end(o.reload, e)
		o.reload = nil
		o.stops[e.Runner] = o.start(ctx, spanRunnerStop, e)
	case daemon.EventRunnerStopped:
		o.end(take(o.stops, e.Runner), e)
	case daemon.EventRunnerFailed:
		s := take(o.stops, e.Runner)
		if s == nil {
			s = take(o.starts, e.Runner)
		}
		if s == nil {
			s = o.start(ctx, spanRunnerFail, e)
		}
		o.end(s, e)
	case daemon.EventReloadStarted:
		o.reload = o.start(ctx, spanReload, e)
	case daemon.EventReloadApplied, daemon.EventReloadRejected, daemon.EventReloadFailed:
		s := o.reload
		o.reload = nil
		if s != nil && e.Runner != "" {
			s.SetAttributes(attribute.String(attrRunner, e.Runner))
		}
		if s != nil && e.Runners != nil {
			s.SetAttributes(attribute.StringSlice(attrRunners, e.Runners))
		}
		o.end(s, e)
	case daemon.EventUpdateBooted, daemon.EventUpdateRolledBack, daemon.EventUpdateConfirmed:
		o.end(o.start(ctx, spanUpdate, e), e)
	}
}

// start starts the span name for e at e.Time.
func (o *observer) start(ctx context.Context, name string, e daemon.Event) trace.Span {
	var attrs []attribute.KeyValue
	if e.Runner != "" {
		attrs = append(attrs, attribute.String(attrRunner, e.Runner))
	}
	_, s := o.tracer.Start(ctx, name, trace.WithTimestamp(e.Time), trace.WithAttributes(attrs...))
	return s
}

// take removes and returns the span of runner in spans, nil when it has none.
func take(spans map[string]trace.Span, runner string) trace.Span {
	s := spans[runner]
	delete(spans, runner)
	return s
}

// end ends s at e.Time, recording e's kind, the errType of its error and, when o has a redactor and e
// is not a rejected reload, the error text it redacts as the Error status description. A nil s is
// ignored.
func (o *observer) end(s trace.Span, e daemon.Event) {
	if s == nil {
		return
	}
	s.SetAttributes(attribute.String(attrEvent, string(e.Kind)))
	if e.Err != nil {
		s.SetAttributes(attribute.String(attrErrType, errType(e.Err)))
		var description string
		if o.redactor != nil && e.Kind != daemon.EventReloadRejected {
			description = o.redactor.Text(e.Err.Error())
		}
		s.SetStatus(codes.Error, description)
	}
	s.End(trace.WithTimestamp(e.Time))
}

// errType names err without its text. It returns the name of the first daemon sentinel err wraps, else
// *daemon.PanicError, context.DeadlineExceeded or context.Canceled, else the type of the first error in
// the chain that is not a generic wrapper (errors.New, fmt.Errorf and errors.Join results), following a
// joined or multiply wrapped error through its first error only. A chain of generic errors only is named
// by the type of err itself. ErrStopTimeout is checked first because the stop error also wraps the
// Runner's own error.
func errType(err error) string {
	for _, s := range []struct {
		err  error
		name string
	}{
		{daemon.ErrStopTimeout, "daemon.ErrStopTimeout"},
		{daemon.ErrStartTimeout, "daemon.ErrStartTimeout"},
		{daemon.ErrReloadTimeout, "daemon.ErrReloadTimeout"},
		{daemon.ErrRunnerExited, "daemon.ErrRunnerExited"},
		{daemon.ErrRestartRequired, "daemon.ErrRestartRequired"},
		{daemon.ErrAlreadyRan, "daemon.ErrAlreadyRan"},
		{daemon.ErrAlreadyRunning, "daemon.ErrAlreadyRunning"},
		{daemon.ErrNilFunc, "daemon.ErrNilFunc"},
		{daemon.ErrNilServer, "daemon.ErrNilServer"},
		{daemon.ErrNilListener, "daemon.ErrNilListener"},
		{daemon.ErrNoCertificate, "daemon.ErrNoCertificate"},
	} {
		if errors.Is(err, s.err) {
			return s.name
		}
	}
	if errors.As(err, new(*daemon.PanicError)) {
		return "*daemon.PanicError"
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
