package cli_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	cli "go.vipengele.org/cli/core"
	"go.vipengele.org/cli/spec"
	"go.vipengele.org/commons/execctx"
	"go.vipengele.org/commons/logging"
	"go.vipengele.org/host"
)

// hosted is an App run as the Task of a Secondary Host, with its streams and its signals.
type hosted struct {
	t              *testing.T
	app            *cli.App
	host           *host.Host
	signals        chan os.Signal
	stdout, stderr bytes.Buffer
}

// newHosted returns an App of opts, with no command yet, added to a Host of its own that runs args.
func newHosted(t *testing.T, args []string, hostOpts []host.Option, opts ...cli.Option) *hosted {
	t.Helper()
	f := newUnadded(t, args, hostOpts, opts...)
	f.host.Add(f.app.Task(f.host))
	return f
}

// newStoppable is newHostedRun with the members of beside added ahead of the Task, and all of them
// in one Group when grouped.
func newStoppable(t *testing.T, grouped bool, fn func(context.Context) error, hostOpts []host.Option,
	beside ...host.Service,
) *hosted {
	t.Helper()
	f := newUnadded(t, []string{"run"}, hostOpts)
	f.app.Add(runCommand(fn))
	members := append(beside, f.app.Task(f.host))
	if grouped {
		members = []host.Service{host.NewGroup("tools", members...)}
	}
	f.host.Add(members...)
	return f
}

// newUnadded returns an App and a Host that runs args, with the Task of the App not yet added.
func newUnadded(t *testing.T, args []string, hostOpts []host.Option, opts ...cli.Option) *hosted {
	t.Helper()
	f := &hosted{t: t, signals: make(chan os.Signal, 2)}
	env := &spec.Env{Stdout: &f.stdout, Stderr: &f.stderr, WorkDir: t.TempDir()}
	f.app = cli.New(identity(), append(opts, cli.WithHostedEnv(env))...)
	h, err := host.New(append([]host.Option{
		host.Secondary(), host.WithArgs(args), host.WithSignalSource(f.signals),
		host.WithLookupEnv(func(string) (string, bool) { return "", false }),
	}, hostOpts...)...)
	if err != nil {
		t.Fatal(err)
	}
	f.host = h
	return f
}

// newHostedRun is newHosted with one command, "run", whose run function is fn, as the command line.
func newHostedRun(t *testing.T, fn func(context.Context) error, opts ...cli.Option) *hosted {
	t.Helper()
	f := newHosted(t, []string{"run"}, nil, opts...)
	f.app.Add(runCommand(fn))
	return f
}

func runCommand(fn func(context.Context) error) *spec.Command {
	return &spec.Command{
		Name: "run", Summary: "Run",
		Run: func(ctx context.Context, _ *spec.Invocation) error { return fn(ctx) },
	}
}

// run runs the Host and has the App report what it came to, as a main does.
func (f *hosted) run() result {
	f.t.Helper()
	code := f.app.Report(f.host.Run(f.t.Context()))
	return result{code: code, stdout: f.stdout.String(), stderr: f.stderr.String()}
}

// want runs the Host and checks the exit code and the whole of standard error.
func (f *hosted) want(code int, stderr string) {
	f.t.Helper()
	if got := f.run(); got.code != code || got.stderr != stderr {
		f.t.Errorf("code %d, stderr %q; want code %d, stderr %q", got.code, got.stderr, code, stderr)
	}
}

// blocked is the run function of a Service that runs until it is stopped.
func blocked(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err()
}

