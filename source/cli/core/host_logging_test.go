package cli_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	cli "go.vipengele.org/cli/core"
	"go.vipengele.org/cli/spec"
	"go.vipengele.org/commons/clock/clocktest"
	"go.vipengele.org/commons/logging"
	"go.vipengele.org/commons/redaction"
	"go.vipengele.org/host"
)

// logged are the standard flags [cli.UseLogging] needs.
func logged(opts ...cli.Option) []cli.Option {
	return append([]cli.Option{cli.WithVerbose(), cli.WithQuiet()}, opts...)
}

// writeRecords logs one record at each level through the logger of the command.
func writeRecords(ctx context.Context) error {
	logger, ok := cli.LoggerFrom(ctx)
	if !ok {
		return errors.New("no logger")
	}
	logger.DebugContext(ctx, "at-debug")
	logger.InfoContext(ctx, "at-info")
	logger.WarnContext(ctx, "at-warn")
	logger.ErrorContext(ctx, "at-error")
	return nil
}

func TestUseLoggingLevelAndFormat(t *testing.T) {
	const fileError = "logging:\n  level: error\n  format: json\n"
	levels := []string{"at-debug", "at-info", "at-warn", "at-error"}
	tests := []struct {
		name  string
		file  string
		args  []string
		level int
		json  bool
	}{
		{name: "defaults", level: 1},
		{name: "configuration", file: fileError, level: 3, json: true},
		{name: "level flag", file: fileError, args: []string{"--log-level", "warn"}, level: 2, json: true},
		{name: "verbose", file: fileError, args: []string{"-v"}, json: true},
		{name: "quiet", file: "logging:\n  level: debug\n", args: []string{"-q"}, level: 3},
		{name: "format flag", file: fileError, args: []string{"--log-format=text"}, level: 3},
		{name: "format flag without configuration", args: []string{"--log-format", "json"}, level: 1, json: true},
		{name: "value of another flag", args: []string{"--note", "-v"}, level: 1},
		{name: "after the end of the flags", args: []string{"--", "--log-level=debug"}, level: 1},
	}
	for _, tt := range tests {
		for _, loggingFirst := range []bool{true, false} {
			t.Run(tt.name+"/logging first "+strconv.FormatBool(loggingFirst), func(t *testing.T) {
				f := newConfigured(t, tt.file, append([]string{"run"}, tt.args...), logged()...)
				note := spec.StringFlag("note", "a note")
				f.app.Add(&spec.Command{
					Name: "run", Summary: "Run", Flags: []spec.Flag{note}, Args: spec.AnyArgs(),
					Run: func(ctx context.Context, _ *spec.Invocation) error {
						f.host.Add(host.NewService("server", func(ctx context.Context) error {
							f.host.Logger().ErrorContext(ctx, "from-service")
							f.signals <- os.Interrupt
							return blocked(ctx)
						}))
						return writeRecords(ctx)
					},
				})
				if loggingFirst {
					cli.UseLogging(f.host, f.app)
					cli.UseConfiguration(f.host, f.app, hostSettings{})
				} else {
					cli.UseConfiguration(f.host, f.app, hostSettings{})
					cli.UseLogging(f.host, f.app)
				}

				got := f.run()
				if got.code != cli.ExitOK {
					t.Fatalf("code %d, stderr %q", got.code, got.stderr)
				}
				for i, record := range levels[:3] {
					if strings.Contains(got.stderr, record) != (i >= tt.level) {
						t.Errorf("record %q: stderr %q", record, got.stderr)
					}
				}
				for _, record := range []string{"at-error", "from-service"} {
					text, asJSON := "msg="+record, `"msg":"`+record+`"`
					if strings.Contains(got.stderr, asJSON) != tt.json || strings.Contains(got.stderr, text) == tt.json {
						t.Errorf("record %q in JSON %t: stderr %q", record, tt.json, got.stderr)
					}
				}
			})
		}
	}
}

