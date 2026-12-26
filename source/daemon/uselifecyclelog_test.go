package daemon

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"go.vipengele.org/commons/logging"
	"go.vipengele.org/commons/logging/logtest"
	"go.vipengele.org/host"
)

// lifecycleHost returns a Host with UseLifecycleLog and the records it writes.
func lifecycleHost(t *testing.T, opts ...host.Option) (*host.Host, *logtest.Recorder) {
	t.Helper()
	logs := logtest.New()
	h := newTestHost(t, append([]host.Option{host.WithLogger(logging.Wrap(logs, logging.HandlerOptions{}))}, opts...)...)
	UseLifecycleLog(h)
	return h, logs
}

// wantMember is a record a test expects: err, when set, is what its "err" wraps.
type wantMember struct {
	level  slog.Level
	msg    string
	member string
	err    error
}

func memberStarted(name string) wantMember {
	return wantMember{level: slog.LevelInfo, msg: "member started", member: name}
}

func memberStopped(name string) wantMember {
	return wantMember{level: slog.LevelInfo, msg: "member stopped", member: name}
}

func memberPanicked(name string) wantMember {
	return wantMember{level: slog.LevelError, msg: "member panicked", member: name}
}

// checkMembers compares the records about members other than the lifecycle log itself with want.
func checkMembers(t *testing.T, logs *logtest.Recorder, want ...wantMember) {
	t.Helper()
	got := slices.DeleteFunc(logs.Records(), func(r logtest.Record) bool { return r.Attrs["member"] == "lifecycle-log" })
	if len(got) != len(want) {
		t.Errorf("logged %d records, want %d:\n got  %v\n want %v", len(got), len(want), got, want)
		return
	}
	for i, w := range want {
		g := got[i]
		if g.Level != w.level || g.Message != w.msg || g.Attrs["member"] != w.member {
			t.Errorf("record %d = %v %q %v, want %v %q %s", i, g.Level, g.Message, g.Attrs["member"], w.level, w.msg, w.member)
		}
		err, has := g.Attrs["err"].(error)
		if has != (w.level >= slog.LevelWarn) {
			t.Errorf("record %d %q: err = %v", i, g.Message, err)
		}
		if w.err != nil && !errors.Is(err, w.err) {
			t.Errorf("record %d %q: err = %v, want it to wrap %v", i, g.Message, err, w.err)
		}
		if w.msg == "member panicked" && !errors.As(err, new(*host.PanicError)) {
			t.Errorf("record %d %q: err = %v, want a panic", i, g.Message, err)
		}
	}
}

// hostObserverFunc is a host.Observer that calls itself.
type hostObserverFunc func(host.Event)

func (f hostObserverFunc) Observe(_ context.Context, e host.Event) { f(e) }

// panicking returns a Service that panics once end closes.
func panicking(name string, end <-chan struct{}) host.Service {
	return host.NewService(name, func(context.Context) error {
		<-end
		panic("oops")
	})
}

func TestUseLifecycleLogWritesAStartAndAStopOfEachMember(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, logs := lifecycleHost(t)
		h.Add(newHosted("a"), newHosted("b"))
		r := runHost(t, h)
		synctest.Wait()
		r.cancel()
		r.check(t, nil)
		checkMembers(t, logs, memberStarted("a"), memberStarted("b"), memberStopped("b"), memberStopped("a"))

		// The companion is a member like any other.
		all := logs.Records()
		first, last := all[0], all[len(all)-1]
		if first.Message != "member started" || first.Attrs["member"] != "lifecycle-log" ||
			last.Message != "member stopped" || last.Attrs["member"] != "lifecycle-log" {
			t.Errorf("first and last records = %v and %v, want the start and stop of lifecycle-log", first, last)
		}
	})
}

func TestUseLifecycleLogWritesAStartFailureOnce(t *testing.T) {
	boom := errors.New("boom")
	tests := []struct {
		name   string
		policy host.PanicPolicy
		start  func(context.Context) error
		failed wantMember
	}{
		{
			name:   "start error",
			start:  func(context.Context) error { return boom },
			failed: wantMember{level: slog.LevelError, msg: "member start failed", member: "b", err: boom},
		},
		{name: "start panic under fail", start: func(context.Context) error { panic(boom) }, failed: memberPanicked("b")},
		{
			name:   "start panic under isolate",
			policy: host.PanicIsolate,
			start:  func(context.Context) error { panic("oops") },
			failed: memberPanicked("b"),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h, logs := lifecycleHost(t, host.WithPanicPolicy(tt.policy))
				b := newHosted("b")
				b.onStart = tt.start
				h.Add(newHosted("a"), b, newHosted("c"))
				if err := runHost(t, h).wait(t); err == nil {
					t.Error("Run = nil, want b's start failure")
				}
				checkMembers(t, logs, memberStarted("a"), tt.failed, memberStopped("a"))
			})
		})
	}
}