func TestHostedCommandLineBehavesAsExecuteArgs(t *testing.T) {
	tests := []struct {
		name string
		args []string
		add  []*spec.Command
		code int
	}{
		{name: "version", args: []string{"version"}},
		{name: "help", args: []string{"--help"}},
		{name: "no argument"},
		{name: "command", args: []string{"greet", "ada"}},
		{name: "unknown flag", args: []string{"greet", "--bogus"}, code: cli.ExitUsage},
		{name: "unknown command", args: []string{"bogus"}, code: cli.ExitUsage},
		{
			name: "invalid tree", args: []string{"greet"},
			add: []*spec.Command{{Name: "version", Summary: "Taken"}}, code: cli.ExitError,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newHosted(t, tt.args, nil)
			plain := cli.New(identity())
			for _, cmd := range append(newRoot().Commands[:1:1], tt.add...) {
				f.app.Add(cmd)
				plain.Add(cmd)
			}

			got, want := f.run(), runApp(t, plain, tt.args...)
			if got != want {
				t.Errorf("hosted %+v, ExecuteArgs %+v", got, want)
			}
			if got.code != tt.code {
				t.Errorf("code %d, want %d", got.code, tt.code)
			}
		})
	}
}

func TestHostedCommandReadsTheEnvironmentOfTheHost(t *testing.T) {
	lookup := func(name string) (string, bool) { return "value of " + name, true }
	f := newHosted(t, []string{"env"}, []host.Option{host.WithLookupEnv(lookup)})
	f.app.Add(&spec.Command{Name: "env", Summary: "Env", Run: func(_ context.Context, inv *spec.Invocation) error {
		value, _ := inv.Env.LookupEnv("X")
		_, err := fmt.Fprint(inv.Env.Stdout, value)
		return err
	}})
	if got := f.run(); got.stdout != "value of X" {
		t.Errorf("stdout %q, want the value the Host looks up", got.stdout)
	}
}

func TestHostedHandlerAddsAServiceThatRunsUntilASignal(t *testing.T) {
	var f *hosted
	returned, served := false, false
	f = newHostedRun(t, func(context.Context) error {
		f.host.Add(host.NewService("server", func(ctx context.Context, report func(host.Status)) error {
			report(host.Running())
			served = returned
			f.signals <- os.Interrupt
			return blocked(ctx)
		}))
		returned = true
		return nil
	})
	f.want(cli.ExitOK, "")
	if !served {
		t.Error("the service did not run after the handler had returned")
	}
}

func TestHostedFirstSignalCancelsTheHandler(t *testing.T) {
	registered := errors.New("not saved")
	tests := []struct {
		name   string
		err    error
		code   int
		stderr string
	}{
		{name: "returning the end of its context", err: context.Canceled, code: cli.ExitInterrupted},
		{name: "returning nil", code: cli.ExitOK},
		{name: "returning another error", err: registered, code: 7, stderr: "tool: not saved\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var f *hosted
			f = newHostedRun(t, func(ctx context.Context) error {
				f.signals <- os.Interrupt
				<-ctx.Done()
				return tt.err
			}, cli.WithExitCode(7, registered))
			f.want(tt.code, tt.stderr)
		})
	}
}

func TestHostedSecondSignalAbandonsAStuckHandler(t *testing.T) {
	release, exited := make(chan struct{}), make(chan struct{})
	var f *hosted
	f = newHostedRun(t, func(ctx context.Context) error {
		defer close(exited)
		f.signals <- os.Interrupt
		<-ctx.Done()
		f.signals <- os.Interrupt
		<-release
		return nil
	})
	f.want(cli.ExitInterrupted, "")
	close(release)
	<-exited
}

func TestHostedAppHandlesSignalsOnceWhenTheHostAlreadyDoes(t *testing.T) {
	var f *hosted
	f = newHostedRun(t, func(ctx context.Context) error {
		f.signals <- os.Interrupt
		return blocked(ctx)
	})
	host.UseSignals(f.host)
	f.want(cli.ExitInterrupted, "")
}

func TestHostedCommandErrorIsWrittenOnceAndKeepsItsCode(t *testing.T) {
	sentinel := errors.New("conflict")
	tests := []struct {
		name   string
		err    error
		code   int
		stderr string
	}{
		{name: "plain", err: errors.New("boom"), code: cli.ExitError, stderr: "tool: boom\n"},
		{name: "coded", err: spec.Coded(5, errors.New("boom")), code: 5, stderr: "tool: boom\n"},
		{name: "registered", err: fmt.Errorf("save: %w", sentinel), code: 9, stderr: "tool: save\n  → conflict\n"},
		{name: "reported", err: spec.Reported(spec.Coded(6, errors.New("shown"))), code: 6},
		{
			name: "request to stop the host", err: host.ErrStop, code: cli.ExitError,
			stderr: "tool: host: stop requested\n",
		},
		{
			name: "cancellation of a context of its own", err: context.Canceled, code: cli.ExitError,
			stderr: "tool: context canceled\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newHostedRun(t, func(context.Context) error { return tt.err }, cli.WithExitCode(9, sentinel))
			f.want(tt.code, tt.stderr)
		})
	}
}

