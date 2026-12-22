package cli_test

import (
	"bytes"
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	cli "go.vipengele.org/cli/core"
	"go.vipengele.org/cli/spec"
	"go.vipengele.org/commons/logging"
	"go.vipengele.org/commons/redaction"
)

// loggingApp returns an App with opts and a "run" command that records that it ran in ran.
func loggingApp(ran *bool, opts ...cli.Option) *cli.App {
	app := cli.New(identity(), opts...)
	app.Add(&spec.Command{Name: "run", Run: func(context.Context, *spec.Invocation) error {
		*ran = true
		return nil
	}})
	return app
}

func TestWithLoggingDeclaresInheritedFlags(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{name: "root help", args: []string{"--help"}},
		{name: "subcommand help", args: []string{"run", "--help"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var ran bool
			app := loggingApp(&ran, cli.WithVerbose(), cli.WithQuiet(), cli.WithLogging())
			got := runApp(t, app, tt.args...)
			if got.code != cli.ExitOK || got.stderr != "" {
				t.Fatalf("code %d, stderr %q; want 0 and no stderr", got.code, got.stderr)
			}
			for _, s := range []string{"--log-level string", "--log-format string", `(default "text")`} {
				if !strings.Contains(got.stdout, s) {
					t.Errorf("help lacks %q:\n%s", s, got.stdout)
				}
			}
			for _, line := range strings.Split(got.stdout, "\n") {
				if strings.Contains(line, "--log-level") && strings.Contains(line, "(default") {
					t.Errorf("--log-level shows a default: %q", line)
				}
			}
		})
	}
}

func TestWithLoggingRequiresVerboseAndQuiet(t *testing.T) {
	tests := []struct {
		name string
		opts []cli.Option
	}{
		{name: "without WithVerbose", opts: []cli.Option{cli.WithQuiet(), cli.WithLogging()}},
		{name: "without WithQuiet", opts: []cli.Option{cli.WithLogging(), cli.WithVerbose()}},
		{name: "without either", opts: []cli.Option{cli.WithLogging()}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var ran bool
			got := runApp(t, loggingApp(&ran, tt.opts...), "run")
			if got.code != cli.ExitError || got.stdout != "" {
				t.Errorf("code %d, stdout %q; want 1 and no stdout", got.code, got.stdout)
			}
			want := "tool: invalid command tree\n" +
				"  → WithLogging requires WithVerbose and WithQuiet\n"
			if got.stderr != want {
				t.Errorf("stderr %q, want %q", got.stderr, want)
			}
			if ran {
				t.Error("run function called, want none")
			}
		})
	}
}

func TestWithLoggingWithVerboseAndQuietRuns(t *testing.T) {
	restoreDefaultLogger(t)
	var ran bool
	app := loggingApp(&ran, cli.WithLogging(), cli.WithVerbose(), cli.WithQuiet())
	got := runApp(t, app, "run", "--log-level", "debug", "--log-format", "json")
	if got.code != cli.ExitOK || got.stdout != "" || got.stderr != "" {
		t.Errorf("result %+v, want 0 and no output", got)
	}
	if !ran {
		t.Error("run function not called")
	}
}

// restoreDefaultLogger puts back, when t ends, the default logger a WithLogging App replaces.
func restoreDefaultLogger(t *testing.T) {
	t.Helper()
	saved := slog.Default()
	t.Cleanup(func() { slog.SetDefault(saved) })
}

// recordingApp returns an App taking WithLogging, -v and -q, with a "run" command that writes one
// record at each of the levels debug, info, warn and error to the default logger.
func recordingApp() *cli.App {
	app := cli.New(identity(), cli.WithVerbose(), cli.WithQuiet(), cli.WithLogging())
	app.Add(&spec.Command{Name: "run", Run: func(ctx context.Context, _ *spec.Invocation) error {
		slog.DebugContext(ctx, "debug record")
		slog.InfoContext(ctx, "info record")
		slog.WarnContext(ctx, "warn record")
		slog.ErrorContext(ctx, "error record")
		return nil
	}})
	return app
}