func TestUseLifecycleLogWritesAStartTimeoutAsAStartFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, logs := lifecycleHost(t)
		b := newHosted("b")
		b.onStart = func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
		h.Add(newHosted("a"), b)
		runHost(t, h).check(t, host.ErrStartTimeout)
		checkMembers(t, logs,
			memberStarted("a"),
			wantMember{level: slog.LevelError, msg: "member start failed", member: "b", err: host.ErrStartTimeout},
			memberStopped("a"))
	})
}

func TestUseLifecycleLogWritesAnExitThatStopsTheHost(t *testing.T) {
	boom := errors.New("boom")
	tests := []struct {
		name   string
		exit   error
		panics bool
		exited wantMember
	}{
		{
			name:   "exit with an error",
			exit:   boom,
			exited: wantMember{level: slog.LevelError, msg: "member exited", member: "b", err: boom},
		},
		{
			name:   "exit without an error",
			exited: wantMember{level: slog.LevelError, msg: "member exited", member: "b", err: host.ErrServiceExited},
		},
		{name: "exit with a panic under fail", panics: true, exited: memberPanicked("b")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h, logs := lifecycleHost(t)
				b, end := newHosted("b"), make(chan struct{})
				var member host.Service = b
				if tt.panics {
					member = panicking("b", end)
				}
				h.Add(newHosted("a"), member)
				r := runHost(t, h)
				synctest.Wait()
				if tt.panics {
					close(end)
				} else {
					b.exit(tt.exit)
				}
				if err := r.wait(t); err == nil {
					t.Error("Run = nil, want b's exit")
				}
				checkMembers(t, logs, memberStarted("a"), memberStarted("b"), tt.exited, memberStopped("a"))
			})
		})
	}
}

func TestUseLifecycleLogWritesAnIsolatedPanicWhenItHappens(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, logs := lifecycleHost(t, host.WithPanicPolicy(host.PanicIsolate))
		end := make(chan struct{})
		h.Add(newHosted("a"), panicking("b", end))
		r := runHost(t, h)
		synctest.Wait()
		close(end)
		synctest.Wait()
		checkMembers(t, logs, memberStarted("a"), memberStarted("b"), memberPanicked("b"))

		r.cancel()
		if err := r.wait(t); err == nil {
			t.Error("Run = nil, want the isolated panic")
		}
		checkMembers(t, logs, memberStarted("a"), memberStarted("b"), memberPanicked("b"), memberStopped("a"))
	})
}

func TestUseLifecycleLogWritesAStopTimeoutAtWarnAndAnyOtherStopProblemAtError(t *testing.T) {
	boom := errors.New("stop boom")
	timedOut := func(name string) wantMember {
		return wantMember{level: slog.LevelWarn, msg: "member stop timed out", member: name, err: host.ErrStopTimeout}
	}
	failed := wantMember{level: slog.LevelError, msg: "member stop failed", member: "b", err: boom}
	tests := []struct {
		name string
		// stop is b's Stop.
		stop func(b *hosted, release <-chan struct{}) error
		want []wantMember
	}{
		{
			name: "stop hangs past the deadline",
			stop: func(_ *hosted, release <-chan struct{}) error { <-release; return nil },
			want: []wantMember{timedOut("b"), timedOut("a")},
		},
		{
			name: "stop returns an error",
			stop: func(b *hosted, _ <-chan struct{}) error { b.exit(nil); return boom },
			want: []wantMember{failed, memberStopped("b"), memberStopped("a")},
		},
		{
			name: "exit fails during the stop",
			stop: func(b *hosted, _ <-chan struct{}) error { b.exit(boom); return nil },
			want: []wantMember{failed, memberStopped("a")},
		},
		{
			name: "stop panics",
			stop: func(b *hosted, _ <-chan struct{}) error { b.exit(nil); panic("oops") },
			want: []wantMember{memberPanicked("b"), memberStopped("b"), memberStopped("a")},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h, logs := lifecycleHost(t)
				b, release := newHosted("b"), make(chan struct{})
				defer close(release)
				b.onStop = func(context.Context) error { return tt.stop(b, release) }
				h.Add(newHosted("a"), b)
				r := runHost(t, h)
				synctest.Wait()
				r.cancel()
				if err := r.wait(t); err == nil {
					t.Error("Run = nil, want b's stop problem")
				}
				// The abandoned lifecycle log is not waited for, but still observes.
				synctest.Wait()
				checkMembers(t, logs, append([]wantMember{memberStarted("a"), memberStarted("b")}, tt.want...)...)
			})
		})
	}
}

