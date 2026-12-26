package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"

	"go.vipengele.org/cli/spec/paths"
	"go.vipengele.org/commons/execctx"
	"go.vipengele.org/commons/logging"
	"go.vipengele.org/host"
)

// hostEvents is the ordered record of the Events a Host gave it.
type hostEvents struct {
	mu     sync.Mutex
	events []host.Event
}

func (o *hostEvents) Observe(_ context.Context, e host.Event) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.events = append(o.events, e)
}

// of returns the events of any of kinds, in order.
func (o *hostEvents) of(kinds ...host.EventKind) []host.Event {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(o.events), func(e host.Event) bool { return !slices.Contains(kinds, e.Kind) })
}

// stops returns the names of the members in the order they were stopped.
func (o *hostEvents) stops() []string {
	var names []string
	for _, e := range o.of(host.EventMemberStopping) {
		names = append(names, e.Member)
	}
	return names
}

// reloadEvents returns the reload events.
func (o *hostEvents) reloadEvents() []host.Event {
	return o.of(host.EventReloadStarted, host.EventReloadApplied, host.EventReloadRejected, host.EventReloadFailed)
}

// reloadMember is a member that implements Reloader[T]. Reload records itself on log and returns
// what onReload does, when that is set.
type reloadMember[T any] struct {
	*hosted
	log      *reloadLog[T]
	onReload func(context.Context) error

	// onDone, when set, is called by Done.
	onDone func()
}

func newReloadMember[T any](name string, log *reloadLog[T]) *reloadMember[T] {
	return &reloadMember[T]{hosted: newHosted(name), log: log}
}

func (m *reloadMember[T]) Reload(ctx context.Context, cfg T) error {
	m.log.add(m.name, cfg)
	if m.onReload == nil {
		return nil
	}
	return m.onReload(ctx)
}

func (m *reloadMember[T]) Done() <-chan struct{} {
	if m.onDone != nil {
		m.onDone()
	}
	return m.hosted.Done()
}

// reloadBench is a Host with the companion of UseReload, whose subscription the test holds, on a
// manual clock and in a synctest bubble.
type reloadBench struct {
	*hostRun
	h      *host.Host
	c      *reloadCompanion
	clock  *manualClock
	events *hostEvents
	logs   *capturedLog

	// subscribed receives each subscription, and unsubscribed the names of the members stopped before
	// each cancellation of one.
	subscribed   chan []os.Signal
	unsubscribed chan []string
}

func newReloadBench[T any](t *testing.T, load func(context.Context) (T, error), opts ...host.Option) *reloadBench {
	t.Helper()
	b := &reloadBench{
		clock: newManualClock(), events: &hostEvents{},
		subscribed: make(chan []os.Signal, 2), unsubscribed: make(chan []string, 2),
	}
	logs, logger := newCapture()
	b.logs = logs
	b.h = newTestHost(t, append([]host.Option{
		host.WithClock(b.clock), host.WithObserver(b.events), host.WithLogger(logger),
	}, opts...)...)
	UseReload(b.h, load)
	b.c = b.h.Members()[0].(*reloadCompanion)
	b.c.notify = func(_ chan<- os.Signal, sig ...os.Signal) { b.subscribed <- sig }
	b.c.unnotify = func(chan<- os.Signal) { b.unsubscribed <- b.events.stops() }
	return b
}

// start runs the Host with members, up to every goroutine waiting.
func (b *reloadBench) start(t *testing.T, members ...host.Service) {
	t.Helper()
	b.h.Add(members...)
	b.hostRun = runHost(t, b.h)
	synctest.Wait()
}

// hangup delivers a SIGHUP as the signal package does and waits for every goroutine to wait.
func (b *reloadBench) hangup() {
	hangup(subscription{ch: b.c.hangup})
	synctest.Wait()
}

// running fails the test when the Host stops.
func (b *reloadBench) running(t *testing.T) {
	t.Helper()
	if got := b.events.of(host.EventStopping); len(got) != 0 {
		t.Error("the Host stops, want it running")
	}
}