// textRecord and jsonRecord return the part of a record of level that names it and its message
// in the text and the JSON format.
func textRecord(level string) string {
	return "level=" + strings.ToUpper(level) + ` msg="` + level + ` record"`
}

func jsonRecord(level string) string {
	return `"level":"` + strings.ToUpper(level) + `","msg":"` + level + ` record"`
}

func TestWithLoggingWritesRecordsToStderr(t *testing.T) {
	levels := []string{"debug", "info", "warn", "error"}
	tests := []struct {
		name   string
		args   []string
		record func(string) string
		want   []string
	}{
		{name: "default", args: nil, record: textRecord,
			want: []string{"info", "warn", "error"}},
		{name: "-v", args: []string{"-v"}, record: textRecord,
			want: []string{"debug", "info", "warn", "error"}},
		{name: "--verbose", args: []string{"--verbose"}, record: textRecord,
			want: []string{"debug", "info", "warn", "error"}},
		{name: "-q", args: []string{"-q"}, record: textRecord,
			want: []string{"error"}},
		{name: "--log-level warn", args: []string{"--log-level", "warn"}, record: textRecord,
			want: []string{"warn", "error"}},
		{name: "--log-level DEBUG", args: []string{"--log-level=DEBUG"}, record: textRecord,
			want: []string{"debug", "info", "warn", "error"}},
		{name: "--log-level error", args: []string{"--log-level", "error"}, record: textRecord,
			want: []string{"error"}},
		{name: "--log-format text", args: []string{"--log-format", "text"}, record: textRecord,
			want: []string{"info", "warn", "error"}},
		{name: "json default", args: []string{"--log-format", "json"}, record: jsonRecord,
			want: []string{"info", "warn", "error"}},
		{name: "json -v", args: []string{"--log-format=json", "-v"}, record: jsonRecord,
			want: []string{"debug", "info", "warn", "error"}},
		{name: "json -q", args: []string{"-q", "--log-format", "json"}, record: jsonRecord,
			want: []string{"error"}},
		{name: "json --log-level warn", args: []string{"--log-format", "json", "--log-level", "warn"},
			record: jsonRecord, want: []string{"warn", "error"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			restoreDefaultLogger(t)
			got := runApp(t, recordingApp(), append([]string{"run"}, tt.args...)...)
			if got.code != cli.ExitOK || got.stdout != "" {
				t.Fatalf("code %d, stdout %q, stderr %q; want 0 and no stdout", got.code, got.stdout, got.stderr)
			}
			lines := strings.Split(strings.TrimSuffix(got.stderr, "\n"), "\n")
			if len(lines) != len(tt.want) {
				t.Fatalf("stderr holds %d records, want %d:\n%s", len(lines), len(tt.want), got.stderr)
			}
			for _, level := range levels {
				wanted := slices.Contains(tt.want, level)
				if found := strings.Contains(got.stderr, tt.record(level)); found != wanted {
					t.Errorf("%s record written %t, want %t:\n%s", level, found, wanted, got.stderr)
				}
			}
		})
	}
}