func TestQuietSilencesTheRecordsOfTheHost(t *testing.T) {
	var records bytes.Buffer
	initial, err := logging.New(logging.Options{Writer: &records})
	if err != nil {
		t.Fatal(err)
	}
	f := newUnadded(t, []string{"run", "-q"}, []host.Option{host.WithLogger(initial)}, logged()...)
	f.app.Add(runCommand(func(context.Context) error { return nil }))
	cli.UseConfiguration(f.host, f.app, hostSettings{})
	cli.UseLogging(f.host, f.app)
	f.host.Add(f.app.Task(f.host))

	got := f.run()
	if got.code != cli.ExitOK || got.stderr != "" || records.Len() != 0 {
		t.Errorf("code %d, stderr %q, initial logger %q; want code 0 and nothing written",
			got.code, got.stderr, records.String())
	}
}

func TestUseLoggingRefusesTheCommandLine(t *testing.T) {
	tests := []struct {
		args   []string
		stderr string
	}{
		{args: []string{"--log-level", "loud"}, stderr: "tool: run: --log-level must be debug, info, warn or error, not \"loud\"\n"},
		{args: []string{"--log-level", "debug", "-v"}, stderr: "tool: run: --log-level and --verbose cannot be used together\n"},
		{args: []string{"--log-format", "xml"}, stderr: "tool: run: --log-format must be text or json, not \"xml\"\n"},
	}
	for _, tt := range tests {
		t.Run(strings.Join(tt.args, " "), func(t *testing.T) {
			f := newConfigured(t, "", append([]string{"run"}, tt.args...), logged()...)
			f.app.Add(runCommand(func(context.Context) error { return errors.New("ran") }))
			cli.UseLogging(f.host, f.app)

			got := f.run()
			// The records of the Host come ahead of and after the error.
			if got.code != cli.ExitUsage || strings.Count(got.stderr, tt.stderr) != 1 {
				t.Errorf("code %d, stderr %q; want code 2 and %q once", got.code, got.stderr, tt.stderr)
			}
		})
	}
}

func TestUseLoggingRefusesAConfiguredValue(t *testing.T) {
	tests := map[string]string{
		"logging:\n  level: loud\n": `logging.level must be debug, info, warn or error, not "loud"`,
		"logging:\n  format: xml\n": `logging.format must be text or json, not "xml"`,
	}
	for file, want := range tests {
		t.Run(want, func(t *testing.T) {
			ran := false
			f := newConfigured(t, file, []string{"run"}, logged()...)
			f.app.Add(runCommand(func(context.Context) error { ran = true; return nil }))
			cli.UseLogging(f.host, f.app)
			cli.UseConfiguration(f.host, f.app, hostSettings{})

			got := f.run()
			if got.code != cli.ExitError || ran || strings.Count(got.stderr, want) != 1 {
				t.Errorf("code %d, ran %t, stderr %q; want code 1 and %q once", got.code, ran, got.stderr, want)
			}
		})
	}
}

func TestUseLoggingRedacts(t *testing.T) {
	f := newConfigured(t, "", []string{"run"},
		logged(cli.WithRedaction(redaction.NewRedaction().Prefixes("ghp_")))...)
	f.app.Add(runCommand(func(ctx context.Context) error {
		logger, _ := cli.LoggerFrom(ctx)
		logger.InfoContext(ctx, "call", "Authorization", "Bearer abc123", "token", "ghp_def456")
		w, ok := cli.LogWriterFrom(ctx)
		if !ok {
			return errors.New("no writer")
		}
		_, err := w.Write([]byte("raw ghp_ghi789\nunfinished ghp_jkl012"))
		return err
	}))
	cli.UseLogging(f.host, f.app)

	got := f.run()
	for _, secret := range []string{"abc123", "def456", "ghi789", "jkl012"} {
		if strings.Contains(got.stderr, secret) {
			t.Errorf("stderr holds %q: %q", secret, got.stderr)
		}
	}
	if got.code != cli.ExitOK || !strings.Contains(got.stderr, "unfinished ") {
		t.Errorf("code %d, stderr %q; want the unfinished line written", got.code, got.stderr)
	}
}