func TestUseLifecycleLogWritesALateStartErrorAsAStopFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, logs := lifecycleHost(t)
		boom := errors.New("boom")
		late, release := newHosted("late"), make(chan struct{})
		late.onStart = func(context.Context) error { <-release; return boom }
		late.onStop = func(context.Context) error { close(release); return nil }
		h.Add(newHosted("a"), late)
		r := runHost(t, h)
		synctest.Wait()
		r.cancel()
		r.check(t, boom)
		checkMembers(t, logs,
			memberStarted("a"),
			wantMember{level: slog.LevelError, msg: "member stop failed", member: "late", err: boom},
			memberStopped("a"))
	})
}

func TestUseLifecycleLogWritesAStartThatReturnsNilAfterTheStartPhaseAsAStartAndAStop(t *testing.T) {
	timedOut := wantMember{level: slog.LevelError, msg: "member start failed", member: "late", err: host.ErrStartTimeout}
	tests := []struct {
		name string
		// cancelRun ends the start phase by cancelling the run context; otherwise the phase times out.
		cancelRun bool
		want      []wantMember
	}{
		{
			name: "start timeout",
			want: []wantMember{memberStarted("a"), timedOut, memberStarted("late"), memberStopped("late"), memberStopped("a")},
		},
		{
			name:      "run cancelled during start",
			cancelRun: true,
			want:      []wantMember{memberStarted("a"), memberStarted("late"), memberStopped("late"), memberStopped("a")},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h, logs := lifecycleHost(t)
				late, release := newHosted("late"), make(chan struct{})
				late.onStart = func(context.Context) error { <-release; return nil }
				late.onStop = func(context.Context) error { close(release); late.exit(nil); return nil }
				h.Add(newHosted("a"), late)
				r := runHost(t, h)
				synctest.Wait()
				if tt.cancelRun {
					r.cancel()
					r.check(t, nil)
				} else {
					r.check(t, host.ErrStartTimeout)
				}
				checkMembers(t, logs, tt.want...)
			})
		})
	}
}

func TestUseLifecycleLogWritesAStartTimeoutOfARunningMemberAndItsStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// An Observer that outlasts the start timeout once b is running.
		h, logs := lifecycleHost(t, host.WithStartTimeout(time.Second), host.WithObserver(hostObserverFunc(func(e host.Event) {
			if e.Kind == host.EventMemberStarted && e.Member == "b" {
				time.Sleep(2 * time.Second)
			}
		})))
		h.Add(newHosted("b"))
		runHost(t, h).check(t, host.ErrStartTimeout)
		checkMembers(t, logs,
			memberStarted("b"),
			wantMember{level: slog.LevelError, msg: "member start failed", member: "b", err: host.ErrStartTimeout},
			memberStopped("b"))
	})
}

func TestUseLifecycleLogStripsURLCredentials(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, logs := lifecycleHost(t)
		boom := errors.New("boom")
		a := newHosted("a")
		a.onStart = func(context.Context) error {
			return &url.Error{Op: "Get", URL: "https://user:s3cret@example.com/x?access_token=t0ken", Err: boom}
		}
		h.Add(a)
		runHost(t, h).check(t, boom)
		checkMembers(t, logs, wantMember{level: slog.LevelError, msg: "member start failed", member: "a", err: boom})
		for _, r := range logs.Records() {
			if err, ok := r.Attrs["err"].(error); ok &&
				(strings.Contains(err.Error(), "s3cret") || strings.Contains(err.Error(), "t0ken")) {
				t.Errorf("err = %v, want the credentials stripped", err)
			}
		}
	})
}

func TestUseLifecycleLogTellsApartSameNamedMembersOfTwoGroups(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, logs := lifecycleHost(t)
		boom := errors.New("boom")
		failing := newHosted("w")
		failing.onStart = func(context.Context) error { return boom }
		h.Add(host.NewGroup("one", newHosted("w")), host.NewGroup("two", failing))
		runHost(t, h).check(t, boom)
		failed := func(name string) wantMember {
			return wantMember{level: slog.LevelError, msg: "member start failed", member: name, err: boom}
		}
		// The failure is written for the member and for the Group around it.
		checkMembers(t, logs,
			memberStarted("w"), memberStarted("one"), failed("w"), failed("two"),
			memberStopped("w"), memberStopped("one"))
	})
}

func TestUseLifecycleLogWritesNothingForReloadUpdateAndHostEvents(t *testing.T) {
	h, logs := lifecycleHost(t)
	c := h.Members()[0].(host.Observer)
	for _, kind := range []host.EventKind{
		host.EventReloadStarted, host.EventReloadApplied, host.EventReloadRejected, host.EventReloadFailed,
		host.EventUpdateBooted, host.EventUpdateRolledBack, host.EventUpdateConfirmed,
		host.EventReady, host.EventStopping,
	} {
		c.Observe(t.Context(), host.Event{Kind: kind, Member: "a", Err: errors.New("boom")})
	}
	if got := logs.Records(); len(got) != 0 {
		t.Errorf("records = %v, want none", got)
	}
}