func TestWithLoggingUsageErrors(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
	}{
		{name: "--log-level with -v", args: []string{"--log-level", "debug", "-v"},
			want: "tool: run: --log-level and --verbose cannot be used together\n"},
		{name: "--log-level=info with -v", args: []string{"--log-level=info", "-v"},
			want: "tool: run: --log-level and --verbose cannot be used together\n"},
		{name: "--log-level with -q", args: []string{"-q", "--log-level", "warn"},
			want: "tool: run: --log-level and --quiet cannot be used together\n"},
		{name: "invalid --log-level", args: []string{"--log-level", "loud"},
			want: "tool: run: --log-level must be debug, info, warn or error, not \"loud\"\n"},
		{name: "empty --log-level", args: []string{"--log-level="},
			want: "tool: run: --log-level must be debug, info, warn or error, not \"\"\n"},
		{name: "invalid --log-format", args: []string{"--log-format", "yaml"},
			want: "tool: run: --log-format must be text or json, not \"yaml\"\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			restoreDefaultLogger(t)
			before := slog.Default()
			var ran bool
			app := loggingApp(&ran, cli.WithVerbose(), cli.WithQuiet(), cli.WithLogging())
			got := runApp(t, app, append([]string{"run"}, tt.args...)...)
			if got.code != cli.ExitUsage || got.stdout != "" || got.stderr != tt.want {
				t.Errorf("result %+v, want code %d, no stdout and stderr %q", got, cli.ExitUsage, tt.want)
			}
			if ran {
				t.Error("run function called, want none")
			}
			if slog.Default() != before {
				t.Error("default logger replaced, want it left as it was")
			}
		})
	}
}

func TestLoggerFromReturnsTheInstalledDefault(t *testing.T) {
	restoreDefaultLogger(t)
	var (
		got *logging.Logger
		ok  bool
		def *slog.Logger
	)
	app := cli.New(identity(), cli.WithVerbose(), cli.WithQuiet(), cli.WithLogging())
	app.Add(&spec.Command{Name: "run", Run: func(ctx context.Context, _ *spec.Invocation) error {
		got, ok = cli.LoggerFrom(ctx)
		def = slog.Default()
		return nil
	}})
	res := runApp(t, app, "run")
	if res.code != cli.ExitOK {
		t.Fatalf("result %+v, want 0", res)
	}
	if !ok || got == nil {
		t.Fatalf("LoggerFrom = %v, %t; want a logger and true", got, ok)
	}
	if got.Handler() != def.Handler() {
		t.Error("LoggerFrom returned a logger whose handler slog.Default does not write through")
	}
}

func TestLoggerFromWithoutWithLogging(t *testing.T) {
	if got, ok := cli.LoggerFrom(t.Context()); ok || got != nil {
		t.Errorf("LoggerFrom = %v, %t; want nil and false", got, ok)
	}
	var (
		got *logging.Logger
		ok  = true
	)
	app := cli.New(identity(), cli.WithVerbose(), cli.WithQuiet())
	app.Add(&spec.Command{Name: "run", Run: func(ctx context.Context, _ *spec.Invocation) error {
		got, ok = cli.LoggerFrom(ctx)
		return nil
	}})
	if res := runApp(t, app, "run"); res.code != cli.ExitOK {
		t.Fatalf("result %+v, want 0", res)
	}
	if ok || got != nil {
		t.Errorf("LoggerFrom = %v, %t in a run without WithLogging; want nil and false", got, ok)
	}
}

