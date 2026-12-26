package telemetry

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.vipengele.org/commons/execctx"
	"go.vipengele.org/commons/redaction"
	"go.vipengele.org/daemon"
	"go.vipengele.org/host"
	"go.vipengele.org/httpserver"
)

func newRecordedObserver() (*observer, *tracetest.SpanRecorder) {
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	return newObserver(tp.Tracer(scopeName), nil), rec
}

func attrOf(s sdktrace.ReadOnlySpan, key string) attribute.Value {
	for _, kv := range s.Attributes() {
		if string(kv.Key) == key {
			return kv.Value
		}
	}
	return attribute.Value{}
}

func TestObserverTurnsEventsIntoSpans(t *testing.T) {
	o, rec := newRecordedObserver()
	t0 := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
	boom := errors.New("boom")

	for _, e := range []host.Event{
		{Kind: host.EventMemberStarting, Member: "a", Time: at(0)},
		{Kind: host.EventMemberStarted, Member: "a", Time: at(1)},
		{Kind: host.EventMemberStarting, Member: "b", Time: at(1)},
		{Kind: host.EventMemberFailed, Member: "b", Err: boom, Time: at(2)},
		{Kind: host.EventReloadStarted, Time: at(3)},
		{Kind: host.EventReloadApplied, Members: []string{"a"}, Time: at(4)},
		{Kind: host.EventReloadStarted, Time: at(5)},
		{Kind: host.EventReloadRejected, Err: boom, Time: at(6)},
		{Kind: host.EventUpdateConfirmed, Time: at(7)},
		{Kind: host.EventMemberFailed, Member: "a", Err: boom, Time: at(8)},
		{Kind: host.EventMemberStopping, Member: "a", Time: at(9)},
		{Kind: host.EventMemberStopped, Member: "a", Time: at(10)},
		// Ends no span: none was started for it.
		{Kind: host.EventMemberStopped, Member: "c", Time: at(11)},
	} {
		o.Observe(t.Context(), e)
	}

	type want struct {
		name, member, event string
		start, end          int
		failed              bool
	}
	wants := []want{
		{spanMemberStart, "a", string(host.EventMemberStarted), 0, 1, false},
		{spanMemberStart, "b", string(host.EventMemberFailed), 1, 2, true},
		{spanReload, "", string(host.EventReloadApplied), 3, 4, false},
		{spanReload, "", string(host.EventReloadRejected), 5, 6, true},
		{spanUpdate, "", string(host.EventUpdateConfirmed), 7, 7, false},
		{spanMemberFail, "a", string(host.EventMemberFailed), 8, 8, true},
		{spanMemberStop, "a", string(host.EventMemberStopped), 9, 10, false},
	}

	ended := rec.Ended()
	if len(ended) != len(wants) {
		t.Fatalf("%d spans ended, want %d", len(ended), len(wants))
	}
	if n := len(rec.Started()); n != len(wants) {
		t.Errorf("%d spans started, want %d", n, len(wants))
	}
	for i, w := range wants {
		s := ended[i]
		t.Run(fmt.Sprintf("%d %s", i, w.name), func(t *testing.T) {
			if s.Name() != w.name {
				t.Errorf("name = %q, want %q", s.Name(), w.name)
			}
			if got := attrOf(s, attrMember).AsString(); got != w.member {
				t.Errorf("%s = %q, want %q", attrMember, got, w.member)
			}
			if got := attrOf(s, attrEvent).AsString(); got != w.event {
				t.Errorf("%s = %q, want %q", attrEvent, got, w.event)
			}
			if !s.StartTime().Equal(at(w.start)) || !s.EndTime().Equal(at(w.end)) {
				t.Errorf("span from %v to %v, want %v to %v", s.StartTime(), s.EndTime(), at(w.start), at(w.end))
			}
			if failed := s.Status().Code == codes.Error; failed != w.failed {
				t.Errorf("status %v, want failed=%v", s.Status(), w.failed)
			}
		})
	}
	if got := attrOf(ended[2], attrMembers).AsStringSlice(); len(got) != 1 || got[0] != "a" {
		t.Errorf("%s = %q, want [a]", attrMembers, got)
	}
}