func TestHostedLoggingOptionsNeedUseLogging(t *testing.T) {
	redacting := cli.WithRedaction(redaction.NewRedaction().Prefixes("ghp_"))
	tests := []struct {
		name string
		opts []cli.Option
		own  bool // the Host has a logger of host.WithLogger
	}{
		{name: "WithLogging", opts: logged(cli.WithLogging())},
		{name: "WithRedaction", opts: logged(cli.WithLogging(), redacting)},
		{name: "WithRedaction beside a logger of the Host", opts: logged(cli.WithLogging(), redacting), own: true},
		{name: "WithRedaction without WithLogging", opts: []cli.Option{redacting}},
		{name: "WithRedaction without WithVerbose and WithQuiet", opts: []cli.Option{cli.WithLogging(), redacting}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var records bytes.Buffer
			var hostOpts []host.Option
			if tt.own {
				logger, err := logging.New(logging.Options{Writer: &records})
				if err != nil {
					t.Fatal(err)
				}
				hostOpts = []host.Option{host.WithLogger(logger)}
			}
			ran, started := false, false
			f := newHosted(t, []string{"run"}, hostOpts, tt.opts...)
			f.host.Add(host.NewService("server", func(ctx context.Context) error {
				started = true
				return blocked(ctx)
			}))
			f.app.Add(runCommand(func(ctx context.Context) error {
				ran = true
				logger, _ := cli.LoggerFrom(ctx)
				logger.InfoContext(ctx, "call", "token", "ghp_def456")
				return nil
			}))

			got := f.run()
			if got.code != cli.ExitError || ran || started || !strings.Contains(got.stderr, "use cli.UseLogging") {
				t.Errorf("code %d, ran %t, started %t, stderr %q; want code 1 and cli.UseLogging named",
					got.code, ran, started, got.stderr)
			}
			if written := got.stderr + records.String(); strings.Contains(written, "def456") {
				t.Errorf("the secret is written: %q", written)
			}
		})
	}
}

func TestHostedLoggingOptionsWithUseLogging(t *testing.T) {
	for _, beforeTask := range []bool{true, false} {
		t.Run("before Task "+strconv.FormatBool(beforeTask), func(t *testing.T) {
			f := newUnadded(t, []string{"run"}, nil,
				logged(cli.WithLogging(), cli.WithRedaction(redaction.NewRedaction().Prefixes("ghp_")))...)
			f.app.Add(runCommand(func(ctx context.Context) error {
				logger, _ := cli.LoggerFrom(ctx)
				logger.InfoContext(ctx, "call", "token", "ghp_def456")
				return nil
			}))
			if beforeTask {
				cli.UseLogging(f.host, f.app)
			}
			f.host.Add(f.app.Task(f.host))
			if !beforeTask {
				cli.UseLogging(f.host, f.app)
			}

			got := f.run()
			if got.code != cli.ExitOK || !strings.Contains(got.stderr, "msg=call") || strings.Contains(got.stderr, "def456") {
				t.Errorf("code %d, stderr %q; want the record written redacted", got.code, got.stderr)
			}
		})
	}
}

// held is a member whose Stop blocks until release closes.
type held struct {
	host.Service
	completes bool
	order     int
	release   chan struct{}
}

func (h *held) Completes() bool { return h.completes }
func (h *held) Order() int      { return h.order }

func (h *held) Stop(ctx context.Context) error {
	<-h.release
	return h.Service.Stop(ctx)
}

// observerFunc is a host.Observer that calls itself.
type observerFunc func(host.Event)

func (f observerFunc) Observe(_ context.Context, e host.Event) { f(e) }