// failedReload fails the test unless one record with msg and one EventReloadFailed name member and
// err holds the error of both.
func (b *reloadBench) failedReload(t *testing.T, msg, member string, err error) {
	t.Helper()
	records := recordsNamed(b.logs, msg)
	if len(records) != 1 || records[0].level != slog.LevelError || records[0].attrs["member"].String() != member {
		t.Errorf("%q records = %v, want one Error naming %s", msg, records, member)
	}
	if got := roundRecords(b.logs); len(got) != 0 {
		t.Errorf("round records = %v, want none", got)
	}
	events := b.events.of(host.EventReloadFailed)
	if len(events) != 1 || events[0].Member != member || !errors.Is(err, events[0].Err) {
		t.Errorf("reload failed events = %+v, want one of %s with the error of Run (%v)", events, member, err)
	}
}

func TestUseReloadARejectedConfigurationKeepsItsErrorOutOfTheLog(t *testing.T) {
	const secret = "s3cr3t"
	cause := errors.New("password " + secret + " is too short")
	synctest.Test(t, func(t *testing.T) {
		b := newReloadBench(t, func(context.Context) (int, error) { return 0, cause })
		b.start(t, newReloadMember("a", &reloadLog[int]{}))
		b.hangup()

		got := roundRecords(b.logs)
		if len(got) != 1 || got[0].level != slog.LevelWarn || got[0].msg != msgReloadRejected {
			t.Fatalf("round records = %v, want one Warn %q", got, msgReloadRejected)
		}
		if all := logText(b.logs); strings.Contains(all, secret) {
			t.Errorf("records = %s, want no configuration value", all)
		}
		events := b.events.of(host.EventReloadRejected)
		if len(events) != 1 || !errors.Is(events[0].Err, cause) || !strings.Contains(events[0].Err.Error(), secret) {
			t.Errorf("reload rejected events = %+v, want the load's error", events)
		}
		b.cancel()
		b.check(t, nil)
	})
}

func TestUseReloadARejectedConfigurationIsLoggedWithItsCauseAndNoErrorText(t *testing.T) {
	for _, tt := range rejections() {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newReloadBench(t, tt.load)
				b.start(t, newReloadMember("a", &reloadLog[int]{}))
				b.hangup()
				b.clock.Advance(b.h.StartTimeout())
				synctest.Wait()
				checkRejection(t, b.logs, tt.want)
				b.cancel()
				b.check(t, nil)
			})
		})
	}
}

func seven(context.Context) (int, error) { return 7, nil }

func TestUseReloadANilLoadIsAStartFailure(t *testing.T) {
	h, a := newTestHost(t), newHosted("a")
	h.Add(a)
	UseReload[int](h, nil)
	if err := runHost(t, h).wait(t); err == nil || !strings.Contains(err.Error(), "load function must not be nil") {
		t.Errorf("Run = %v, want the nil load named", err)
	}
	a.checkCalls(t)
}