func TestHostedServiceFailureAfterTheCommandIsWritten(t *testing.T) {
	registered := errors.New("port taken")
	tests := []struct {
		name   string
		err    error
		code   int
		stderr string
	}{
		{name: "plain", err: errors.New("boom"), code: cli.ExitError, stderr: "tool: host: \"server\"\n  → boom\n"},
		{name: "registered", err: registered, code: 4, stderr: "tool: host: \"server\"\n  → port taken\n"},
		{name: "reported", err: spec.Reported(registered), code: 4},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var f *hosted
			f = newHostedRun(t, func(context.Context) error {
				f.host.Add(host.NewService("server", func(_ context.Context, report func(host.Status)) error { report(host.Running()); return tt.err }))
				return nil
			}, cli.WithExitCode(4, registered))
			f.want(tt.code, tt.stderr)
		})
	}
}

func TestHostedCommandFailureBesideAServiceFailure(t *testing.T) {
	const serviceRow = "tool: host: \"server\"\n  → lost\n"

	t.Run("the code of the command wins and both are written", func(t *testing.T) {
		f := newHostedRun(t, func(context.Context) error { return spec.Coded(5, errors.New("boom")) })
		f.host.Add(host.NewService("server", func(ctx context.Context, report func(host.Status)) error {
			report(host.Running())
			<-ctx.Done()
			return errors.New("lost")
		}))
		f.want(5, "tool: boom\n"+serviceRow)
	})

	t.Run("a command cancelled by the failure of a service is not interrupted", func(t *testing.T) {
		running := make(chan struct{})
		f := newHostedRun(t, func(ctx context.Context) error {
			close(running)
			return blocked(ctx)
		})
		f.host.Add(host.NewService("server", func(_ context.Context, report func(host.Status)) error {
			report(host.Running())
			<-running
			return errors.New("lost")
		}))
		f.want(cli.ExitError, serviceRow)
	})
}

// startingService is a Service whose Start is start.
type startingService struct {
	host.Service
	start func(context.Context) error
}

func (s startingService) Start(ctx context.Context) error { return s.start(ctx) }

func TestHostedCommandThatNeverBeganIsInterrupted(t *testing.T) {
	stops := []struct {
		name string
		stop func(f *hosted, cancel context.CancelFunc)
	}{
		{name: "first signal", stop: func(f *hosted, _ context.CancelFunc) { f.signals <- os.Interrupt }},
		{name: "cancelled context of Run", stop: func(_ *hosted, cancel context.CancelFunc) { cancel() }},
	}
	for _, tt := range stops {
		for _, grouped := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, grouped %t", tt.name, grouped), func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				ran := false
				var f *hosted
				slow := startingService{
					Service: host.NewService("slow", nil),
					start: func(ctx context.Context) error {
						tt.stop(f, cancel)
						<-ctx.Done()
						return ctx.Err()
					},
				}
				f = newStoppable(t, grouped, func(context.Context) error { ran = true; return nil }, nil, slow)
				code := f.app.Report(f.host.Run(ctx))
				if code != cli.ExitInterrupted || ran || f.stderr.String() != "" {
					t.Errorf("code %d, ran %t, stderr %q; want code 130, no run and nothing written",
						code, ran, f.stderr.String())
				}
			})
		}
	}
}

// failures counts the EventMemberFailed events of a Host.
type failures struct{ atomic.Int32 }

func (f *failures) Observe(_ context.Context, e host.Event) {
	if e.Kind == host.EventMemberFailed {
		f.Add(1)
	}
}

