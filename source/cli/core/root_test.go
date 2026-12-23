package cli_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"testing"

	cli "go.vipengele.org/cli/core"
	"go.vipengele.org/cli/spec"
	"go.vipengele.org/commons/execctx"
)

// rootChild is the main of the process runRootChild starts: it runs scenario and returns the exit
// code.
func rootChild(scenario string) int {
	os.Args = []string{os.Args[0], "do"}
	rootKey := execctx.NewKey[string]("root_property")
	report := &spec.Command{Name: "do", Run: func(ctx context.Context, _ *spec.Invocation) error {
		property, _ := rootKey.Get(ctx)
		return execctx.ExecuteRoot(ctx, func(root context.Context) error {
			fmt.Printf("command %s %t %q; root %s %t\n",
				execctx.ServiceName(ctx), execctx.CorrelationID(ctx) != "", property,
				execctx.ServiceName(root), execctx.CorrelationID(root) != "")
			return nil
		})
	}}
	set := func(ctx context.Context) error {
		v, _ := rootKey.Get(ctx)
		rootKey.Set(ctx, v+"x")
		return nil
	}
	app := func(opts ...cli.Option) *cli.App {
		a := cli.New(spec.Identity{Name: "tool"}, opts...)
		a.Add(report)
		return a
	}
	switch scenario {
	case "process":
		os.Args = []string{"tool", "greet", "ada"}
		return newApp().Execute()
	case "execute":
		return cli.Execute(&spec.Command{Name: "tool", Commands: []*spec.Command{report}})
	case "app":
		return app(cli.WithInitialiser(set), cli.WithInitialiser(nil), cli.WithInitialiser(set)).Execute()
	case "initialiser fails":
		fail := func(context.Context) error { return spec.Coded(7, errors.New("no settings")) }
		return app(cli.WithInitialiser(fail), cli.WithInitialiser(func(context.Context) error {
			fmt.Println("second initialiser ran")
			return nil
		})).Execute()
	case "started":
		if err := execctx.Start(nil); err != nil {
			fmt.Println(err)
		}
		return app().Execute()
	case "args":
		ran := func(context.Context) error {
			fmt.Println("initialiser ran")
			return nil
		}
		return app(cli.WithInitialiser(ran)).ExecuteArgs(&spec.Env{Stderr: os.Stderr}, os.Args[1:])
	}
	return 99
}

// rootChildResult is what a process runRootChild starts did.
type rootChildResult struct {
	code           int
	stdout, stderr string
}

// runRootChild runs scenario of rootChild in a process of its own, since a started root lasts as
// long as its process.
func runRootChild(t *testing.T, scenario string) rootChildResult {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), os.Args[0])
	cmd.Env = append(os.Environ(), executeChild+"=root", "CLI_CORE_EXECUTE_ARGS="+scenario)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	var exit *exec.ExitError
	if err := cmd.Run(); err != nil && !errors.As(err, &exit) {
		t.Fatal(err)
	}
	return rootChildResult{code: cmd.ProcessState.ExitCode(), stdout: stdout.String(), stderr: stderr.String()}
}

func TestExecuteStartsTheRoot(t *testing.T) {
	for scenario, want := range map[string]rootChildResult{
		"execute":           {stdout: "command tool true \"\"; root tool false\n"},
		"app":               {stdout: "command tool true \"xx\"; root tool false\n"},
		"initialiser fails": {code: cli.ExitError, stderr: "tool: no settings\n"},
		"started":           {code: cli.ExitError, stderr: "tool: execctx: the root is already started\n"},
		"args":              {code: cli.ExitError, stderr: "tool: execctx: the root is not started\n"},
	} {
		t.Run(scenario, func(t *testing.T) {
			if got := runRootChild(t, scenario); got != want {
				t.Errorf("\n got: %+v\nwant: %+v", got, want)
			}
		})
	}
}