func TestUseReloadALoadThatFailsCallsNoMemberAndTheHostKeepsRunning(t *testing.T) {
	cause := errors.New("bad config")
	tests := []struct {
		name string
		load func(held <-chan struct{}) (int, error)
		is   error
		text string
	}{
		{name: "error", load: func(<-chan struct{}) (int, error) { return 0, cause }, is: cause},
		{name: "overrun", load: func(held <-chan struct{}) (int, error) { <-held; return 1, nil }, is: context.DeadlineExceeded},
		{name: "panic", load: func(<-chan struct{}) (int, error) { panic(cause) }, is: cause},
		{
			name: "panic with a value that is not an error",
			load: func(<-chan struct{}) (int, error) { panic("bad value") },
			text: "daemon: reload load panicked: bad value",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				held := make(chan struct{})
				log := &reloadLog[int]{}
				b := newReloadBench(t, func(context.Context) (int, error) { return tt.load(held) })
				b.start(t, newReloadMember("a", log))
				b.hangup()
				b.clock.Advance(b.h.StartTimeout())
				synctest.Wait()
				b.running(t)
				checkReloadCalls(t, log.all(), nil)

				got := roundRecords(b.logs)
				if len(got) != 1 || got[0].level != slog.LevelWarn || got[0].msg != msgReloadRejected {
					t.Fatalf("round records = %v, want one Warn %q", got, msgReloadRejected)
				}
				if e, ok := got[0].attrs["err"]; ok {
					t.Errorf("rejection record carries err %v, want none", e)
				}
				events := b.events.reloadEvents()
				if len(events) != 2 || events[0].Kind != host.EventReloadStarted || events[1].Kind != host.EventReloadRejected ||
					events[1].Member != "" {
					t.Fatalf("reload events = %+v, want started and rejected", events)
				}
				if err := events[1].Err; tt.is != nil && !errors.Is(err, tt.is) || tt.text != "" && err.Error() != tt.text {
					t.Errorf("rejection err = %v, want %v%s", err, tt.is, tt.text)
				}
				b.cancel()
				b.check(t, nil)
				close(held)
			})
		})
	}
}

func TestUseReloadOffersTheConfigToEveryReloaderInStartOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var ids []string
		record := func(ctx context.Context) error { ids = append(ids, execctx.CorrelationID(ctx)); return nil }
		cfg := 7
		b := newReloadBench(t, func(ctx context.Context) (int, error) { return cfg, record(ctx) })
		log := &reloadLog[int]{}
		member := func(name string) *reloadMember[int] {
			m := newReloadMember(name, log)
			m.onReload = record
			return m
		}
		last, first := member("last"), member("first")
		b.start(t,
			orderedReloader{last, 2},
			newHosted("plain"),
			host.NewGroup("group", orderedReloader{member("inner second"), 1}, member("inner first")),
			orderedReloader{first, -1},
			newReloadMember("other type", &reloadLog[string]{}),
		)

		b.hangup()
		cfg = 8
		b.hangup()
		names := []string{"first", "inner first", "inner second", "last"}
		var want []reloadCall[int]
		for _, cfg := range []int{7, 8} {
			for _, name := range names {
				want = append(want, reloadCall[int]{name, cfg})
			}
		}
		checkReloadCalls(t, log.all(), want)
		b.running(t)

		records := roundRecords(b.logs)
		if len(records) != 2 {
			t.Fatalf("round records = %v, want two", records)
		}
		for _, r := range records {
			if r.level != slog.LevelInfo || r.msg != msgReloadApplied || r.attrs["members"].String() != fmt.Sprint(names) {
				t.Errorf("round record = %v %q %v, want Info %q of %v", r.level, r.msg, r.attrs, msgReloadApplied, names)
			}
		}
		events := b.events.reloadEvents()
		if len(events) != 4 || events[2].Kind != host.EventReloadStarted || events[3].Kind != host.EventReloadApplied ||
			!slices.Equal(events[3].Members, names) {
			t.Errorf("reload events = %+v, want started and applied by %v, twice", events, names)
		}
		// Each round is one operation: the load and the four Reloads.
		if len(ids) != 10 || ids[0] == "" || ids[0] == ids[5] ||
			len(slices.Compact(slices.Clone(ids[:5]))) != 1 || len(slices.Compact(slices.Clone(ids[5:]))) != 1 {
			t.Errorf("correlation IDs = %q, want one for each round", ids)
		}
		b.cancel()
		b.check(t, nil)
	})
}

// orderedReloader is a reloadMember with an Order.
type orderedReloader struct {
	*reloadMember[int]
	order int
}

func (o orderedReloader) Order() int { return o.order }