func TestWithLoggingAndWithConfig(t *testing.T) {
	tests := []struct {
		name    string
		content string
		code    int
		ran     bool
	}{
		{name: "config loads", content: "port: 9090\n", code: cli.ExitOK, ran: true},
		{name: "config fails", content: "port: [1]\n", code: cli.ExitError, ran: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			restoreDefaultLogger(t)
			before := slog.Default()
			var (
				ran       bool
				logger    *logging.Logger
				hasLogger bool
				def       *slog.Logger
				conf      toolConfig
			)
			app := cli.New(identity(), cli.WithConfig(toolDefaults()), cli.WithLogging(),
				cli.WithVerbose(), cli.WithQuiet())
			app.Add(&spec.Command{Name: "run", Run: func(ctx context.Context, _ *spec.Invocation) error {
				ran = true
				logger, hasLogger = cli.LoggerFrom(ctx)
				def = slog.Default()
				r, _ := cli.ConfigFrom[toolConfig](ctx)
				conf = r.Value()
				return nil
			}})
			got := newConfigEnv(t, tt.content).run(t, app, "run")
			if got.code != tt.code {
				t.Fatalf("result %+v, want code %d", got, tt.code)
			}
			if ran != tt.ran {
				t.Fatalf("run function called %t, want %t", ran, tt.ran)
			}
			if !tt.ran {
				if !strings.Contains(got.stderr, "config.yaml:1") {
					t.Errorf("stderr %q, want the configuration error", got.stderr)
				}
				if slog.Default() != before {
					t.Error("default logger replaced after a configuration failure, want it left as it was")
				}
				return
			}
			if conf.Port != 9090 {
				t.Errorf("run saw port %d, want 9090 from the file", conf.Port)
			}
			if !hasLogger || logger == nil {
				t.Fatalf("LoggerFrom = %v, %t; want a logger and true", logger, hasLogger)
			}
			if logger.Handler() != def.Handler() {
				t.Error("LoggerFrom returned a logger whose handler slog.Default does not write through")
			}
			if def == before {
				t.Error("default logger not replaced, want the one WithLogging installs")
			}
		})
	}
}

func TestWithLoggingRunsBeforeEveryPreRunHook(t *testing.T) {
	restoreDefaultLogger(t)
	var order []string
	app := cli.New(identity(), cli.WithVerbose(), cli.WithQuiet(), cli.WithLogging(),
		cli.WithPreRun(func(ctx context.Context, _ *spec.Invocation, _ spec.CommandInfo) (context.Context, error) {
			slog.DebugContext(ctx, "pre-run record")
			order = append(order, "pre-run")
			return ctx, nil
		}))
	app.Add(&spec.Command{Name: "run", Run: func(context.Context, *spec.Invocation) error {
		order = append(order, "run")
		return nil
	}})
	got := runApp(t, app, "run", "-v")
	if got.code != cli.ExitOK || !strings.Contains(got.stderr, `msg="pre-run record"`) {
		t.Errorf("result %+v, want 0 and the pre-run hook's record on stderr", got)
	}
	if !slices.Equal(order, []string{"pre-run", "run"}) {
		t.Errorf("order %v, want [pre-run run]", order)
	}
}

// toolTokenRun is the run after the prefix "tkn_" of a token of a tool's own, which only
// [cli.WithRedaction] redacts.
const toolTokenRun = "fakefakefake"

// secretApp returns an App taking WithLogging, -v and -q and opts, with a "run" command that logs
// a "tkn_" token and a bearer token of the default redaction, and writes tail, a line without its newline, to the
// writer LogWriterFrom returns.
func secretApp(tail string, opts ...cli.Option) *cli.App {
	app := cli.New(identity(), append([]cli.Option{cli.WithVerbose(), cli.WithQuiet(), cli.WithLogging()}, opts...)...)
	app.Add(&spec.Command{Name: "run", Run: func(ctx context.Context, _ *spec.Invocation) error {
		slog.InfoContext(ctx, "token tkn_"+toolTokenRun+" auth Bearer basesecret99")
		if tail != "" {
			w, _ := cli.LogWriterFrom(ctx)
			_, _ = w.Write([]byte(tail))
		}
		return nil
	}})
	return app
}

func TestWithRedactionRedactsToolPrefixes(t *testing.T) {
	for _, format := range []string{"text", "json"} {
		t.Run(format, func(t *testing.T) {
			restoreDefaultLogger(t)
			app := secretApp("", cli.WithRedaction(redaction.NewRedaction().Prefixes("tkn_")))
			got := runApp(t, app, "run", "--log-format", format)
			if got.code != cli.ExitOK {
				t.Fatalf("result %+v, want 0", got)
			}
			for _, secret := range []string{toolTokenRun, "basesecret99"} {
				if strings.Contains(got.stderr, secret) {
					t.Errorf("stderr holds %q:\n%s", secret, got.stderr)
				}
			}
			if !strings.Contains(got.stderr, "token") {
				t.Errorf("stderr lacks the record:\n%s", got.stderr)
			}
		})
	}
}

