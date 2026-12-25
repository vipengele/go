package host

import (
	"bytes"
	"context"
	"errors"
	"log"
	"log/slog"
	"strings"
	"testing"
	"time"

	"go.vipengele.org/commons/execctx"
	"go.vipengele.org/commons/execctx/execctxtest"
	"go.vipengele.org/commons/logging"
	"go.vipengele.org/commons/redaction"
)

// newDefaultHost is newHost for a default Host. The root, slog's default and the log package are as
// they were once t has completed, so t must not be parallel.
func newDefaultHost(t *testing.T, opts []Option, members ...Service) *Host {
	t.Helper()
	execctxtest.Reset(t)
	t.Cleanup(saveDefaultLogger())
	h, err := New(opts...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	h.Add(members...)
	return h
}

// identity is what a context says of the execution context it holds.
type identity struct{ id, name, correlation string }

func identityOf(ctx context.Context) identity {
	return identity{execctx.ID(ctx), execctx.ServiceName(ctx), execctx.CorrelationID(ctx)}
}

// sees returns a member that writes to got the identity of its Start and of its Stop.
func sees(name string, got map[string]identity) *fake {
	f := &fake{name: name, journal: &journal{}, done: make(chan struct{})}
	f.onStart = func(ctx context.Context) error {
		got[name+" start"] = identityOf(ctx)
		return nil
	}
	f.onStop = func(ctx context.Context) error {
		got[name+" stop"] = identityOf(ctx)
		f.exit(nil)
		return nil
	}
	return f
}

func finishes(context.Context) error { return nil }

func TestADefaultHostSetsUpTheProcessBetweenLoggingAndTheConfigureSteps(t *testing.T) {
	log, records := recorder(t)
	key := execctx.NewKey[string]("region")
	var calls []string
	h := newDefaultHost(t, []Option{
		WithServiceName("billing"),
		WithInitialiser(func(ctx context.Context) error {
			calls = append(calls, "initialiser")
			slog.InfoContext(ctx, "initialising")
			key.Set(ctx, "eu")
			return nil
		}),
	})
	ConfigureConfiguration(h, settingsUnderTest{}, fromEnv)
	h.ConfigureLogging(func(h *Host) (*logging.Logger, error) {
		if _, ok := Config[settingsUnderTest](h); ok {
			calls = append(calls, "logging")
		}
		return log, nil
	})
	h.Configure(func(h *Host) error {
		calls = append(calls, "configure")
		h.Add(NewTask("task", func(ctx context.Context) error {
			region, _ := key.Get(ctx)
			calls = append(calls, "task of "+execctx.ServiceName(ctx)+" in "+region)
			return nil
		}))
		return nil
	})

	if err := h.Run(t.Context()); err != nil {
		t.Fatalf("Run = %v, want nil", err)
	}
	equal(t, "calls", calls, []string{"logging", "initialiser", "configure", "task of billing in eu"})
	if !strings.Contains(records(), "initialising") {
		t.Errorf("records = %q, want that of the initialiser through slog", records())
	}
	if err := execctx.Start(nil); !errors.Is(err, execctx.ErrStarted) {
		t.Errorf("Start after Run = %v, want the root still started", err)
	}
}

func TestADefaultHostGivenNoLoggerLeavesTheDefault(t *testing.T) {
	h := newDefaultHost(t, nil)
	before := slog.Default()
	h.ConfigureLogging(func(h *Host) (*logging.Logger, error) { return h.Logger(), nil })
	if err := h.Run(t.Context()); err != nil {
		t.Fatalf("Run = %v, want nil", err)
	}
	if slog.Default() != before {
		t.Error("slog.Default was replaced by a logger that writes through it")
	}
}

func TestADefaultHostGivenADefaultLoggerLeavesTheDefault(t *testing.T) {
	h := newDefaultHost(t, []Option{WithLogger(logging.Default().With("app", "billing"))})
	before := slog.Default()
	h.ConfigureLogging(func(h *Host) (*logging.Logger, error) { return h.Logger().WithGroup("g"), nil })
	h.Add(NewTask("logs", func(ctx context.Context) error {
		h.Logger().InfoContext(ctx, "running")
		return nil
	}))
	if err := h.Run(t.Context()); err != nil {
		t.Fatalf("Run = %v, want nil", err)
	}
	if slog.Default() != before {
		t.Error("slog.Default was replaced by a logger that writes through it")
	}
}

func TestADefaultHostGivenALoggerOverSlogsInitialHandlerLeavesTheDefault(t *testing.T) {
	before := slog.Default()
	// slog's initial handler writes through the log package.
	var out bytes.Buffer
	writer := log.Writer()
	log.SetOutput(&out)
	t.Cleanup(func() { log.SetOutput(writer) })
	l := logging.Wrap(before.Handler(), logging.HandlerOptions{})
	h := newDefaultHost(t, []Option{WithLogger(l)}, NewTask("logs", func(ctx context.Context) error {
		l.InfoContext(ctx, "running")
		return nil
	}))
	if err := h.Run(t.Context()); err != nil {
		t.Fatalf("Run = %v, want nil", err)
	}
	if slog.Default() != before {
		t.Error("slog.Default was replaced by a logger that writes through it")
	}
	if !strings.Contains(out.String(), "running") {
		t.Errorf("log output = %q, want the record of the task", out.String())
	}
}

// foreignHandler is a handler of a type logging does not know, so what it writes through is hidden
// from logging.Logger.FollowsDefault.
type foreignHandler struct{ slog.Handler }

func TestADefaultHostGivenAForeignHandlerOverSlogsInitialHandlerLeavesTheLogPackage(t *testing.T) {
	// A deadlocked record holds the lock of the log package, which the cleanups need, so only a panic
	// outside the test's goroutine ends the test.
	watchdog := time.AfterFunc(10*time.Second, func() { panic("Run did not return: a record deadlocked") })
	defer watchdog.Stop()

	t.Cleanup(saveLogPackage())
	var out bytes.Buffer
	log.SetOutput(&out)
	log.SetFlags(log.Lmsgprefix)
	l := logging.Wrap(foreignHandler{slog.Default().Handler()}, logging.HandlerOptions{})
	h := newDefaultHost(t, []Option{WithLogger(l)}, NewTask("logs", func(ctx context.Context) error {
		slog.InfoContext(ctx, "through slog")
		log.Print("through log")
		return nil
	}))
	if err := h.Run(t.Context()); err != nil {
		t.Fatalf("Run = %v, want nil", err)
	}
	if slog.Default().Handler() != l.Handler() {
		t.Error("slog.Default is not the logger of the Host")
	}
	if got := out.String(); !strings.Contains(got, "INFO through slog") || !strings.HasSuffix(got, "\nthrough log\n") {
		t.Errorf("log output = %q, want the record and the line of the task", got)
	}
	if log.Flags() != log.Lmsgprefix {
		t.Errorf("log flags = %d, want those from before Run", log.Flags())
	}
}

func TestADefaultHostGivenADownstreamOfSlogsInitialHandlerLeavesTheLogPackage(t *testing.T) {
	// A deadlocked record holds the lock of the log package, which the cleanups need, so only a panic
	// outside the test's goroutine ends the test.
	watchdog := time.AfterFunc(10*time.Second, func() { panic("Run did not return: a record deadlocked") })
	defer watchdog.Stop()

	t.Cleanup(saveLogPackage())
	var out, records bytes.Buffer
	log.SetOutput(&out)
	log.SetFlags(log.Lmsgprefix)
	l, err := logging.New(logging.Options{Writer: &records, Downstream: []slog.Handler{slog.Default().Handler()}})
	if err != nil {
		t.Fatalf("logging.New: %v", err)
	}
	h := newDefaultHost(t, []Option{WithLogger(l)}, NewTask("logs", func(ctx context.Context) error {
		slog.InfoContext(ctx, "through slog")
		log.Print("through log")
		return nil
	}))
	if err := h.Run(t.Context()); err != nil {
		t.Fatalf("Run = %v, want nil", err)
	}
	if got := out.String(); !strings.Contains(got, "INFO through slog") || !strings.HasSuffix(got, "\nthrough log\n") {
		t.Errorf("log output = %q, want the record and the line of the task", got)
	}
	if !strings.Contains(records.String(), "through slog") {
		t.Errorf("records = %q, want that of the task", records.String())
	}
}

func TestADefaultHostGivenAWrappingLoggerRedactsTheLogPackage(t *testing.T) {
	t.Cleanup(saveLogPackage())
	var out, records bytes.Buffer
	log.SetOutput(&out)
	log.SetFlags(log.Lmsgprefix)
	l := logging.Wrap(slog.NewTextHandler(&records, nil), logging.HandlerOptions{Redaction: redaction.NewRedaction().HTTP()})
	h := newDefaultHost(t, []Option{WithLogger(l)}, NewTask("logs", func(context.Context) error {
		log.Printf("Authorization: Bearer %s", "abc123")
		log.Print("plain")
		return nil
	}))
	if err := h.Run(t.Context()); err != nil {
		t.Fatalf("Run = %v, want nil", err)
	}
	got := out.String()
	if strings.Contains(got, "abc123") || !strings.HasPrefix(got, "Authorization: ") || !strings.HasSuffix(got, "\nplain\n") {
		t.Errorf("log output = %q, want both lines, the token redacted", got)
	}
	if strings.Contains(records.String(), "plain") {
		t.Errorf("records = %q, want none of the log package", records.String())
	}
	if log.Flags() != log.Lmsgprefix {
		t.Errorf("log flags = %d, want those from before Run", log.Flags())
	}
}

func TestADefaultHostSendsTheLogPackageThroughABuiltLogger(t *testing.T) {
	own, records := recorder(t)
	h := newDefaultHost(t, []Option{WithLogger(own.With("app", "billing"))}, NewTask("logs", func(context.Context) error {
		log.Print("through log")
		return nil
	}))
	if err := h.Run(t.Context()); err != nil {
		t.Fatalf("Run = %v, want nil", err)
	}
	if !strings.Contains(records(), "through log") {
		t.Errorf("records = %q, want the line written through the log package", records())
	}
}

func TestASecondDefaultHostFailsAndLeavesTheLoggerOfTheFirst(t *testing.T) {
	firstLog, _ := recorder(t)
	secondLog, _ := recorder(t)
	if err := newDefaultHost(t, []Option{WithLogger(firstLog)}).Run(t.Context()); err != nil {
		t.Fatalf("first Run = %v, want nil", err)
	}

	h, err := New(WithLogger(secondLog))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	h.Configure(func(*Host) error { t.Error("Configure step called"); return nil })
	if err := h.Run(t.Context()); !errors.Is(err, execctx.ErrStarted) {
		t.Errorf("second Run = %v, want %v", err, execctx.ErrStarted)
	}
	if slog.Default().Handler() != firstLog.Handler() {
		t.Error("the second Host replaced the logger of the first")
	}
}

func TestAFailedInitialiserStartsNothing(t *testing.T) {
	initial := slog.Default()
	custom, _ := recorder(t)
	initialisers := map[string]func(context.Context) error{
		"error": func(context.Context) error { return errBoom },
		"panic": func(context.Context) error { panic(errBoom) },
	}
	defaults := map[string]*slog.Logger{"initial": initial, "custom": slog.New(custom.Handler())}
	for failure, initialiser := range initialisers {
		for kind, before := range defaults {
			t.Run(failure+" with the "+kind+" default", func(t *testing.T) {
				t.Cleanup(saveDefaultLogger())
				var out bytes.Buffer
				slog.SetDefault(before)
				log.SetOutput(&out)
				log.SetFlags(log.Lmsgprefix)

				own, records := recorder(t)
				h := newDefaultHost(t, []Option{WithLogger(own), WithInitialiser(func(ctx context.Context) error {
					slog.InfoContext(ctx, "initialising")
					return initialiser(ctx)
				})}, NewTask("task", func(context.Context) error { t.Error("task called"); return nil }))
				h.Configure(func(*Host) error { t.Error("Configure step called"); return nil })

				if failure == "panic" {
					func() {
						defer func() {
							if got := recover(); got != errBoom {
								t.Errorf("Run panicked with %v, want %v", got, errBoom)
							}
						}()
						_ = h.Run(t.Context())
					}()
				} else {
					wantMessage(t, h.Run(t.Context()), "host: root execution context: boom")
				}

				if !strings.Contains(records(), "initialising") {
					t.Errorf("records = %q, want that of the initialiser", records())
				}
				if slog.Default() != before {
					t.Error("slog.Default is not the one from before Run")
				}
				log.Print("after")
				if got := out.String(); got != "after\n" || log.Flags() != log.Lmsgprefix {
					t.Errorf("log wrote %q with flags %d, want the output and flags from before Run", got, log.Flags())
				}
				if err := execctx.ExecuteRoot(t.Context(), finishes); !errors.Is(err, execctx.ErrNotStarted) {
					t.Errorf("ExecuteRoot = %v, want %v", err, execctx.ErrNotStarted)
				}
			})
		}
	}
}

func TestASecondaryHostLeavesTheProcessAlone(t *testing.T) {
	log, _ := recorder(t)
	before := slog.Default()
	if err := newHost(t, []Option{WithLogger(log)}).Run(t.Context()); err != nil {
		t.Fatalf("Run = %v, want nil", err)
	}
	if slog.Default() != before {
		t.Error("slog.Default was replaced")
	}
	err := execctx.ExecuteRoot(t.Context(), finishes)
	if !errors.Is(err, execctx.ErrNotStarted) {
		t.Errorf("ExecuteRoot = %v, want %v", err, execctx.ErrNotStarted)
	}
}

func TestMembersRunUnderTheRootWithNoCorrelationID(t *testing.T) {
	execctxtest.Start(t, nil, execctx.WithServiceName("app"))
	ctx, done := execctx.NewUnitOfWork(t.Context(), execctx.WithServiceName("command"))
	defer done()

	got := map[string]identity{}
	h := newHost(t, []Option{WithServiceName("side")},
		sees("plain", got),
		NewGroup("worker", sees("named", got), NewGroup("not a name", sees("nested", got))),
		NewTask("last", finishes))
	h.Add(NewTask("adds", func(context.Context) error {
		h.Add(sees("late", got), NewTask("ends", func(context.Context) error { return ErrStop }))
		return nil
	}))
	if err := h.Run(ctx); err != nil {
		t.Fatalf("Run = %v, want nil", err)
	}

	for member, name := range map[string]string{"plain": "side", "late": "side", "named": "worker", "nested": "worker"} {
		start, stop := got[member+" start"], got[member+" stop"]
		if start.id == "" || start.name != name || start.correlation != "" {
			t.Errorf("%s runs under %+v, want service %s and no Correlation ID", member, start, name)
		}
		if stop != start {
			t.Errorf("%s stops under %+v, want that of its Start, %+v", member, stop, start)
		}
	}
	if got["named start"].id == got["plain start"].id || got["late start"].id != got["plain start"].id {
		t.Errorf("identities = %+v, want one for the Host and one for each Group", got)
	}
}

func TestWithNoRootMembersRunUnderTheContextOfRun(t *testing.T) {
	ctx, done := execctx.NewUnitOfWork(t.Context(), execctx.WithServiceName("command"))
	defer done()

	got := map[string]identity{}
	h := newHost(t, nil, sees("plain", got), NewGroup("worker", sees("named", got)),
		NewTask("ends", func(context.Context) error { return ErrStop }))
	if err := h.Run(ctx); err != nil {
		t.Fatalf("Run = %v, want nil", err)
	}
	for member, name := range map[string]string{"plain": "command", "named": "worker"} {
		start := got[member+" start"]
		if start.id == execctx.ID(ctx) || start.name != name || start.correlation != execctx.CorrelationID(ctx) {
			t.Errorf("%s runs under %+v, want a child of the context of Run named %s", member, start, name)
		}
	}
}

func TestAGroupStartedByItselfInAnOperationTakesNoCorrelationID(t *testing.T) {
	execctxtest.Start(t, nil)
	ctx, done := execctx.NewUnitOfWork(t.Context())
	defer done()

	got := map[string]identity{}
	g := NewGroup("worker", sees("a", got))
	if err := g.Start(ctx); err != nil {
		t.Fatalf("Start = %v", err)
	}
	if err := g.Stop(ctx); err != nil {
		t.Errorf("Stop = %v, want nil", err)
	}
	for _, phase := range []string{"a start", "a stop"} {
		if got[phase].name != "worker" || got[phase].correlation != "" {
			t.Errorf("%s under %+v, want service worker and no Correlation ID", phase, got[phase])
		}
	}
}

func TestTheExecutionContextOfAGroupStaysOpenWhileItsMembersRun(t *testing.T) {
	key := execctx.NewKey[string]("state")
	inBubble(t, func(t *testing.T, b *bench) {
		var ctx context.Context
		f := b.fake("f")
		f.onStart = func(c context.Context) error { ctx = c; return nil }
		b.run(nil, NewGroup("g", f))
		key.Set(ctx, "running")
		b.cancel()
		if err := b.returned(); err != nil {
			t.Errorf("Run = %v, want nil", err)
		}
		key.Set(ctx, "stopped")
		if got, _ := key.Get(ctx); got != "running" {
			t.Errorf("property = %q, want the one set while the member ran", got)
		}
	})
}

func TestAnErrorOfAMemberThatWrapsErrNotStartedRunsNothingTwice(t *testing.T) {
	execctxtest.Start(t, nil)
	runs := 0
	h := newHost(t, nil, NewTask("task", func(context.Context) error { runs++; return execctx.ErrNotStarted }))
	if err := h.Run(t.Context()); !errors.Is(err, execctx.ErrNotStarted) || runs != 1 {
		t.Errorf("Run = %v after %d runs, want %v after one", err, runs, execctx.ErrNotStarted)
	}
}