func TestUseReloadListsTheMembersAsAJSONArray(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		out := &lockedBuffer{}
		b := newReloadBench(t, seven, host.WithLogger(logging.Wrap(slog.NewJSONHandler(out, nil), logging.HandlerOptions{})))
		log := &reloadLog[int]{}
		b.start(t, newReloadMember("a", log), newReloadMember("b", log))
		b.hangup()
		var record struct {
			Msg     string
			Members []string
		}
		if err := json.Unmarshal([]byte(out.String()), &record); err != nil {
			t.Fatalf("record %s: %v", out, err)
		}
		if record.Msg != msgReloadApplied || !slices.Equal(record.Members, []string{"a", "b"}) {
			t.Errorf("record = %+v, want %q of [a b]", record, msgReloadApplied)
		}
		b.cancel()
		b.check(t, nil)
	})
}

func TestUseReloadSkipsAMemberThatExited(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newReloadBench(t, seven, host.WithPanicPolicy(host.PanicIsolate))
		log := &reloadLog[int]{}
		w, isolated, exiting := newReloadMember("w", log), newReloadMember("isolated", log), newReloadMember("exiting", log)
		w.onReload = func(context.Context) error { exiting.exit(nil); return nil }
		b.start(t, w, isolated, exiting)
		isolated.exit(&host.PanicError{Member: "isolated", Value: "oops"})
		synctest.Wait()

		b.hangup()
		err := b.wait(t)
		if !errors.Is(err, host.ErrServiceExited) || !strings.Contains(err.Error(), `"exiting"`) {
			t.Errorf("Run = %v, want the exit of exiting", err)
		}
		checkReloadCalls(t, log.all(), []reloadCall[int]{{"w", 7}})
	})
}

func TestUseReloadAReloadThatFailsStopsTheHostUnderEitherPolicy(t *testing.T) {
	cause := errors.New("cannot apply")
	memberPanic := &host.PanicError{Member: "inner", Value: cause, Stack: []byte("inner stack")}
	tests := []struct {
		name     string
		onReload func(context.Context) error
		msg      string
		value    any    // of the *host.PanicError Run returns, nil for none
		stack    string // part of its Stack
		is       error
	}{
		{name: "error", onReload: func(context.Context) error { return cause }, msg: msgReloadFailed, is: cause},
		// A context error a Reload returns while neither the Host nor the round has ended is a failure
		// of its member, not an overrun.
		{
			name: "its own cancellation", msg: msgReloadFailed, is: context.Canceled,
			onReload: func(context.Context) error { return fmt.Errorf("fetching a secret: %w", context.Canceled) },
		},
		{
			name: "its own deadline", msg: msgReloadFailed, is: context.DeadlineExceeded,
			onReload: func(context.Context) error { return fmt.Errorf("fetching a secret: %w", context.DeadlineExceeded) },
		},
		{
			name: "panic", onReload: func(context.Context) error { panic("oops") },
			msg: msgMemberPanicked, value: "oops", stack: ").Reload",
		},
		{
			name: "an error holding a host.PanicError", onReload: func(context.Context) error { return fmt.Errorf("a: %w", memberPanic) },
			msg: msgMemberPanicked, value: cause, stack: "inner stack", is: cause,
		},
		{
			name: "a panic holding a host.PanicError in another", msg: msgMemberPanicked, value: cause, stack: "inner stack", is: cause,
			onReload: func(context.Context) error { panic(&host.PanicError{Member: "outer", Value: memberPanic}) },
		},
	}
	for policyName, policy := range map[string]host.PanicPolicy{"fail": host.PanicFail, "isolate": host.PanicIsolate} {
		for _, tt := range tests {
			t.Run(tt.name+"/"+policyName, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					b := newReloadBench(t, seven, host.WithPanicPolicy(policy))
					log := &reloadLog[int]{}
					second := newReloadMember("b", log)
					second.onReload = tt.onReload
					b.start(t, newReloadMember("a", log), second, newReloadMember("c", log))
					b.hangup()
					err := b.wait(t)
					if err == nil || !strings.Contains(err.Error(), `"b"`) || tt.is != nil && !errors.Is(err, tt.is) {
						t.Errorf("Run = %v, want the failure of b wrapping %v", err, tt.is)
					}
					var pe *host.PanicError
					switch {
					case errors.As(err, &pe) != (tt.value != nil):
						t.Errorf("Run = %v, want a *host.PanicError: %t", err, tt.value != nil)
					case pe != nil && (pe.Member != "b" || pe.Value != tt.value || !strings.Contains(string(pe.Stack), tt.stack)):
						t.Errorf("PanicError = %q %v\n%s, want of b, %v and a stack with %q", pe.Member, pe.Value, pe.Stack, tt.value, tt.stack)
					}
					checkReloadCalls(t, log.all(), []reloadCall[int]{{"a", 7}, {"b", 7}})
					checkOrder(t, "stop", b.events.stops(), []string{"c", "b", "a", "reload-halt", "reload"})
					b.failedReload(t, tt.msg, "b", err)
				})
			})
		}
	}
}