// The Error status description of a span is the error text its redactor redacts, and empty when the
// observer has no redactor; error.type is set either way.
func TestObserverStatusDescriptionIsTheRedactedErrorText(t *testing.T) {
	const secret = "bearer-secret-token-5678"
	failure := host.Event{
		Kind: host.EventMemberFailed, Member: "a", Time: time.Now(),
		Err: fmt.Errorf("call upstream: Authorization: Bearer %s", secret),
	}

	tests := []struct {
		name     string
		redactor *redaction.Redactor
		want     string
	}{
		{"no redactor", nil, ""},
		{"redactor", redaction.New(redaction.NewRedaction().HTTP()), "call upstream: Authorization: [REDACTED:credential]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := tracetest.NewSpanRecorder()
			tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
			newObserver(tp.Tracer(scopeName), tt.redactor).Observe(t.Context(), failure)

			ended := rec.Ended()
			if len(ended) != 1 {
				t.Fatalf("%d spans ended, want 1", len(ended))
			}
			st := ended[0].Status()
			if st.Code != codes.Error || st.Description != tt.want {
				t.Errorf("status = %v %q, want Error %q", st.Code, st.Description, tt.want)
			}
			if got := attrOf(ended[0], attrErrType).AsString(); got != "*errors.errorString" {
				t.Errorf("%s = %q, want *errors.errorString", attrErrType, got)
			}
		})
	}
}

// The error of a rejected reload may quote a configuration value the redactor has no rule for, so its
// span has the Error status and error.type and never the text. A failed reload keeps its redacted text.
func TestObserverKeepsTheErrorTextOfARejectedReloadOffItsSpan(t *testing.T) {
	const secret = "s3cr3t"
	err := fmt.Errorf("password %s is too short, Authorization: Bearer token-5678", secret)

	tests := []struct {
		kind host.EventKind
		want string
	}{
		{host.EventReloadRejected, ""},
		{host.EventReloadFailed, "password " + secret + " is too short, Authorization: [REDACTED:credential]"},
	}
	for _, tt := range tests {
		t.Run(string(tt.kind), func(t *testing.T) {
			rec := tracetest.NewSpanRecorder()
			tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
			o := newObserver(tp.Tracer(scopeName), redaction.New(redaction.NewRedaction().HTTP()))
			o.Observe(t.Context(), host.Event{Kind: host.EventReloadStarted, Time: time.Now()})
			o.Observe(t.Context(), host.Event{Kind: tt.kind, Err: err, Time: time.Now()})

			ended := rec.Ended()
			if len(ended) != 1 {
				t.Fatalf("%d spans ended, want 1", len(ended))
			}
			s := ended[0]
			if st := s.Status(); st.Code != codes.Error || st.Description != tt.want {
				t.Errorf("status = %v %q, want Error %q", st.Code, st.Description, tt.want)
			}
			if got := attrOf(s, attrErrType).AsString(); got != errType(err) {
				t.Errorf("%s = %q, want %q", attrErrType, got, errType(err))
			}
			if len(s.Events()) != 0 {
				t.Errorf("span events = %v, want none", s.Events())
			}
			if attrs := fmt.Sprint(s.Attributes()); strings.Contains(attrs, secret) {
				t.Errorf("attributes = %s, want no error text", attrs)
			}
		})
	}
}

// A reload span carries the member of the event that ends it, and no member attribute when that event
// names none.
func TestObserverReloadSpanCarriesTheMemberOfTheEndingEvent(t *testing.T) {
	o, rec := newRecordedObserver()
	now := time.Now()
	for _, e := range []host.Event{
		{Kind: host.EventReloadStarted, Time: now},
		{Kind: host.EventReloadFailed, Member: "a", Err: errors.New("boom"), Time: now},
		{Kind: host.EventReloadStarted, Time: now},
		{Kind: host.EventReloadApplied, Time: now},
	} {
		o.Observe(t.Context(), e)
	}

	ended := rec.Ended()
	if len(ended) != 2 {
		t.Fatalf("%d spans ended, want 2", len(ended))
	}
	if got := attrOf(ended[0], attrMember); got.Type() != attribute.STRING || got.AsString() != "a" {
		t.Errorf("failed reload %s = %v, want %q", attrMember, got.String(), "a")
	}
	if got := attrOf(ended[1], attrMember); got.Type() != attribute.EMPTY {
		t.Errorf("applied reload has %s = %q, want none", attrMember, got.String())
	}
}

