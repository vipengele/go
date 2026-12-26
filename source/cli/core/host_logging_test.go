package cli_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"testing"

	cli "go.vipengele.org/cli/core"
	"go.vipengele.org/cli/spec"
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

func TestTheConfigurationLoadIsRecordedOnlyWhenVerbose(t *testing.T) {
	for args, want := range map[string]bool{"run": false, "run -v": true} {
		t.Run(args, func(t *testing.T) {
			f := newConfigured(t, "", strings.Fields(args), logged()...)
			f.app.Add(runCommand(func(context.Context) error { return nil }))
			cli.UseConfiguration(f.host, f.app, hostSettings{})
			cli.UseLogging(f.host, f.app)

			got := f.run()
			if recorded := strings.Contains(got.stderr, "configuration loaded"); recorded != want || !want && got.stderr != "" {
				t.Errorf("stderr %q; want the load recorded: %t", got.stderr, want)
			}
		})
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

// newQuietRun is a hosted "run" command with [cli.UseLogging], the prefix rule "ghp_" and fn as its
// run function. Under -q the Host writes no record of its own, which would race with what fn writes
// straight to the unsynchronised standard error.
func newQuietRun(t *testing.T, fn func(context.Context) error) *hosted {
	t.Helper()
	f := newConfigured(t, "", []string{"run", "-q"},
		logged(cli.WithRedaction(redaction.NewRedaction().Prefixes("ghp_")))...)
	f.app.Add(runCommand(fn))
	cli.UseLogging(f.host, f.app)
	return f
}

func TestUseLoggingRedacts(t *testing.T) {
	f := newQuietRun(t, func(ctx context.Context) error {
		logger, _ := cli.LoggerFrom(ctx)
		logger.ErrorContext(ctx, "call", "Authorization", "Bearer abc123", "token", "ghp_def456")
		w, ok := cli.LogWriterFrom(ctx)
		if !ok {
			return errors.New("no writer")
		}
		_, err := w.Write([]byte("raw ghp_ghi789\n"))
		return err
	})

	got := f.run()
	for _, secret := range []string{"abc123", "def456", "ghi789"} {
		if strings.Contains(got.stderr, secret) {
			t.Errorf("stderr holds %q: %q", secret, got.stderr)
		}
	}
	if got.code != cli.ExitOK || !strings.Contains(got.stderr, "raw ") {
		t.Errorf("code %d, stderr %q; want the raw line written", got.code, got.stderr)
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

func TestHostedLogWriterKeepsItsUnfinishedLine(t *testing.T) {
	lines := []struct{ name, chunk, rest, want string }{
		{name: "inside a prefix", chunk: "raw gh", rest: "p_SECRETREST\n", want: "raw ghp_[REDACTED]\n"},
		{name: "inside a token", chunk: "raw ghp_abc", rest: "SECRETREST\n", want: "raw ghp_[REDACTED]\n"},
		{
			name: "before the value of a key", chunk: "Authorization: Bearer ", rest: "SECRETREST\n",
			want: "Authorization: [REDACTED:credential]\n",
		},
	}
	// What else is written while the line is unfinished.
	others := []struct {
		name  string
		write func(ctx context.Context, h *host.Host) error
	}{
		{name: "nothing", write: func(context.Context, *host.Host) error { return nil }},
		{name: "a record", write: func(ctx context.Context, h *host.Host) error {
			h.Logger().ErrorContext(ctx, "from-member")
			return nil
		}},
		{name: "a stream that ends", write: func(ctx context.Context, _ *host.Host) error {
			w, _ := cli.LogWriterFrom(ctx)
			_, err := w.Write([]byte("other"))
			return errors.Join(err, w.Close())
		}},
	}
	for _, line := range lines {
		for _, other := range others {
			t.Run(line.name+"/"+other.name, func(t *testing.T) {
				var f *hosted
				var w *redaction.Writer
				f = newQuietRun(t, func(ctx context.Context) error {
					w, _ = cli.LogWriterFrom(ctx)
					_, err := w.Write([]byte(line.chunk))
					return errors.Join(err, other.write(ctx, f.host))
				})

				got := f.run()
				if got.code != cli.ExitOK {
					t.Fatalf("code %d, stderr %q; want code 0", got.code, got.stderr)
				}
				if _, err := w.Write([]byte(line.rest)); err != nil {
					t.Fatal(err)
				}
				if raw := strings.TrimPrefix(f.stderr.String(), got.stderr); raw != line.want {
					t.Errorf("the line is written as %q after %q; want %q", raw, got.stderr, line.want)
				}
			})
		}
	}
}

func TestHostedLogWriterWritesItsLastLineWhenClosed(t *testing.T) {
	tests := map[string]string{
		"fatal: cannot open repo": "fatal: cannot open repo",
		"fatal: bad ghp_def456":   "fatal: bad ghp_[REDACTED]",
	}
	for tail, want := range tests {
		t.Run(want, func(t *testing.T) {
			f := newQuietRun(t, func(ctx context.Context) error {
				w, _ := cli.LogWriterFrom(ctx)
				_, err := w.Write([]byte(tail))
				return errors.Join(err, w.Close())
			})
			f.want(cli.ExitOK, want)
		})
	}
}

func TestHostedLogWriterWritesToTheStandardErrorOfTheCommand(t *testing.T) {
	var records bytes.Buffer
	logger, err := logging.New(logging.Options{
		Level: slog.LevelError, Writer: &records, Redaction: redaction.NewRedaction().Prefixes("ghp_"),
	})
	if err != nil {
		t.Fatal(err)
	}
	f := newHosted(t, []string{"run"}, []host.Option{host.WithLogger(logger)})
	f.app.Add(runCommand(func(ctx context.Context) error {
		w, _ := cli.LogWriterFrom(ctx)
		_, err := w.Write([]byte("raw ghp_def456\n"))
		return err
	}))
	f.want(cli.ExitOK, "raw ghp_[REDACTED]\n")
	if records.Len() != 0 {
		t.Errorf("the logger of the Host wrote %q; want nothing", records.String())
	}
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