// A "reload-halt" that exited too would be a second failure of the Host, reported beside the Reload
// error or in its place.
func TestTheReloadHaltCompanionRunsUntilItsStopOnceAReloadHasFailedWithoutAPanic(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reload := newHosted("reload")
		halt := newReloadHalt(reload)
		if err := halt.Start(t.Context()); err != nil {
			t.Fatalf("Start = %v", err)
		}
		reload.exit(errors.New("cannot apply"))
		synctest.Wait()
		if closed(halt.Done()) {
			t.Error("reload-halt exited before its Stop")
		}
		if err := halt.Stop(t.Context()); err != nil {
			t.Errorf("Stop = %v, want nil", err)
		}
		if err := halt.Err(); err != nil {
			t.Errorf("Err = %v, want nil", err)
		}
	})
}

func TestUseReloadAnOverrunStopsTheHostWithErrReloadTimeout(t *testing.T) {
	tests := []struct {
		name     string
		onReload func(ctx context.Context, clock *manualClock, held <-chan struct{}) error
	}{
		{"ignoring its context", func(_ context.Context, _ *manualClock, held <-chan struct{}) error { <-held; return nil }},
		{"returning its context's error", func(ctx context.Context, _ *manualClock, _ <-chan struct{}) error {
			<-ctx.Done()
			return ctx.Err()
		}},
		{"returning as the deadline passes", func(ctx context.Context, clock *manualClock, _ <-chan struct{}) error {
			clock.Advance(testStartTimeout)
			return ctx.Err()
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				held := make(chan struct{})
				b := newReloadBench(t, seven, host.WithStartTimeout(testStartTimeout))
				log := &reloadLog[int]{}
				second := newReloadMember("b", log)
				second.onReload = func(ctx context.Context) error { return tt.onReload(ctx, b.clock, held) }
				b.start(t, newReloadMember("a", log), second, newReloadMember("c", log))
				b.hangup()
				b.clock.Advance(testStartTimeout)
				err := b.wait(t)
				if !errors.Is(err, ErrReloadTimeout) || !strings.Contains(err.Error(), `"b"`) {
					t.Errorf("Run = %v, want %v naming b", err, ErrReloadTimeout)
				}
				checkReloadCalls(t, log.all(), []reloadCall[int]{{"a", 7}, {"b", 7}})
				b.failedReload(t, msgReloadFailed, "b", err)
				close(held)
			})
		})
	}
}

func TestUseReloadStripsURLCredentialsFromAReloadFailureRecord(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cause := &url.Error{Op: "Get", URL: "https://h/p?access_token=s3cret", Err: errors.New("refused")}
		b := newReloadBench(t, seven)
		a := newReloadMember("a", &reloadLog[int]{})
		a.onReload = func(context.Context) error { return cause }
		b.start(t, a)
		b.hangup()
		b.check(t, cause)
		records := recordsNamed(b.logs, msgReloadFailed)
		if len(records) != 1 {
			t.Fatalf("%q records = %v, want one", msgReloadFailed, records)
		}
		text := records[0].attrs["err"].String()
		if strings.Contains(text, "s3cret") || !strings.Contains(text, `"https://h/p[redacted]"`) {
			t.Errorf("err = %q, want the URL without its query", text)
		}
		if !errors.Is(errAttr(records[0].attrs["err"]), cause) {
			t.Errorf("err = %v, want it to wrap %v", text, cause)
		}
	})
}