func TestHostedCancelledCommandIsNotAFailedMember(t *testing.T) {
	for _, grouped := range []bool{false, true} {
		t.Run(fmt.Sprintf("grouped %t", grouped), func(t *testing.T) {
			var failed failures
			var f *hosted
			f = newStoppable(t, grouped, func(ctx context.Context) error {
				f.signals <- os.Interrupt
				return blocked(ctx)
			}, []host.Option{host.WithObserver(&failed)})
			f.want(cli.ExitInterrupted, "")
			if n := failed.Load(); n != 0 {
				t.Errorf("%d members failed, want none", n)
			}
		})
	}
}

// hollow is an error with an Unwrap method that wraps nothing.
type hollow struct{}

func (hollow) Error() string { return "hollow" }

func (hollow) Unwrap() error { return nil }

// uncomparable is an error whose values panic when compared.
type uncomparable []string

func (e uncomparable) Error() string { return strings.Join(e, ", ") }

func TestReport(t *testing.T) {
	tests := []struct {
		name   string
		err    error
		code   int
		stderr string
	}{
		{name: "nil", code: cli.ExitOK},
		{name: "second signal", err: host.ErrInterrupted, code: cli.ExitInterrupted},
		{
			name: "uncomparable error", err: fmt.Errorf("host: %q: %w", "db", uncomparable{"a", "b"}),
			code: cli.ExitError, stderr: "tool: host: \"db\"\n  → a, b\n",
		},
		{
			name: "reported error beside another", err: errors.Join(spec.Reported(errors.New("shown")), errors.New("lost")),
			code: cli.ExitError, stderr: "tool: lost\n",
		},
		{name: "error that unwraps to nil", err: hollow{}, code: cli.ExitError, stderr: "tool: hollow\n"},
		{
			name: "layer around a reported error and another", code: cli.ExitError, stderr: "tool: lost\n",
			err: fmt.Errorf("layer: %w", errors.Join(spec.Reported(errors.New("shown")), errors.New("lost"))),
		},
		{
			name: "panic with a reported error", code: cli.ExitError,
			err:    &host.PanicError{Member: "db", Value: spec.Reported(spec.Coded(5, errors.New("boom")))},
			stderr: "tool: host: \"db\" panicked\n  → boom\n",
		},
		{
			name: "two panics", code: cli.ExitError,
			err: errors.Join(
				&host.PanicError{Member: "db", Value: "boom", Stack: []byte("stack of db\n")},
				fmt.Errorf("group: %w", &host.PanicError{Member: "web", Value: "bang", Stack: []byte("stack of web\n")}),
			),
			stderr: "tool: 2 errors\n  • host: \"db\" panicked: boom\n  • group\n    → host: \"web\" panicked: bang\n" +
				"stack of db\nstack of web\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stderr bytes.Buffer
			app := cli.New(identity(), cli.WithHostedEnv(&spec.Env{Stderr: &stderr}))
			if code := app.Report(tt.err); code != tt.code || stderr.String() != tt.stderr {
				t.Errorf("code %d, stderr %q; want code %d, stderr %q", code, stderr.String(), tt.code, tt.stderr)
			}
		})
	}
}

func TestHostedCommandInAGroupIsWrittenOnce(t *testing.T) {
	var stderr bytes.Buffer
	app := cli.New(identity(), cli.WithHostedEnv(&spec.Env{Stderr: &stderr}))
	app.Add(runCommand(func(context.Context) error { return spec.Coded(5, errors.New("boom")) }))
	h, err := host.New(host.Secondary(), host.WithArgs([]string{"run"}), host.WithSignalSource(make(chan os.Signal)))
	if err != nil {
		t.Fatal(err)
	}
	g := host.NewGroup("tools")
	g.Add(app.Task(h))
	h.Add(g)
	if code := app.Report(h.Run(t.Context())); code != 5 || stderr.String() != "tool: boom\n" {
		t.Errorf("code %d, stderr %q; want code 5 and the error once", code, stderr.String())
	}
}