func TestObserverIsSafeForConcurrentUse(t *testing.T) {
	o, rec := newRecordedObserver()
	const members = 32

	var wg sync.WaitGroup
	for i := range members {
		name := fmt.Sprintf("r%d", i)
		wg.Go(func() {
			for _, k := range []host.EventKind{
				host.EventMemberStarting, host.EventMemberStarted,
				host.EventMemberStopping, host.EventMemberStopped,
			} {
				o.Observe(t.Context(), host.Event{Kind: k, Member: name, Time: time.Now()})
			}
		})
	}
	wg.Wait()

	if got := len(rec.Ended()); got != 2*members {
		t.Errorf("%d spans ended, want %d", got, 2*members)
	}
}

func TestErrType(t *testing.T) {
	cause := errors.New("secret")
	var noErr error
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"stop timeout", fmt.Errorf("host: %q: %w: %w", "r", host.ErrStopTimeout, cause), "host.ErrStopTimeout"},
		{"start timeout", fmt.Errorf("wrap: %w", host.ErrStartTimeout), "host.ErrStartTimeout"},
		{"panic", fmt.Errorf("wrap: %w", &host.PanicError{Value: "boom"}), "*host.PanicError"},
		{"wrapper type over a generic cause", fmt.Errorf("wrap: %w", &url.Error{Op: "Get", URL: "http://x", Err: cause}), "*url.Error"},
		{"url error", fmt.Errorf("wrap: %w", &url.Error{Op: "Get", URL: "http://x"}), "*url.Error"},
		{"reload timeout", fmt.Errorf("host: %q: %w", "r", daemon.ErrReloadTimeout), "daemon.ErrReloadTimeout"},
		{"service exited", fmt.Errorf("host: %q: %w", "r", host.ErrServiceExited), "host.ErrServiceExited"},
		{"restart required", fmt.Errorf("host: %q: %w", "r", daemon.ErrRestartRequired), "daemon.ErrRestartRequired"},
		{"group started", fmt.Errorf("host: %q: %w", "r", host.ErrGroupStarted), "host.ErrGroupStarted"},
		{"already running", fmt.Errorf("host: %q: %w", "r", daemon.ErrAlreadyRunning), "daemon.ErrAlreadyRunning"},
		{"nil func", fmt.Errorf("host: %q: %w", "r", host.ErrNilFunc), "host.ErrNilFunc"},
		{"nil server", fmt.Errorf("host: %q: %w", "r", httpserver.ErrNilServer), "httpserver.ErrNilServer"},
		{"nil listener", fmt.Errorf("host: %q: %w", "r", httpserver.ErrNilListener), "httpserver.ErrNilListener"},
		{"no certificate", fmt.Errorf("host: %q: %w", "r", httpserver.ErrNoCertificate), "httpserver.ErrNoCertificate"},
		{"joined sentinels", errors.Join(host.ErrStopTimeout, daemon.ErrRestartRequired), "host.ErrStopTimeout"},
		{"canceled", fmt.Errorf("wrap: %w", context.Canceled), "context.Canceled"},
		{"deadline exceeded", fmt.Errorf("wrap: %w", context.DeadlineExceeded), "context.DeadlineExceeded"},
		{"op error", fmt.Errorf("x: %w", &net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}), "*net.OpError"},
		{"join with typed first", errors.Join(&url.Error{Op: "Get", URL: "http://x"}, errors.New("b")), "*url.Error"},
		{"join with generic first", errors.Join(errors.New("a"), &url.Error{Op: "Get", URL: "http://x"}), "*errors.joinError"},
		{"multiple wrap with typed first", fmt.Errorf("%w: %w", &url.Error{Op: "Get", URL: "http://x"}, errors.New("b")), "*url.Error"},
		{"generic wrap", fmt.Errorf("a: %w", errors.New("b")), "*fmt.wrapError"},
		{"generic error", errors.New("b"), "*errors.errorString"},
		{"multiple wrap of nil errors only", fmt.Errorf("%w %w", noErr, noErr), "*fmt.wrapErrors"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := errType(tt.err); got != tt.want {
				t.Errorf("errType = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestObserverGivesALateStartFailureItsOwnSpanWhenStopFailedFirst(t *testing.T) {
	o, rec := newRecordedObserver()
	t0 := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }

	for _, e := range []host.Event{
		{Kind: host.EventMemberStarting, Member: "a", Time: at(0)},
		{Kind: host.EventMemberStopping, Member: "a", Time: at(1)},
		{Kind: host.EventMemberFailed, Member: "a", Time: at(2), Err: fmt.Errorf("stop: %w", host.ErrStopTimeout)},
		{Kind: host.EventMemberFailed, Member: "a", Time: at(3), Err: &url.Error{Op: "Get", URL: "http://x"}},
	} {
		o.Observe(t.Context(), e)
	}

	type want struct {
		name    string
		end     int
		errType string
	}
	wants := []want{
		{spanMemberStart, 1, ""},
		{spanMemberStop, 2, "host.ErrStopTimeout"},
		{spanMemberFail, 3, "*url.Error"},
	}
	ended := rec.Ended()
	if len(ended) != len(wants) {
		t.Fatalf("%d spans ended, want %d", len(ended), len(wants))
	}
	for i, w := range wants {
		s := ended[i]
		if s.Name() != w.name || !s.EndTime().Equal(at(w.end)) {
			t.Errorf("span %d = %s ended %v, want %s ended %v", i, s.Name(), s.EndTime(), w.name, at(w.end))
		}
		if failed := s.Status().Code == codes.Error; failed != (w.errType != "") {
			t.Errorf("span %d (%s) status %v, want failed=%v", i, s.Name(), s.Status(), w.errType != "")
		}
		if got := attrOf(s, attrErrType).AsString(); got != w.errType {
			t.Errorf("span %d (%s) %s = %q, want %q", i, s.Name(), attrErrType, got, w.errType)
		}
	}
}

func TestObserverEndsSpansTheStopPhaseInterrupts(t *testing.T) {
	o, rec := newRecordedObserver()
	t0 := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }

	for _, e := range []host.Event{
		{Kind: host.EventMemberStarting, Member: "a", Time: at(0)},
		{Kind: host.EventReloadStarted, Time: at(1)},
		{Kind: host.EventMemberStopping, Member: "a", Time: at(2)},
		// Ends no span: the stopping ended the start span.
		{Kind: host.EventMemberStarted, Member: "a", Time: at(3)},
		{Kind: host.EventMemberStopped, Member: "a", Time: at(4)},
	} {
		o.Observe(t.Context(), e)
	}

	type want struct {
		name, event string
		start, end  int
	}
	wants := []want{
		{spanMemberStart, string(host.EventMemberStopping), 0, 2},
		{spanReload, string(host.EventMemberStopping), 1, 2},
		{spanMemberStop, string(host.EventMemberStopped), 2, 4},
	}
	ended := rec.Ended()
	if len(ended) != len(wants) || len(rec.Started()) != len(wants) {
		t.Fatalf("%d spans ended and %d started, want %d of each", len(ended), len(rec.Started()), len(wants))
	}
	for i, w := range wants {
		s := ended[i]
		if s.Name() != w.name || attrOf(s, attrEvent).AsString() != w.event ||
			!s.StartTime().Equal(at(w.start)) || !s.EndTime().Equal(at(w.end)) {
			t.Errorf("span %d = %s %q from %v to %v, want %s %q from %v to %v", i, s.Name(),
				attrOf(s, attrEvent).AsString(), s.StartTime(), s.EndTime(), w.name, w.event, at(w.start), at(w.end))
		}
	}
}

