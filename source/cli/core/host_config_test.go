package cli_test

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	cli "go.vipengele.org/cli/core"
	"go.vipengele.org/cli/spec"
	"go.vipengele.org/commons/logging"
	"go.vipengele.org/host"
)

// hostSettings is the configuration a Host loads in these tests.
type hostSettings struct {
	Name    string
	Logging struct {
		Level  string
		Format string
	}
}

// requiredSettings rejects its own defaults.
type requiredSettings struct{ Name string }

// Validate requires a name.
func (s *requiredSettings) Validate() error {
	if s.Name == "" {
		return errors.New("name is required")
	}
	return nil
}

// newConfigured is newHosted with the configuration file of the tool holding file, when it is not
// "", and with a Host that writes no record of its own ahead of its logging step.
func newConfigured(t *testing.T, file string, args []string, opts ...cli.Option) *hosted {
	t.Helper()
	e := newConfigEnv(t, file)
	quiet, err := logging.New(logging.Options{Writer: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	lookup := func(name string) (string, bool) { return e.home, name == "TOOL_HOME" }
	return newHosted(t, args, []host.Option{host.WithLookupEnv(lookup), host.WithLogger(quiet)}, opts...)
}

func TestUseConfigurationLoadsOnce(t *testing.T) {
	overlay := filepath.Join(t.TempDir(), "overlay.yaml")
	if err := os.WriteFile(overlay, []byte("name: overlaid\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	resolved, hooks := 0, 0
	f := newConfigured(t, "name: filed\n", []string{"run"},
		cli.WithConfigOverlay(func(func(string) (string, bool)) (string, error) {
			resolved++
			return overlay, nil
		}, "name"),
		cli.WithPreRun(func(ctx context.Context, _ *spec.Invocation, _ spec.CommandInfo) (context.Context, error) {
			hooks++
			return ctx, nil
		}))
	f.app.Add(runCommand(func(ctx context.Context) error {
		got, ok := cli.ConfigFrom[hostSettings](ctx)
		loaded, _ := host.Config[hostSettings](f.host)
		if !ok || got.Value().Name != "overlaid" || loaded.Value() != got.Value() {
			t.Errorf("ConfigFrom = %+v, %t; host.Config = %+v", got.Value(), ok, loaded.Value())
		}
		return nil
	}))
	cli.UseConfiguration(f.host, f.app, hostSettings{Name: "default"})

	if got := f.run(); got.code != cli.ExitOK || resolved != 1 || hooks != 1 {
		t.Errorf("code %d, stderr %q, %d resolutions, %d hook runs", got.code, got.stderr, resolved, hooks)
	}
}

func TestUseConfigurationShow(t *testing.T) {
	f := newConfigured(t, "name: filed\n", []string{"config", "show"})
	cli.UseConfiguration(f.host, f.app, hostSettings{})

	got := f.run()
	if _, ok := host.Config[hostSettings](f.host); !ok || got.code != cli.ExitOK || !strings.Contains(got.stdout, "filed") {
		t.Errorf("loaded by the Host %t, %+v", ok, got)
	}
}

func TestUseConfigurationRunsWithoutAConfiguration(t *testing.T) {
	const broken = "name: [\n"
	tests := []struct {
		args   []string
		file   string
		code   int
		stderr string
	}{
		{args: []string{"version"}, file: broken},
		{args: []string{"--help"}, file: broken},
		{args: []string{"run", "--help"}, file: broken},
		{args: []string{"config", "path"}, file: broken},
		{args: []string{"config", "validate"}},
		{args: []string{"version"}},
		{args: []string{"__complete", "run", ""}, file: broken},
		{args: []string{"completion", "bash"}, file: broken},
		{args: []string{"run", "--bogus"}, file: broken, code: cli.ExitUsage},
		{args: []string{"run", "-v", "-q"}, file: broken, code: cli.ExitUsage},
		{
			args: []string{"run", "--log-level", "loud"}, file: broken, code: cli.ExitUsage,
			stderr: "tool: run: --log-level must be debug, info, warn or error",
		},
		{args: []string{"config", "validate"}, file: broken, code: cli.ExitError},
	}
	for _, tt := range tests {
		t.Run(strings.Join(tt.args, " "), func(t *testing.T) {
			f := newConfigured(t, tt.file, tt.args, logged(cli.WithCompletion())...)
			f.app.Add(runCommand(func(context.Context) error { return nil }))
			cli.UseConfiguration(f.host, f.app, requiredSettings{})
			cli.UseLogging(f.host, f.app)

			got := f.run()
			// "config validate" judges the defaults by the Validator of the type.
			want := tt.code
			if tt.file == "" && tt.args[len(tt.args)-1] == "validate" {
				want = cli.ExitError
			}
			if got.code != want || strings.Contains(got.stderr, "host: configuration") || !strings.Contains(got.stderr, tt.stderr) {
				t.Errorf("code %d, stderr %q; want code %d, %q and no configuration step",
					got.code, got.stderr, want, tt.stderr)
			}
		})
	}
}

func TestUseConfigurationReportsAnInvalidTreeOverABrokenFile(t *testing.T) {
	run := runCommand(func(context.Context) error { return nil })
	aliased := *run
	aliased.Aliases = []string{"completion"}
	tests := []struct {
		name     string
		opts     []cli.Option
		commands []*spec.Command
	}{
		{name: "WithLogging without its companions", opts: []cli.Option{cli.WithLogging()}, commands: []*spec.Command{run}},
		{name: "duplicate command", commands: []*spec.Command{run, run}},
		{name: "alias of the completion command", opts: []cli.Option{cli.WithCompletion()}, commands: []*spec.Command{&aliased}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newConfigured(t, "name: [\n", []string{"run"}, tt.opts...)
			for _, c := range tt.commands {
				f.app.Add(c)
			}
			cli.UseConfiguration(f.host, f.app, hostSettings{})

			got := f.run()
			if got.code != cli.ExitError || !strings.HasPrefix(got.stderr, "tool: invalid command tree\n") {
				t.Errorf("code %d, stderr %q; want code 1 and the invalid tree", got.code, got.stderr)
			}
		})
	}
}

func TestUseConfigurationWithoutArguments(t *testing.T) {
	// WithConfig gives an App the "config" group that UseConfiguration does, so both write one help.
	plain := newConfigured(t, "", nil, cli.WithConfig(hostSettings{}))
	configured := newConfigured(t, "", nil)
	for _, f := range []*hosted{plain, configured} {
		f.app.Add(runCommand(func(context.Context) error { return nil }))
	}
	cli.UseConfiguration(configured.host, configured.app, hostSettings{})

	if got, want := configured.run(), plain.run(); got != want || got.code != cli.ExitOK {
		t.Errorf("with UseConfiguration %+v, with WithConfig %+v", got, want)
	}
}

func TestUseConfigurationWithoutAConfigurationDirectory(t *testing.T) {
	tests := []struct {
		command string
		code    int
	}{
		{command: "version"},
		{command: "run", code: cli.ExitError},
	}
	for _, tt := range tests {
		t.Run(tt.command, func(t *testing.T) {
			f := newHosted(t, []string{tt.command}, nil,
				cli.WithPathsPlatform("linux", func() (string, error) { return "", errors.New("no home") }))
			f.app.Add(runCommand(func(context.Context) error { return nil }))
			cli.UseConfiguration(f.host, f.app, hostSettings{})

			got := f.run()
			if got.code != tt.code || (tt.code != cli.ExitOK && strings.Count(got.stderr, "no home directory") != 1) {
				t.Errorf("code %d, stderr %q", got.code, got.stderr)
			}
		})
	}
}

func TestUseConfigurationFailures(t *testing.T) {
	overlayErr := func(func(string) (string, bool)) (string, error) { return "", errors.New("no overlay") }
	tests := []struct {
		name string
		file string
		opts []cli.Option
		want string
	}{
		{name: "broken file", file: "name: [\n", want: "config.yaml"},
		{name: "invalid defaults", want: "name is required"},
		{name: "overlay", opts: []cli.Option{cli.WithConfigOverlay(overlayErr)}, want: "no overlay"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ran := false
			f := newConfigured(t, tt.file, []string{"run"}, tt.opts...)
			f.app.Add(runCommand(func(context.Context) error { ran = true; return nil }))
			cli.UseConfiguration(f.host, f.app, requiredSettings{})

			got := f.run()
			if got.code != cli.ExitError || ran || strings.Count(got.stderr, tt.want) != 1 {
				t.Errorf("code %d, ran %t, stderr %q; want code 1 and %q once", got.code, ran, got.stderr, tt.want)
			}
		})
	}
}

func TestUseConfigurationBeforeTheCommands(t *testing.T) {
	ran := false
	f := newConfigured(t, "", []string{"run"})
	cli.UseConfiguration(f.host, f.app, hostSettings{})
	f.app.Add(runCommand(func(context.Context) error { ran = true; return nil }))

	got := f.run()
	if got.code != cli.ExitError || ran || !strings.Contains(got.stderr, "add every command to the App before UseConfiguration") {
		t.Errorf("code %d, ran %t, stderr %q", got.code, ran, got.stderr)
	}
}