// testStartTimeout is a start timeout that is not the default.
const testStartTimeout = defaultStartTimeout / 2

func TestUseReloadADeadlineBetweenTwoReloadsNamesNoMember(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newReloadBench(t, seven)
		log := &reloadLog[int]{}
		a, second := newReloadMember("a", log), newReloadMember("b", log)
		var armed atomic.Bool
		a.onReload = func(context.Context) error { armed.Store(true); return nil }
		// A round asks whether b runs once a has taken the configuration, and only then looks at the
		// deadline.
		second.onDone = func() {
			if armed.CompareAndSwap(true, false) {
				b.clock.Advance(b.h.StartTimeout())
			}
		}
		b.start(t, a, second)
		b.hangup()
		err := b.wait(t)
		if !errors.Is(err, ErrReloadTimeout) || strings.Contains(err.Error(), "member \"") {
			t.Errorf("Run = %v, want %v naming no member", err, ErrReloadTimeout)
		}
		checkReloadCalls(t, log.all(), []reloadCall[int]{{"a", 7}})
		b.failedReload(t, msgReloadFailed, "b", err)
	})
}

func TestUseReloadTheStopOfTheHostInterruptsARound(t *testing.T) {
	tests := []struct {
		name     string
		onReload func(ctx context.Context, held <-chan struct{}) error
	}{
		{"ignoring its context", func(_ context.Context, held <-chan struct{}) error { <-held; return nil }},
		{"returning its context's error", func(ctx context.Context, _ <-chan struct{}) error { <-ctx.Done(); return ctx.Err() }},
		{"returning another error", func(ctx context.Context, _ <-chan struct{}) error { <-ctx.Done(); return errors.New("gave up") }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				held := make(chan struct{})
				b := newReloadBench(t, seven)
				log := &reloadLog[int]{}
				a := newReloadMember("a", log)
				a.onReload = func(ctx context.Context) error { return tt.onReload(ctx, held) }
				second := newReloadMember("b", log)
				stopping, release := second.holdStop()
				b.start(t, a, second)
				b.hangup()
				b.cancel()
				<-stopping
				synctest.Wait()
				// b still runs, and is offered nothing.
				checkReloadCalls(t, log.all(), []reloadCall[int]{{"a", 7}})
				close(release)
				b.check(t, nil)
				close(held)
				if got := b.events.reloadEvents(); len(got) != 1 {
					t.Errorf("reload events = %+v, want started alone", got)
				}
			})
		})
	}
}

func TestUseReloadCallsNoReloadOnceTheHostStops(t *testing.T) {
	log := &reloadLog[int]{}
	a := newReloadMember("a", log)
	synctest.Test(t, func(t *testing.T) {
		a := newReloadMember("a", log)
		stopping, release := a.holdStop()
		loaded := make(chan struct{})
		b := newReloadBench(t, func(context.Context) (int, error) { <-loaded; return 7, nil })
		b.start(t, a)
		b.hangup()
		b.cancel()
		<-stopping
		close(loaded)
		b.hangup() // dropped
		checkReloadCalls(t, log.all(), nil)
		close(release)
		b.check(t, nil)
		if got := roundRecords(b.logs); len(got) != 0 {
			t.Errorf("round records = %v, want none", got)
		}
	})

	c := newReloadCompanion(newTestHost(t), nil, nil)
	ctx, cancel := context.WithCancel(t.Context())
	if !c.begin(cancel) {
		t.Fatal("begin = false before the stop")
	}
	// The stop begins while a Reload runs, whose own error is then no failure.
	o := c.target(ctx, a).reload(t.Context(), func(context.Context, any) (bool, error) {
		c.Observe(t.Context(), host.Event{Kind: host.EventStopping})
		return true, errors.New("gave up")
	})
	if !errors.Is(o.err, context.Canceled) {
		t.Errorf("outcome = %v, want %v", o.err, context.Canceled)
	}
	// A Reload whose goroutine first runs after the stop began is not called.
	o = c.target(ctx, a).reload(t.Context(), func(context.Context, any) (bool, error) {
		t.Error("Reload called after host.EventStopping")
		return true, nil
	})
	if !errors.Is(o.err, context.Canceled) {
		t.Errorf("outcome = %v, want %v", o.err, context.Canceled)
	}
	if c.begin(cancel) {
		t.Error("begin = true after the stop")
	}
}