// TestWithLoggingWritesHeldMarkerStartAtEnd pins that the end of the run writes the start of a
// marker held after a dropped token, which a flush that keeps it back would never write.
func TestWithLoggingWritesHeldMarkerStartAtEnd(t *testing.T) {
	restoreDefaultLogger(t)
	app := cli.New(identity(), cli.WithVerbose(), cli.WithQuiet(), cli.WithLogging(),
		cli.WithRedaction(redaction.NewRedaction().Prefixes("ghp_")))
	app.Add(&spec.Command{Name: "run", Run: func(ctx context.Context, _ *spec.Invocation) error {
		w, _ := cli.LogWriterFrom(ctx)
		_, _ = w.Write([]byte("x ghp_abc[REDACTED:foo"))
		return nil
	}})
	got := runApp(t, app, "run")
	if got.code != cli.ExitOK || !strings.HasSuffix(got.stderr, "ghp_[REDACTED][REDACTED:foo") {
		t.Errorf("result %+v, want 0 and stderr ending in the redacted token and [REDACTED:foo", got)
	}
}

// TestWithRedactionAccumulates pins that the rules of every WithRedaction are redacted, on top of
// the default of WithLogging.
func TestWithRedactionAccumulates(t *testing.T) {
	restoreDefaultLogger(t)
	app := cli.New(identity(), cli.WithVerbose(), cli.WithQuiet(), cli.WithLogging(),
		cli.WithRedaction(redaction.NewRedaction().Prefixes("tkn_")),
		cli.WithRedaction(redaction.NewRedaction().Keys("tenant")),
		cli.WithRedaction(redaction.NewRedaction().Payment()))
	app.Add(&spec.Command{Name: "run", Run: func(ctx context.Context, _ *spec.Invocation) error {
		slog.InfoContext(ctx, "token tkn_"+toolTokenRun+" auth Bearer basesecret99",
			"tenant", "acme-corp", "card", "4111 1111 1111 1111", "ssn", "123-45-6789")
		return nil
	}})
	got := runApp(t, app, "run")
	for _, secret := range []string{toolTokenRun, "basesecret99", "acme-corp", "4111 1111", "45-6789"} {
		if strings.Contains(got.stderr, secret) {
			t.Errorf("stderr holds %q:\n%s", secret, got.stderr)
		}
	}
	for _, want := range []string{"tkn_[REDACTED]", "tenant=[REDACTED]", "card=[REDACTED:card]", "ssn=[REDACTED:ssn]"} {
		if !strings.Contains(got.stderr, want) {
			t.Errorf("stderr lacks %q:\n%s", want, got.stderr)
		}
	}
}

// TestDefaultRedactionWithoutWithRedaction pins the default of WithLogging: the HTTP credentials
// and personal identity data, and no other rule.
func TestDefaultRedactionWithoutWithRedaction(t *testing.T) {
	restoreDefaultLogger(t)
	app := cli.New(identity(), cli.WithVerbose(), cli.WithQuiet(), cli.WithLogging())
	app.Add(&spec.Command{Name: "run", Run: func(ctx context.Context, _ *spec.Invocation) error {
		slog.InfoContext(ctx, "token tkn_"+toolTokenRun, "Authorization", "Bearer basesecret99",
			"applicant", "ssn 123-45-6789", "card", "4111 1111 1111 1111")
		w, _ := cli.LogWriterFrom(ctx)
		_, _ = w.Write([]byte("Proxy-Authorization: rawsecret\nemail bob@example.org\n"))
		return nil
	}})
	got := runApp(t, app, "run")
	for _, secret := range []string{"basesecret99", "6789", "rawsecret", "bob@example.org"} {
		if strings.Contains(got.stderr, secret) {
			t.Errorf("stderr holds %q:\n%s", secret, got.stderr)
		}
	}
	for _, want := range []string{
		"Authorization=[REDACTED:credential]", `applicant="ssn [REDACTED:ssn]"`,
		"Proxy-Authorization: [REDACTED:credential]", "email [REDACTED:email]",
		toolTokenRun, "4111 1111 1111 1111",
	} {
		if !strings.Contains(got.stderr, want) {
			t.Errorf("stderr lacks %q:\n%s", want, got.stderr)
		}
	}
}