// A name is unique only within a Group or Host, so events of members that share one are paired by the
// execution context they carry, whatever order they interleave in.
func TestObserverKeepsMembersThatShareANameApart(t *testing.T) {
	o, rec := newRecordedObserver()
	outer, done := execctx.Child(t.Context())
	defer done()
	inner, done := execctx.Child(outer)
	defer done()
	t0 := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }

	for i, ev := range []struct {
		ctx  context.Context
		kind host.EventKind
	}{
		{outer, host.EventMemberStarting},
		{inner, host.EventMemberStarting},
		{outer, host.EventMemberStarted},
		{inner, host.EventMemberStarted},
		{outer, host.EventMemberStopping},
		{inner, host.EventMemberStopping},
		{outer, host.EventMemberStopped},
		{inner, host.EventMemberStopped},
	} {
		o.Observe(ev.ctx, host.Event{Kind: ev.kind, Member: "a", Time: at(i)})
	}

	wants := [][2]int{{0, 2}, {1, 3}, {4, 6}, {5, 7}}
	ended := rec.Ended()
	if len(ended) != len(wants) {
		t.Fatalf("%d spans ended, want %d", len(ended), len(wants))
	}
	for i, w := range wants {
		s := ended[i]
		if !s.StartTime().Equal(at(w[0])) || !s.EndTime().Equal(at(w[1])) {
			t.Errorf("span %d = %s from %v to %v, want %v to %v", i, s.Name(), s.StartTime(), s.EndTime(), at(w[0]), at(w[1]))
		}
	}
}