func TestUseReloadASIGHUPDuringStartBeginsOneRoundOnceReady(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var loads atomic.Int32
		b := newReloadBench(t, counted(&loads, 4))
		log := &reloadLog[int]{}
		a, started := newReloadMember("a", log), make(chan struct{})
		a.onStart = func(context.Context) error { <-started; return nil }
		b.start(t, a, newReloadMember("b", log))
		if got := <-b.subscribed; !slices.Equal(got, []os.Signal{syscall.SIGHUP}) {
			t.Errorf("subscribed to %v, want SIGHUP only", got)
		}
		a.checkCalls(t, "start")
		b.hangup()
		b.hangup()
		checkCount(t, "load", &loads, 0)
		close(started)
		synctest.Wait()
		checkCount(t, "load", &loads, 1)
		checkReloadCalls(t, log.all(), []reloadCall[int]{{"a", 4}, {"b", 4}})
		b.cancel()
		b.check(t, nil)
	})
}

// checkWaiting fails the test unless n SIGHUPs were logged as waiting for the Host to be ready.
func (b *reloadBench) checkWaiting(t *testing.T, n int) {
	t.Helper()
	got := recordsNamed(b.logs, msgReloadWaiting)
	if len(got) != n || slices.ContainsFunc(got, func(r logged) bool { return r.level != slog.LevelWarn }) {
		t.Errorf("%q records = %v, want %d at Warn", msgReloadWaiting, got, n)
	}
}

func TestUseReloadSIGHUPsBeforeReadyAreLoggedAndBeginOneRoundAfterIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var loads atomic.Int32
		b := newReloadBench(t, counted(&loads, 4))
		finish := make(chan struct{})
		b.start(t, newHosted("a"), host.NewTask("task", func(context.Context) error { <-finish; return nil }))
		b.hangup()
		b.checkWaiting(t, 1)
		b.hangup()
		b.checkWaiting(t, 2)
		checkCount(t, "load", &loads, 0)
		close(finish)
		synctest.Wait()
		checkCount(t, "load", &loads, 1)
		b.hangup()
		checkCount(t, "load", &loads, 2)
		b.checkWaiting(t, 2)
		b.cancel()
		b.check(t, nil)
	})
}

// writerFunc is an io.Writer that calls itself.
type writerFunc func(p []byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func TestUseReloadASIGHUPNotYetTakenAtReadyJoinsTheWaitingOnes(t *testing.T) {
	// The companion sees the second SIGHUP and host.EventReady at once, and may take either first.
	for range 50 {
		var c *reloadCompanion
		var once sync.Once
		out := writerFunc(func(p []byte) (int, error) {
			once.Do(func() {
				hangup(subscription{ch: c.hangup})
				c.Observe(t.Context(), host.Event{Kind: host.EventReady})
			})
			return len(p), nil
		})
		logger := logging.Wrap(slog.NewJSONHandler(out, nil), logging.HandlerOptions{})
		c = newReloadCompanion(newTestHost(t, host.WithLogger(logger)), nil, nil)
		hangup(subscription{ch: c.hangup})
		c.awaitReady(t.Context())
		if got := len(c.hangup); got != 1 {
			t.Fatalf("%d SIGHUPs left for the rounds, want 1", got)
		}
	}
}

func TestUseReloadNeverReloadsAHostThatDroppedABatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var loads atomic.Int32
		b := newReloadBench(t, counted(&loads, 4), host.WithPanicPolicy(host.PanicIsolate))
		a := newHosted("a")
		stopping, release := a.holdStop()
		b.start(t, a, host.NewTask("task", func(context.Context) error { b.h.Add(newHosted("dropped")); panic("boom") }))
		b.running(t)
		b.hangup()
		b.checkWaiting(t, 1)
		b.cancel()
		<-stopping
		b.hangup() // dropped
		b.checkWaiting(t, 1)
		close(release)
		var isolated *host.PanicError
		if err := b.wait(t); !errors.As(err, &isolated) {
			t.Errorf("Run = %v, want the isolated panic", err)
		}
		checkCount(t, "load", &loads, 0)
		if got := b.events.reloadEvents(); len(got) != 0 {
			t.Errorf("reload events = %+v, want none", got)
		}
	})
}