func TestReportHoldsTheUnfinishedLineOfAbandonedWork(t *testing.T) {
	boom := errors.New("boom")
	service := func() *held { return &held{Service: host.NewService("held", blocked)} }
	// It completes at once and is stopped last, after the signals companion.
	task := func() *held {
		nothing := func(context.Context) error { return nil }
		return &held{Service: host.NewService("held", nothing), completes: true, order: host.OrderFirst}
	}
	interrupt := func(f *hosted) { f.signals <- os.Interrupt }
	tests := []struct {
		name    string
		beside  func() *held
		then    func(*hosted) // what the command does after its write
		err     error
		flushed bool
	}{
		{name: "clean run", flushed: true},
		{name: "failure", then: func(f *hosted) {
			f.host.Add(host.NewService("bad", func(context.Context) error { return boom }))
		}, err: boom, flushed: true},
		{name: "blocked Stop of a completed Task", beside: task},
		{name: "stop timed out", beside: service, then: interrupt, err: host.ErrStopTimeout},
		{name: "second interrupt", beside: service, then: func(f *hosted) { interrupt(f); interrupt(f) }, err: host.ErrInterrupted},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				clk := clocktest.New(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
				// The grace period is spent once the signals companion has stopped, when only a held
				// Task is left to stop.
				spend := observerFunc(func(e host.Event) {
					if e.Kind == host.EventMemberStopped && e.Member == "signals" {
						clk.Advance(time.Minute)
					}
				})
				f := newUnadded(t, []string{"run"},
					[]host.Option{host.WithClock(clk), host.WithGrace(time.Minute), host.WithObserver(spend)}, logged()...)
				f.app.Add(runCommand(func(ctx context.Context) error {
					w, _ := cli.LogWriterFrom(ctx)
					_, err := w.Write([]byte("unfinished"))
					if tt.then != nil {
						tt.then(f)
					}
					return err
				}))
				cli.UseLogging(f.host, f.app)
				if tt.beside != nil {
					member := tt.beside()
					member.release = make(chan struct{})
					defer close(member.release)
					f.host.Add(member)
				}
				f.host.Add(f.app.Task(f.host))

				result := make(chan error, 1)
				go func() { result <- f.host.Run(t.Context()) }()
				synctest.Wait()
				clk.Advance(time.Minute)
				err := <-result
				if !errors.Is(err, tt.err) {
					t.Fatalf("Run = %v, want %v", err, tt.err)
				}
				f.app.Report(err)
				if got := f.stderr.String(); strings.Contains(got, "unfinished") != tt.flushed {
					t.Errorf("stderr %q, want the unfinished line written: %t", got, tt.flushed)
				}
			})
		})
	}
}

// stuck is a companion whose Stop fails and which never exits. It is stopped last, so that no other
// member is cut short by the grace period it spends.
type stuck struct{}

func (stuck) Name() string                { return "stuck" }
func (stuck) Companion() bool             { return true }
func (stuck) Order() int                  { return host.OrderFirst }
func (stuck) Start(context.Context) error { return nil }
func (stuck) Done() <-chan struct{}       { return nil }
func (stuck) Err() error                  { return nil }
func (stuck) Stop(context.Context) error  { return errors.New("boom") }

func TestReportHoldsTheUnfinishedLineBesideAFailedStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clk := clocktest.New(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
		f := newUnadded(t, []string{"run"}, []host.Option{host.WithClock(clk), host.WithGrace(time.Minute)}, logged()...)
		f.app.Add(runCommand(func(ctx context.Context) error {
			w, _ := cli.LogWriterFrom(ctx)
			_, err := w.Write([]byte("unfinished"))
			return err
		}))
		cli.UseLogging(f.host, f.app)
		// Before the Task, whose signals companion shares the Order of stuck.
		f.host.Add(stuck{})
		f.host.Add(f.app.Task(f.host))

		result := make(chan error, 1)
		go func() { result <- f.host.Run(t.Context()) }()
		synctest.Wait()
		clk.Advance(time.Minute)
		f.app.Report(<-result)

		if got := f.stderr.String(); strings.Contains(got, "unfinished") {
			t.Errorf("the unfinished line is written: %q", got)
		}
	})
}

func TestLogWriterFromWithoutAWriter(t *testing.T) {
	ok := true
	f := newHostedRun(t, func(ctx context.Context) error {
		_, ok = cli.LogWriterFrom(ctx)
		return nil
	})
	f.want(cli.ExitOK, "")
	if ok {
		t.Error("LogWriterFrom reports a writer the logger of the Host does not have")
	}
}