func TestWithRedactionRequiresWithLogging(t *testing.T) {
	var ran bool
	app := loggingApp(&ran, cli.WithVerbose(), cli.WithQuiet(), cli.WithRedaction(redaction.NewRedaction()))
	got := runApp(t, app, "run")
	want := "tool: invalid command tree\n  → WithRedaction requires WithLogging\n"
	if got.code != cli.ExitError || got.stdout != "" || got.stderr != want {
		t.Errorf("result %+v, want code 1 and stderr %q", got, want)
	}
	if ran {
		t.Error("run function called, want none")
	}
}

func TestLogWriterFrom(t *testing.T) {
	if w, ok := cli.LogWriterFrom(t.Context()); ok || w != nil {
		t.Errorf("LogWriterFrom = %v, %t on a bare context; want nil and false", w, ok)
	}
	restoreDefaultLogger(t)
	var (
		with, without     *redaction.Writer
		okWith, okWithout bool
	)
	app := loggingApp(new(bool), cli.WithVerbose(), cli.WithQuiet(), cli.WithLogging())
	app.Add(&spec.Command{Name: "probe", Run: func(ctx context.Context, _ *spec.Invocation) error {
		with, okWith = cli.LogWriterFrom(ctx)
		return nil
	}})
	plain := cli.New(identity(), cli.WithVerbose(), cli.WithQuiet())
	plain.Add(&spec.Command{Name: "probe", Run: func(ctx context.Context, _ *spec.Invocation) error {
		without, okWithout = cli.LogWriterFrom(ctx)
		return nil
	}})
	if res := runApp(t, app, "probe"); res.code != cli.ExitOK {
		t.Fatalf("result %+v, want 0", res)
	}
	if res := runApp(t, plain, "probe"); res.code != cli.ExitOK {
		t.Fatalf("result %+v, want 0", res)
	}
	if !okWith || with == nil {
		t.Errorf("LogWriterFrom = %v, %t under WithLogging; want a writer and true", with, okWith)
	}
	if okWithout || without != nil {
		t.Errorf("LogWriterFrom = %v, %t without WithLogging; want nil and false", without, okWithout)
	}
}

func TestExecuteFlushesTheLogWriter(t *testing.T) {
	restoreDefaultLogger(t)
	app := secretApp("partial Bearer basesecret99",
		cli.WithRedaction(redaction.NewRedaction().Prefixes("tkn_")))
	got := runApp(t, app, "run")
	if got.code != cli.ExitOK {
		t.Fatalf("result %+v, want 0", got)
	}
	if !strings.Contains(got.stderr, "partial Bearer ") {
		t.Errorf("stderr lacks the unterminated line:\n%s", got.stderr)
	}
	if strings.Contains(got.stderr, "basesecret99") {
		t.Errorf("stderr holds the secret of the unterminated line:\n%s", got.stderr)
	}
}