func TestUseReloadSIGHUPsDuringARoundCoalesceIntoOneMore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var loads atomic.Int32
		b := newReloadBench(t, counted(&loads, 2))
		held := make(chan struct{})
		a := newReloadMember("a", &reloadLog[int]{})
		a.onReload = func(context.Context) error { <-held; return nil }
		b.start(t, a)
		for range 4 {
			b.hangup()
		}
		checkCount(t, "load", &loads, 1)
		close(held)
		synctest.Wait()
		checkCount(t, "load", &loads, 2)
		b.cancel()
		b.check(t, nil)
	})
}

func TestUseReloadHoldsTheSubscriptionUntilTheOthersHaveStopped(t *testing.T) {
	boom := errors.New("boom")
	synctest.Test(t, func(t *testing.T) {
		b := newReloadBench(t, seven)
		b.start(t, newHosted("a"), newHosted("b"))
		b.cancel()
		b.check(t, nil)
		checkOrder(t, "stop before unsubscribing", <-b.unsubscribed, []string{"b", "a", "reload-halt", "reload"})
	})
	synctest.Test(t, func(t *testing.T) {
		b := newReloadBench(t, seven)
		failing := newHosted("b")
		failing.onStart = func(context.Context) error { return boom }
		b.start(t, newHosted("a"), failing)
		b.check(t, boom)
		checkOrder(t, "stop before unsubscribing", <-b.unsubscribed, []string{"b", "a", "reload-halt", "reload"})
	})
	synctest.Test(t, func(t *testing.T) {
		b := newReloadBench(t, seven)
		a := newReloadMember("a", &reloadLog[int]{})
		a.onReload = func(context.Context) error { return boom }
		b.start(t, a)
		b.hangup()
		b.check(t, boom)
		checkOrder(t, "stop before unsubscribing", <-b.unsubscribed, []string{"a", "reload-halt", "reload"})
	})
}

func TestUseReloadSubscribesToNothingWithoutTheInstanceLockOrOnceStopped(t *testing.T) {
	opts := paths.Options{RuntimeDir: t.TempDir()}
	holder, err := AcquireInstance(lockIdentity(), opts)
	if err != nil {
		t.Fatalf("AcquireInstance: %v", err)
	}
	defer holder.Release()
	b := newReloadBench(t, seven)
	UseInstanceLock(b.h, lockIdentity(), opts)
	runHost(t, b.h).check(t, ErrAlreadyRunning)

	stopped := newReloadBench(t, seven)
	if err := stopped.c.Stop(t.Context()); err != nil {
		t.Errorf("Stop = %v, want nil", err)
	}
	if err := stopped.c.Start(t.Context()); !errors.Is(err, context.Canceled) {
		t.Errorf("Start = %v, want one wrapping %v", err, context.Canceled)
	}
	for _, b := range []*reloadBench{b, stopped} {
		if len(b.subscribed) != 0 || len(b.unsubscribed) != 0 {
			t.Errorf("%d subscriptions made and %d cancelled, want none", len(b.subscribed), len(b.unsubscribed))
		}
	}
}