func TestHostedPanicIsWritten(t *testing.T) {
	f := newHostedRun(t, panicking)
	got := f.run()
	stack, ok := strings.CutPrefix(got.stderr, "tool: host: \"command line\" panicked: boom\n")
	if got.code != cli.ExitError || !ok || !strings.Contains(stack, "core_test.panicking(") ||
		!strings.Contains(stack, "host_test.go:") {
		t.Errorf("code %d, stderr %q; want code 1, the panic and the stack of panicking", got.code, got.stderr)
	}
}

func panicking(context.Context) error { panic("boom") }

func TestHostedAppRefusesAnInitialiser(t *testing.T) {
	ran := false
	f := newHostedRun(t, func(context.Context) error { ran = true; return nil },
		cli.WithInitialiser(func(context.Context) error { ran = true; return nil }))
	got := f.run()
	if got.code != cli.ExitError || !strings.Contains(got.stderr, "use host.WithInitialiser") {
		t.Errorf("code %d, stderr %q; want code 1 and a pointer to host.WithInitialiser", got.code, got.stderr)
	}
	if ran {
		t.Error("the initialiser or the command ran")
	}
}

func TestHostedCommandLogsThroughTheLoggerOfTheHost(t *testing.T) {
	var logs bytes.Buffer
	logger, err := logging.New(logging.Options{Writer: &logs})
	if err != nil {
		t.Fatal(err)
	}
	before := slog.Default()
	f := newHosted(t, []string{"run"}, []host.Option{host.WithLogger(logger)})
	f.app.Add(runCommand(func(ctx context.Context) error {
		if got, ok := cli.LoggerFrom(ctx); !ok || got != logger {
			t.Errorf("LoggerFrom = %p, %t; want the logger of the Host", got, ok)
		}
		f.host.Add(host.NewTask("after", func(context.Context) error {
			if logs.Len() > 0 {
				t.Errorf("logs %q; want the unfinished line held once the command has ended", logs.String())
			}
			return nil
		}))
		_, err := logger.Writer().Write([]byte("unfinished"))
		return err
	}))
	f.want(cli.ExitOK, "")
	if slog.Default() != before {
		t.Error("the run replaced slog's default logger")
	}
}

func TestHostedCommandWithoutWorkingDirectory(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("removing the working directory of a process is reported by os.Getwd on Linux")
	}
	dir := t.TempDir()
	stderr, err := os.Create(filepath.Join(dir, "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stderr.Close() }()
	process := os.Stderr
	os.Stderr = stderr
	defer func() { os.Stderr = process }()

	e := newConfigEnv(t, "name: [\n")
	h, err := host.New(host.Secondary(), host.WithArgs([]string{"run", "-q"}),
		host.WithLookupEnv(func(name string) (string, bool) { return e.home, name == "TOOL_HOME" }))
	if err != nil {
		t.Fatal(err)
	}
	ran := false
	app := cli.New(identity(), logged(cli.WithLogging())...)
	app.Add(runCommand(func(context.Context) error { ran = true; return nil }))
	cli.UseLogging(h, app)
	h.Add(app.Task(h))
	gone := filepath.Join(dir, "gone")
	if err := os.Mkdir(gone, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(gone)
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	// The command reports the missing directory, which a configuration step would hide behind the
	// broken file.
	cli.UseConfiguration(h, app, hostSettings{})

	code := app.Report(h.Run(t.Context()))
	out, err := os.ReadFile(stderr.Name())
	if err != nil {
		t.Fatal(err)
	}
	if code != cli.ExitError || ran || !strings.Contains(string(out), "tool: getwd") {
		t.Errorf("code %d, ran %t, stderr %q; want code 1 and the missing directory", code, ran, out)
	}
}

func TestHostedCommandRunsInAUnitOfWorkOfTheTool(t *testing.T) {
	var correlationID, service string
	f := newHostedRun(t, func(ctx context.Context) error {
		correlationID, service = execctx.CorrelationID(ctx), execctx.ServiceName(ctx)
		return nil
	})
	f.want(cli.ExitOK, "")
	if correlationID == "" || service != "tool" {
		t.Errorf("Correlation ID %q, service name %q; want one, and tool", correlationID, service)
	}
}