// TestExecuteFlushesTheLogWriterWhenTheRunPanics pins that the held bytes of an unterminated line
// reach stderr, redacted, while a run's panic unwinds to the caller of ExecuteArgs, on the
// caller's goroutine without Interrupts and on the run's own goroutine with them.
func TestExecuteFlushesTheLogWriterWhenTheRunPanics(t *testing.T) {
	type panicValue struct{ msg string }
	want := &panicValue{msg: "run panicked"}
	tests := []struct {
		name       string
		interrupts chan struct{}
	}{
		{name: "without interrupts"},
		{name: "with interrupts", interrupts: make(chan struct{})},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			restoreDefaultLogger(t)
			app := cli.New(identity(), cli.WithVerbose(), cli.WithQuiet(), cli.WithLogging(),
				cli.WithRedaction(redaction.NewRedaction().Prefixes("tkn_")))
			app.Add(&spec.Command{Name: "run", Run: func(ctx context.Context, _ *spec.Invocation) error {
				w, _ := cli.LogWriterFrom(ctx)
				_, _ = w.Write([]byte("partial tkn_" + toolTokenRun))
				panic(want)
			}})
			var stderr bytes.Buffer
			env := &spec.Env{Stderr: &stderr, WorkDir: t.TempDir(), Interrupts: tt.interrupts}
			got := func() (v any) {
				defer func() { v = recover() }()
				app.ExecuteArgs(env, []string{"run"})
				return nil
			}()
			if got != want {
				t.Fatalf("recovered %v, want %v", got, want)
			}
			if !strings.Contains(stderr.String(), "partial ") {
				t.Errorf("stderr lacks the unterminated line:\n%s", stderr.String())
			}
			if strings.Contains(stderr.String(), toolTokenRun) {
				t.Errorf("stderr holds the secret of the unterminated line:\n%s", stderr.String())
			}
		})
	}
}

// lockedBuffer is a [bytes.Buffer] safe for a run that writes to it while the test reads it.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestAbandonedRunIsFlushedWhenItEnds pins that a run abandoned on a second interrupt keeps its
// held bytes until it ends: a flush when ExecuteArgs returns would write the header name the run
// has only begun, and the rest of the name with its secret would then match nothing.
func TestAbandonedRunIsFlushedWhenItEnds(t *testing.T) {
	restoreDefaultLogger(t)
	started, resume := make(chan struct{}), make(chan struct{})
	app := cli.New(identity(), cli.WithVerbose(), cli.WithQuiet(), cli.WithLogging())
	app.Add(&spec.Command{Name: "run", Run: func(ctx context.Context, _ *spec.Invocation) error {
		w, _ := cli.LogWriterFrom(ctx)
		_, _ = w.Write([]byte("Author"))
		close(started)
		<-resume
		_, _ = w.Write([]byte("ization: secret\nend "))
		_, _ = w.Write([]byte("Bearer tok123"))
		return nil
	}})

	var stderr lockedBuffer
	ch := make(chan struct{}, 2)
	codes := make(chan int, 1)
	go func() {
		codes <- app.ExecuteArgs(&spec.Env{Stderr: &stderr, WorkDir: t.TempDir(), Interrupts: ch}, []string{"run"})
	}()
	<-started
	ch <- struct{}{}
	ch <- struct{}{}
	select {
	case code := <-codes:
		if code != cli.ExitInterrupted {
			t.Fatalf("code %d, want %d", code, cli.ExitInterrupted)
		}
	case <-time.After(10 * time.Second):
		close(resume)
		t.Fatal("ExecuteArgs did not return after the second interrupt")
	}
	if got := stderr.String(); got != "" {
		t.Errorf("stderr %q when ExecuteArgs returns, want the held bytes still held", got)
	}
	close(resume)

	const want = "Authorization: [REDACTED:credential]\nend Bearer [REDACTED:credential]"
	deadline := time.Now().Add(10 * time.Second)
	for stderr.String() != want && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := stderr.String(); got != want {
		t.Errorf("stderr %q after the abandoned run ends, want %q", got, want)
	}
}

func TestChainHooksOfNoHooksIsNil(t *testing.T) {
	if got := cli.ChainHooks(); got != nil {
		t.Error("ChainHooks() is not nil, want nil")
	}
	if got := cli.ChainHooks(nil, nil); got != nil {
		t.Error("ChainHooks(nil, nil) is not nil, want nil")
	}
}
