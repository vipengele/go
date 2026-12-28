package cli_test

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	cli "go.vipengele.org/cli/core"
	"go.vipengele.org/cli/spec"
	"go.vipengele.org/commons/execctx"
)

// newRoot builds the command tree of a tool named "tool", as its main package would.
func newRoot() *spec.Command {
	verbose := spec.BoolFlag("verbose", "print more", spec.Shorthand("v"), spec.Inherited())
	greeting := spec.StringFlag("greeting", "the word to greet with",
		spec.Shorthand("g"), spec.Default("hello"))
	times := spec.IntFlag("times", "how many times to greet", spec.Default(1))

	return &spec.Command{
		Name:    "tool",
		Summary: "A tool to test the executor",
		Flags:   []spec.Flag{verbose},
		Commands: []*spec.Command{
			{
				Name:    "greet",
				Summary: "Greet someone",
				Args:    spec.RangeArgs(0, 1),
				Flags:   []spec.Flag{greeting, times},
				Run: func(_ context.Context, inv *spec.Invocation) error {
					name := "world"
					if len(inv.Args) == 1 {
						name = inv.Args[0]
					}
					if verbose.Get(inv) {
						_, _ = fmt.Fprintln(inv.Env.Stdout, "verbose")
					}
					for range times.Get(inv) {
						_, _ = fmt.Fprintf(inv.Env.Stdout, "%s %s\n", greeting.Get(inv), name)
					}
					return nil
				},
			},
			{
				Name:    "fail",
				Summary: "Fail at runtime",
				Run: func(context.Context, *spec.Invocation) error {
					return errors.New("boom")
				},
			},
			{
				Name:    "env",
				Summary: "Print the environment",
				Run: func(_ context.Context, inv *spec.Invocation) error {
					in, err := io.ReadAll(inv.Env.Stdin)
					if err != nil {
						return err
					}
					token, ok := inv.Env.LookupEnv("TOOL_TOKEN")
					_, _ = fmt.Fprintf(inv.Env.Stdout, "workdir=%s token=%q set=%t stdin=%q\n",
						inv.Env.WorkDir, token, ok, in)
					_, _ = fmt.Fprintln(inv.Env.Stderr, "to stderr")
					return nil
				},
			},
			{
				Name:    "secret",
				Summary: "A hidden command",
				Hidden:  true,
				Run: func(_ context.Context, inv *spec.Invocation) error {
					_, _ = fmt.Fprintln(inv.Env.Stdout, "secret ran")
					return nil
				},
			},
			{
				Name:    "remote",
				Summary: "Manage remotes",
				Commands: []*spec.Command{
					{
						Name:    "add",
						Summary: "Add a remote",
						Args:    spec.ExactArgs(2),
						Run: func(_ context.Context, inv *spec.Invocation) error {
							_, _ = fmt.Fprintf(inv.Env.Stdout, "added %s %s verbose=%t\n",
								inv.Args[0], inv.Args[1], verbose.Get(inv))
							return nil
						},
					},
				},
			},
		},
	}
}

type result struct {
	code   int
	stdout string
	stderr string
}

// run executes newRoot with args against buffers, a fixed environment and a temporary working
// directory.
func run(t *testing.T, args ...string) result {
	t.Helper()
	return runTree(t, newRoot(), args...)
}

func runTree(t *testing.T, root *spec.Command, args ...string) result {
	t.Helper()
	var stdout, stderr bytes.Buffer
	vars := map[string]string{"TOOL_TOKEN": "s3cret"}
	env := &spec.Env{
		Stdin:   strings.NewReader("input"),
		Stdout:  &stdout,
		Stderr:  &stderr,
		WorkDir: t.TempDir(),
		LookupEnv: func(key string) (string, bool) {
			v, ok := vars[key]
			return v, ok
		},
	}
	code := cli.ExecuteArgs(env, root, args)
	return result{code: code, stdout: stdout.String(), stderr: stderr.String()}
}

// newKindsRoot builds a tool whose command reads a duration, a string slice and an int64 flag.
func newKindsRoot() *spec.Command {
	poll := spec.DurationFlag("poll", "how often to poll")
	files := spec.StringSliceFlag("files", "files to read")
	appID := spec.Int64Flag("app-id", "the application id")
	return &spec.Command{
		Name: "tool",
		Commands: []*spec.Command{{
			Name:  "watch",
			Flags: []spec.Flag{poll, files, appID},
			Run: func(_ context.Context, inv *spec.Invocation) error {
				_, _ = fmt.Fprintf(inv.Env.Stdout, "%v %q %d\n", poll.Get(inv), files.Get(inv), appID.Get(inv))
				return nil
			},
		}},
	}
}

func TestExecuteArgsDurationStringSliceAndInt64Flags(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want result
	}{
		{
			name: "values reach the run function",
			args: []string{"watch", "--poll", "30s", "--files", "a,b", "--files", "c", "--app-id", "9007199254740993"},
			want: result{code: cli.ExitOK, stdout: "30s [\"a\" \"b\" \"c\"] 9007199254740993\n"},
		},
		{
			name: "unset flags are zero",
			args: []string{"watch"},
			want: result{code: cli.ExitOK, stdout: "0s [] 0\n"},
		},
		{
			name: "duration that does not parse",
			args: []string{"watch", "--poll=soon"},
			want: result{code: cli.ExitUsage,
				stderr: "tool: watch: invalid argument \"soon\" for \"--poll\" flag: " +
					"must be a duration like \"30s\" or \"5m\"\n"},
		},
		{
			name: "int64 that does not parse",
			args: []string{"watch", "--app-id=x"},
			want: result{code: cli.ExitUsage,
				stderr: "tool: watch: invalid argument \"x\" for \"--app-id\" flag: " +
					"must be an integer\n"},
		},
		{
			name: "string slice with an unbalanced quote",
			args: []string{"watch", "--files", `a"b`},
			want: result{code: cli.ExitUsage,
				stderr: "tool: watch: invalid argument \"a\\\"b\" for \"--files\" flag: " +
					"parse error on line 1, column 2: bare \" in non-quoted-field\n"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := runTree(t, newKindsRoot(), tt.args...); got != tt.want {
				t.Errorf("ExecuteArgs(%q) = %+v, want %+v", tt.args, got, tt.want)
			}
		})
	}
}

func TestExecuteArgsExitCodes(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want result
	}{
		{
			name: "success",
			args: []string{"greet", "ada"},
			want: result{code: cli.ExitOK, stdout: "hello ada\n"},
		},
		{
			name: "flags by name, shorthand and inherited",
			args: []string{"greet", "-v", "--times", "2", "-g", "hi", "ada"},
			want: result{code: cli.ExitOK, stdout: "verbose\nhi ada\nhi ada\n"},
		},
		{
			name: "inherited flag before the subcommand",
			args: []string{"--verbose", "greet"},
			want: result{code: cli.ExitOK, stdout: "verbose\nhello world\n"},
		},
		{
			name: "nested command",
			args: []string{"remote", "add", "-v", "origin", "https://example.com"},
			want: result{code: cli.ExitOK, stdout: "added origin https://example.com verbose=true\n"},
		},
		{
			name: "hidden command runs",
			args: []string{"secret"},
			want: result{code: cli.ExitOK, stdout: "secret ran\n"},
		},
		{
			name: "runtime error",
			args: []string{"fail"},
			want: result{code: cli.ExitError, stderr: "tool: boom\n"},
		},
		{
			name: "unknown flag",
			args: []string{"greet", "--bogus"},
			want: result{code: cli.ExitUsage, stderr: "tool: greet: unknown flag: --bogus\n"},
		},
		{
			name: "unknown shorthand flag",
			args: []string{"remote", "add", "-x", "a", "b"},
			want: result{code: cli.ExitUsage,
				stderr: "tool: remote add: unknown shorthand flag: 'x' in -x\n"},
		},
		{
			name: "flag value that does not parse",
			args: []string{"greet", "--times", "many"},
			want: result{code: cli.ExitUsage,
				stderr: "tool: greet: invalid argument \"many\" for \"--times\" flag: " +
					"must be an integer\n"},
		},
		{
			name: "flag of a sibling command",
			args: []string{"fail", "--times", "2"},
			want: result{code: cli.ExitUsage, stderr: "tool: fail: unknown flag: --times\n"},
		},
		{
			name: "unknown subcommand",
			args: []string{"bogus"},
			want: result{code: cli.ExitUsage, stderr: "tool: unknown command \"bogus\" for \"tool\"\n"},
		},
		{
			name: "unknown nested subcommand",
			args: []string{"remote", "bogus"},
			want: result{code: cli.ExitUsage,
				stderr: "tool: remote: unknown command \"bogus\" for \"tool remote\"\n"},
		},
		{
			name: "help is not a subcommand",
			args: []string{"help"},
			want: result{code: cli.ExitUsage, stderr: "tool: unknown command \"help\" for \"tool\"\n"},
		},
		{
			name: "completion is not a subcommand of a package-level root",
			args: []string{"completion"},
			want: result{code: cli.ExitUsage,
				stderr: "tool: unknown command \"completion\" for \"tool\"\n"},
		},
		{
			name: "too few arguments",
			args: []string{"remote", "add", "origin"},
			want: result{code: cli.ExitUsage,
				stderr: "tool: remote add: accepts exactly 2 arguments, received 1 argument\n"},
		},
		{
			name: "too many arguments",
			args: []string{"greet", "ada", "bob"},
			want: result{code: cli.ExitUsage,
				stderr: "tool: greet: accepts between 0 and 1 arguments, received 2 arguments\n"},
		},
		{
			name: "argument to a command that takes none",
			args: []string{"fail", "now"},
			want: result{code: cli.ExitUsage,
				stderr: "tool: fail: accepts no arguments, received 1 argument\n"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := run(t, tt.args...); got != tt.want {
				t.Errorf("ExecuteArgs(%q)\n got: %+v\nwant: %+v", tt.args, got, tt.want)
			}
		})
	}
}

func TestExecuteArgsHelp(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		want    []string
		notWant []string
	}{
		{
			name:    "root --help",
			args:    []string{"--help"},
			want:    []string{"A tool to test the executor", "greet", "Greet someone", "remote", "--verbose"},
			notWant: []string{"secret", "completion", "help [command]"},
		},
		{
			name: "root -h",
			args: []string{"-h"},
			want: []string{"greet", "remote"},
		},
		{
			name: "bare command with subcommands",
			args: nil,
			want: []string{"greet", "remote"},
		},
		{
			name: "subcommand --help",
			args: []string{"greet", "--help"},
			want: []string{"Greet someone", "--greeting", "-g", "--times", "--verbose"},
		},
		{
			name: "--help with a bad argument count",
			args: []string{"remote", "add", "--help"},
			want: []string{"Add a remote", "tool remote add"},
		},
		{
			name: "bare nested command with subcommands",
			args: []string{"remote"},
			want: []string{"Manage remotes", "add", "Add a remote"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := run(t, tt.args...)
			if got.code != cli.ExitOK || got.stderr != "" {
				t.Fatalf("ExecuteArgs(%q) = %d, stderr %q; want 0 and no stderr", tt.args, got.code, got.stderr)
			}
			for _, s := range tt.want {
				if !strings.Contains(got.stdout, s) {
					t.Errorf("help lacks %q:\n%s", s, got.stdout)
				}
			}
			for _, s := range tt.notWant {
				if strings.Contains(got.stdout, s) {
					t.Errorf("help contains %q:\n%s", s, got.stdout)
				}
			}
		})
	}
}

func TestExecuteArgsInvalidTree(t *testing.T) {
	t.Run("invalid command", func(t *testing.T) {
		root := newRoot()
		root.Commands = append(root.Commands, &spec.Command{Name: "empty"})
		got := runTree(t, root, "greet")
		if got.code != cli.ExitError || got.stdout != "" {
			t.Errorf("code %d, stdout %q; want 1 and no stdout", got.code, got.stdout)
		}
		want := "tool: invalid command tree\n" +
			"  → command \"tool empty\"\n" +
			"  → value is invalid: has neither Run nor Commands\n"
		if got.stderr != want {
			t.Errorf("stderr %q, want %q", got.stderr, want)
		}
	})
	t.Run("nil command", func(t *testing.T) {
		got := runTree(t, nil, "greet")
		if got.code != cli.ExitError || got.stdout != "" {
			t.Errorf("code %d, stdout %q; want 1 and no stdout", got.code, got.stdout)
		}
		if !strings.HasPrefix(got.stderr, "invalid command tree\n") {
			t.Errorf("stderr %q, want the prefix %q", got.stderr, "invalid command tree\n")
		}
	})
}

// probe returns a tree whose root reports what its Env gives it through the returned pointer.
func probe(seen *string) *spec.Command {
	return &spec.Command{
		Name: "probe",
		Args: spec.AnyArgs(),
		Run: func(_ context.Context, inv *spec.Invocation) error {
			in, err := io.ReadAll(inv.Env.Stdin)
			if err != nil {
				return err
			}
			token, ok := inv.Env.LookupEnv("TOOL_TOKEN")
			*seen = fmt.Sprintf("token=%q set=%t stdin=%q args=%q", token, ok, in, inv.Args)
			_, _ = fmt.Fprintln(inv.Env.Stdout, "to stdout")
			_, _ = fmt.Fprintln(inv.Env.Stderr, "to stderr")
			return nil
		},
	}
}

func TestExecuteArgsNilEnv(t *testing.T) {
	t.Setenv("TOOL_TOKEN", "from the process")
	var seen string
	if code := cli.ExecuteArgs(nil, probe(&seen), nil); code != cli.ExitOK {
		t.Fatalf("code %d, want 0", code)
	}
	if want := `token="" set=false stdin="" args=[]`; seen != want {
		t.Errorf("run saw %s, want %s", seen, want)
	}
}

func TestExecuteArgsNilFields(t *testing.T) {
	t.Setenv("TOOL_TOKEN", "from the process")
	var seen string
	var stdout bytes.Buffer
	env := &spec.Env{Stdout: &stdout}
	if code := cli.ExecuteArgs(env, probe(&seen), []string{"a"}); code != cli.ExitOK {
		t.Fatalf("code %d, want 0", code)
	}
	if want := `token="" set=false stdin="" args=["a"]`; seen != want {
		t.Errorf("run saw %s, want %s", seen, want)
	}
	if stdout.String() != "to stdout\n" {
		t.Errorf("stdout %q, want %q", stdout.String(), "to stdout\n")
	}
}

func TestExecuteArgsEnv(t *testing.T) {
	var stdout, stderr bytes.Buffer
	dir := t.TempDir()
	env := &spec.Env{
		Stdin:     strings.NewReader("input"),
		Stdout:    &stdout,
		Stderr:    &stderr,
		WorkDir:   dir,
		LookupEnv: func(key string) (string, bool) { return "v-" + key, true },
	}
	if code := cli.ExecuteArgs(env, newRoot(), []string{"env"}); code != cli.ExitOK {
		t.Fatalf("code %d, want 0; stderr %q", code, stderr.String())
	}
	want := fmt.Sprintf("workdir=%s token=%q set=true stdin=%q\n", dir, "v-TOOL_TOKEN", "input")
	if stdout.String() != want {
		t.Errorf("stdout %q, want %q", stdout.String(), want)
	}
	if stderr.String() != "to stderr\n" {
		t.Errorf("stderr %q, want %q", stderr.String(), "to stderr\n")
	}
}

func TestExecuteArgsTreeRunsTwice(t *testing.T) {
	root := newRoot()
	first := runTree(t, root, "greet", "-v", "-g", "hey", "--times", "2", "ada")
	if want := "verbose\nhey ada\nhey ada\n"; first.code != cli.ExitOK || first.stdout != want {
		t.Fatalf("first run: %+v, want stdout %q", first, want)
	}
	second := runTree(t, root, "greet", "bob")
	if want := "hello bob\n"; second.code != cli.ExitOK || second.stdout != want {
		t.Errorf("second run: %+v, want stdout %q", second, want)
	}
}

func TestExecuteArgsConcurrent(t *testing.T) {
	root := newRoot()
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			name := fmt.Sprintf("n%d", i)
			var stdout bytes.Buffer
			env := &spec.Env{Stdout: &stdout}
			code := cli.ExecuteArgs(env, root, []string{"greet", "--times", "1", "-g", name, name})
			if want := name + " " + name + "\n"; code != cli.ExitOK || stdout.String() != want {
				t.Errorf("run %d: code %d, stdout %q; want 0 and %q", i, code, stdout.String(), want)
			}
		})
	}
	wg.Wait()
}

// ctxRoot returns a tree whose root, named "tool", takes one argument selecting what its run
// function does with its context: "cancelled" waits for the context to be cancelled and returns
// its error, "ignore" waits for it and returns nil, "gated" waits for gate to close and returns
// the context's error, "boom" returns an error, and anything else returns the context's error at
// once. Every run sends its context to seen, when seen is not nil, before it waits.
func ctxRoot(gate <-chan struct{}, seen chan<- context.Context) *spec.Command {
	return &spec.Command{
		Name: "tool",
		Args: spec.ExactArgs(1),
		Run: func(ctx context.Context, inv *spec.Invocation) error {
			if seen != nil {
				seen <- ctx
			}
			switch inv.Args[0] {
			case "cancelled":
				<-ctx.Done()
			case "ignore":
				<-ctx.Done()
				return nil
			case "gated":
				<-gate
			case "boom":
				return errors.New("boom")
			}
			return ctx.Err()
		},
	}
}

// interrupts returns a channel already holding n interrupts.
func interrupts(n int) chan struct{} {
	ch := make(chan struct{}, n)
	for range n {
		ch <- struct{}{}
	}
	return ch
}

// waitGoroutines fails t unless the number of goroutines falls to baseline or below within a
// few seconds. A goroutine that has delivered its result may still be exiting, so the count is
// polled.
func waitGoroutines(t *testing.T, baseline int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for runtime.NumGoroutine() > baseline {
		if time.Now().After(deadline) {
			t.Errorf("%d goroutines remain, want at most %d", runtime.NumGoroutine(), baseline)
			return
		}
		time.Sleep(time.Millisecond)
	}
}

func TestExecuteArgsInterrupts(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		interrupts int
		want       result
	}{
		{
			name:       "context canceled after an interrupt",
			args:       []string{"cancelled"},
			interrupts: 1,
			want:       result{code: cli.ExitInterrupted},
		},
		{
			name:       "nil after an interrupt",
			args:       []string{"ignore"},
			interrupts: 1,
			want:       result{code: cli.ExitOK},
		},
		{
			name:       "usage error after an interrupt",
			args:       []string{"now", "--bogus"},
			interrupts: 1,
			want:       result{code: cli.ExitUsage, stderr: "tool: unknown flag: --bogus\n"},
		},
		{
			name: "error without an interrupt",
			args: []string{"boom"},
			want: result{code: cli.ExitError, stderr: "tool: boom\n"},
		},
		{
			name: "nil without an interrupt",
			args: []string{"now"},
			want: result{code: cli.ExitOK},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			baseline := runtime.NumGoroutine()
			var stdout, stderr bytes.Buffer
			env := &spec.Env{Stdout: &stdout, Stderr: &stderr, Interrupts: interrupts(tt.interrupts)}
			code := cli.ExecuteArgs(env, ctxRoot(nil, nil), tt.args)
			got := result{code: code, stdout: stdout.String(), stderr: stderr.String()}
			if got != tt.want {
				t.Errorf("ExecuteArgs(%q)\n got: %+v\nwant: %+v", tt.args, got, tt.want)
			}
			waitGoroutines(t, baseline)
		})
	}
}

// netCancelled is an error that says it is a cancellation through its Is method, as those of the net
// package do.
type netCancelled struct{}

func (netCancelled) Error() string        { return "operation was canceled" }
func (netCancelled) Is(target error) bool { return target == context.Canceled }

// emptyJoin is a joined error that holds none.
type emptyJoin struct{}

func (emptyJoin) Error() string   { return "empty" }
func (emptyJoin) Unwrap() []error { return nil }

// TestExecuteArgsErrorAfterAnInterruptKeepsItsCode pins that an interrupt changes the code of
// context.Canceled alone: every other error the run returns once its context is cancelled, one
// joined to a cancellation included, is written and keeps the code it has without an interrupt.
func TestExecuteArgsErrorAfterAnInterruptKeepsItsCode(t *testing.T) {
	boom := errors.New("boom")
	tests := []struct {
		name string
		err  error
		want result
	}{
		{name: "plain error", err: boom, want: result{code: cli.ExitError, stderr: "tool: boom\n"}},
		{name: "coded error", err: spec.Coded(7, boom), want: result{code: 7, stderr: "tool: boom\n"}},
		{name: "usage error", err: cli.NewUsageError(boom), want: result{code: cli.ExitUsage, stderr: "tool: boom\n"}},
		{name: "reported error", err: spec.Reported(boom), want: result{code: cli.ExitError}},
		{name: "deadline exceeded", err: context.DeadlineExceeded,
			want: result{code: cli.ExitError, stderr: "tool: context deadline exceeded\n"}},
		{name: "wrapped context canceled", err: fmt.Errorf("fetch: %w", context.Canceled),
			want: result{code: cli.ExitInterrupted}},
		{name: "cancellations joined", err: errors.Join(context.Canceled, fmt.Errorf("fetch: %w", context.Canceled)),
			want: result{code: cli.ExitInterrupted}},
		{name: "cancellation of an Is method", err: fmt.Errorf("dial: %w", errors.Join(netCancelled{})),
			want: result{code: cli.ExitInterrupted}},
		{name: "plain error joined", err: errors.Join(context.Canceled, boom),
			want: result{code: cli.ExitError, stderr: "tool: 2 errors\n  • context canceled\n  • boom\n"}},
		{name: "coded error joined", err: errors.Join(context.Canceled, spec.Coded(7, boom)),
			want: result{code: 7, stderr: "tool: 2 errors\n  • context canceled\n  • boom\n"}},
		{name: "reported error joined", err: errors.Join(context.Canceled, spec.Reported(boom)),
			want: result{code: cli.ExitError}},
		{name: "error joined below a wrap", err: fmt.Errorf("fetch: %w", errors.Join(context.Canceled, boom)),
			want: result{code: cli.ExitError, stderr: "tool: fetch\n  • context canceled\n  • boom\n"}},
		{name: "error in one wrap", err: fmt.Errorf("%w: %w", boom, context.Canceled),
			want: result{code: cli.ExitError, stderr: "tool: boom: context canceled\n"}},
		{name: "nothing joined", err: emptyJoin{},
			want: result{code: cli.ExitError, stderr: "tool: empty\n"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := &spec.Command{
				Name: "tool",
				Run: func(ctx context.Context, _ *spec.Invocation) error {
					<-ctx.Done()
					return tt.err
				},
			}
			var stderr bytes.Buffer
			code := cli.ExecuteArgs(&spec.Env{Stderr: &stderr, Interrupts: interrupts(1)}, root, nil)
			if got := (result{code: code, stderr: stderr.String()}); got != tt.want {
				t.Errorf("ExecuteArgs\n got: %+v\nwant: %+v", got, tt.want)
			}
		})
	}
}

func TestExecuteArgsInterruptCancelsTheContext(t *testing.T) {
	ch := make(chan struct{})
	seen := make(chan context.Context, 1)
	codes := make(chan int, 1)
	go func() {
		codes <- cli.ExecuteArgs(&spec.Env{Interrupts: ch}, ctxRoot(nil, seen), []string{"cancelled"})
	}()
	ctx := <-seen
	if err := ctx.Err(); err != nil {
		t.Fatalf("context before an interrupt: %v, want nil", err)
	}
	if execctx.ID(ctx) == "" {
		t.Error("run context holds no execution context node")
	}
	ch <- struct{}{}
	select {
	case code := <-codes:
		if code != cli.ExitInterrupted {
			t.Errorf("code %d, want %d", code, cli.ExitInterrupted)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("ExecuteArgs did not return after the interrupt cancelled its context")
	}
	if !errors.Is(ctx.Err(), context.Canceled) {
		t.Errorf("context after an interrupt: %v, want %v", ctx.Err(), context.Canceled)
	}
}

func TestExecuteArgsSecondInterruptAbandonsTheRun(t *testing.T) {
	gate := make(chan struct{})
	t.Cleanup(func() { close(gate) })
	codes := make(chan int, 1)
	go func() {
		// Stderr is never read: the abandoned run may still be running when the test ends.
		env := &spec.Env{Interrupts: interrupts(2)}
		codes <- cli.ExecuteArgs(env, ctxRoot(gate, nil), []string{"gated"})
	}()
	select {
	case code := <-codes:
		if code != cli.ExitInterrupted {
			t.Errorf("code %d, want %d", code, cli.ExitInterrupted)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("ExecuteArgs waited for a run that ignores its context after a second interrupt")
	}
}

// TestExecuteArgsClosedInterruptsDeliverNoInterrupt pins that closing Interrupts is not an
// interrupt: the run's context stays live and the run's own result is the exit code. A closed
// channel read as values would cancel the run and then abandon it with 130.
func TestExecuteArgsClosedInterruptsDeliverNoInterrupt(t *testing.T) {
	ch := make(chan struct{})
	gate := make(chan struct{})
	seen := make(chan context.Context, 1)
	codes := make(chan int, 1)
	go func() {
		codes <- cli.ExecuteArgs(&spec.Env{Interrupts: ch}, ctxRoot(gate, seen), []string{"gated"})
	}()
	ctx := <-seen
	close(ch)
	select {
	case code := <-codes:
		t.Fatalf("ExecuteArgs returned %d after Interrupts closed, want it to wait for the run", code)
	case <-time.After(100 * time.Millisecond):
	}
	if err := ctx.Err(); err != nil {
		t.Errorf("context after Interrupts closed: %v, want nil", err)
	}
	close(gate)
	select {
	case code := <-codes:
		if code != cli.ExitOK {
			t.Errorf("code %d, want %d", code, cli.ExitOK)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("ExecuteArgs did not return after the run finished")
	}
}

func TestExecuteArgsWithoutInterrupts(t *testing.T) {
	baseline := runtime.NumGoroutine()
	var during int
	var runCtx context.Context
	root := &spec.Command{
		Name: "tool",
		Run: func(ctx context.Context, _ *spec.Invocation) error {
			during = runtime.NumGoroutine()
			runCtx = ctx
			return ctx.Err()
		},
	}
	if code := cli.ExecuteArgs(&spec.Env{}, root, nil); code != cli.ExitOK {
		t.Fatalf("code %d, want 0", code)
	}
	if during > baseline {
		t.Errorf("%d goroutines while the run function ran, want at most %d", during, baseline)
	}
	if !errors.Is(runCtx.Err(), context.Canceled) {
		t.Errorf("context after ExecuteArgs returned: %v, want %v", runCtx.Err(), context.Canceled)
	}
	if got := run(t, "fail"); got != (result{code: cli.ExitError, stderr: "tool: boom\n"}) {
		t.Errorf("run error: %+v, want code 1 and stderr %q", got, "tool: boom\n")
	}
}

// panicStackLine is the line above the stack of a command that panicked on a goroutine of its own.
const panicStackLine = "cli: the command panicked with this stack:\n"

// panicSite is the function that fails in the tests of a panic, whose name its stack holds.
func panicSite(value any) error { panic(value) }

// TestExecuteArgsPanicReachesTheCaller pins that the caller receives the value a run panicked with,
// and that stderr names the function that panicked when the run has a goroutine of its own, whose
// stack the caller's trace lacks.
func TestExecuteArgsPanicReachesTheCaller(t *testing.T) {
	type panicValue struct{ msg string }
	want := &panicValue{msg: "run panicked"}
	root := &spec.Command{
		Name: "tool",
		Run: func(context.Context, *spec.Invocation) error {
			return panicSite(want)
		},
	}
	tests := []struct {
		name       string
		interrupts chan struct{}
		stack      bool
	}{
		{name: "without interrupts"},
		{name: "with interrupts", interrupts: make(chan struct{}), stack: true},
		{name: "after an interrupt", interrupts: interrupts(1), stack: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			baseline := runtime.NumGoroutine()
			var stderr bytes.Buffer
			env := &spec.Env{Stderr: &stderr, Interrupts: tt.interrupts}
			got := func() (v any) {
				defer func() { v = recover() }()
				cli.ExecuteArgs(env, root, nil)
				return nil
			}()
			if got != want {
				t.Errorf("recovered %v, want %v", got, want)
			}
			stack, labelled := strings.CutPrefix(stderr.String(), panicStackLine)
			if labelled != tt.stack || strings.Contains(stack, "core_test.panicSite(") != tt.stack {
				t.Errorf("stderr %q, want the stack of panicSite: %t", stderr.String(), tt.stack)
			}
			if !tt.stack && stderr.Len() != 0 {
				t.Errorf("stderr %q, want none", stderr.String())
			}
			waitGoroutines(t, baseline)
		})
	}
}

// TestExecuteArgsAbandonedPanicIsDropped pins that a run which panics after a second interrupt
// abandoned it neither panics in the caller nor writes its stack.
func TestExecuteArgsAbandonedPanicIsDropped(t *testing.T) {
	baseline := runtime.NumGoroutine()
	gate := make(chan struct{})
	root := &spec.Command{
		Name: "tool",
		Run: func(context.Context, *spec.Invocation) error {
			<-gate
			return panicSite("abandoned")
		},
	}
	var stderr lockedBuffer
	code := cli.ExecuteArgs(&spec.Env{Stderr: &stderr, Interrupts: interrupts(2)}, root, nil)
	close(gate)
	waitGoroutines(t, baseline)
	if code != cli.ExitInterrupted || stderr.String() != "" {
		t.Errorf("code %d, stderr %q; want code %d and no stderr", code, stderr.String(), cli.ExitInterrupted)
	}
}

// TestExecuteArgsRunsInAUnitOfWork pins that the pre-run hook, the run function and the post-run
// hook of one execution read the same non-empty execution context ID, that of a child of the given
// context's node with a Correlation ID of its own, and that two executions read different IDs.
func TestExecuteArgsRunsInAUnitOfWork(t *testing.T) {
	tests := []struct {
		name       string
		interrupts chan struct{}
	}{
		{name: "without interrupts"},
		{name: "with interrupts", interrupts: make(chan struct{})},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			key := execctx.NewKey[string]("sentinel")
			var property, correlation string
			execute := func(ctx context.Context) (pre, run, post string) {
				c := cli.ExecuteConfig{
					PreRun: []func(context.Context, *spec.Invocation, spec.CommandInfo) (context.Context, error){
						func(ctx context.Context, _ *spec.Invocation, _ spec.CommandInfo) (context.Context, error) {
							pre = execctx.ID(ctx)
							return ctx, nil
						},
					},
					PostRun: []func(context.Context, *spec.Invocation, spec.CommandInfo, error) error{
						func(ctx context.Context, _ *spec.Invocation, _ spec.CommandInfo, _ error) error {
							post = execctx.ID(ctx)
							return nil
						},
					},
				}
				root := returning(func(ctx context.Context) error {
					run = execctx.ID(ctx)
					property, _ = key.Get(ctx)
					correlation = execctx.CorrelationID(ctx)
					return nil
				})
				env := &spec.Env{Interrupts: tt.interrupts}
				if code := cli.ExecuteArgsContext(ctx, env, root, []string{"do"}, c); code != cli.ExitOK {
					t.Fatalf("code %d, want %d", code, cli.ExitOK)
				}
				return pre, run, post
			}

			outer, done := execctx.NewUnitOfWork(context.Background())
			defer done()
			key.Set(outer, "outer")
			pre, run, post := execute(outer)
			if run == "" || pre != run || post != run {
				t.Errorf("IDs pre %q, run %q, post %q, want one non-empty ID", pre, run, post)
			}
			if run == execctx.ID(outer) {
				t.Errorf("run ID %q is the given context's, want a new node", run)
			}
			if property != "outer" {
				t.Errorf("run context reads the given context's property as %q, want %q", property, "outer")
			}
			first := correlation
			if first == "" || first == execctx.CorrelationID(outer) {
				t.Errorf("Correlation ID %q, want a new one", first)
			}
			if _, again, _ := execute(context.Background()); again == "" || again == run {
				t.Errorf("second execution ID %q, want non-empty and not %q", again, run)
			}
			if correlation == "" || correlation == first {
				t.Errorf("second Correlation ID %q, want non-empty and not %q", correlation, first)
			}
		})
	}
}

func TestExecuteArgsConcurrentInterrupts(t *testing.T) {
	baseline := runtime.NumGoroutine()
	gate := make(chan struct{})
	root := ctxRoot(gate, nil)
	var interrupted, gated sync.WaitGroup
	for i := range 4 {
		gated.Go(func() {
			code := cli.ExecuteArgs(&spec.Env{Interrupts: make(chan struct{})}, root, []string{"gated"})
			if code != cli.ExitOK {
				t.Errorf("gated run %d: code %d, want 0", i, code)
			}
		})
		interrupted.Go(func() {
			code := cli.ExecuteArgs(&spec.Env{Interrupts: interrupts(1)}, root, []string{"cancelled"})
			if code != cli.ExitInterrupted {
				t.Errorf("interrupted run %d: code %d, want %d", i, code, cli.ExitInterrupted)
			}
		})
	}
	interrupted.Wait()
	close(gate)
	gated.Wait()
	waitGoroutines(t, baseline)
}

// The test binary runs itself as a tool whose main calls cli.Execute when this variable is
// set, so Execute reads a real process's arguments, streams, directory and environment.
const executeChild = "CLI_CORE_EXECUTE_CHILD"

func TestMain(m *testing.M) {
	switch os.Getenv(executeChild) {
	case "run":
		os.Args = append([]string{os.Args[0]}, strings.Fields(os.Getenv("CLI_CORE_EXECUTE_ARGS"))...)
		os.Exit(cli.Execute(newRoot()))
	case "nowd":
		dir := os.Getenv("CLI_CORE_EXECUTE_DIR")
		if err := os.Chdir(dir); err != nil {
			_, _ = fmt.Fprintln(os.Stderr, err)
			os.Exit(99)
		}
		if err := os.Remove(dir); err != nil {
			_, _ = fmt.Fprintln(os.Stderr, err)
			os.Exit(99)
		}
		os.Args = []string{os.Args[0], "greet"}
		os.Exit(cli.Execute(newRoot()))
	case "signal":
		os.Args = []string{os.Args[0], os.Getenv("CLI_CORE_EXECUTE_ARGS")}
		os.Exit(cli.Execute(signalRoot()))
	case "panic":
		os.Args = os.Args[:1]
		os.Exit(cli.Execute(&spec.Command{Name: "tool", Run: func(context.Context, *spec.Invocation) error {
			return panicSite("boom")
		}}))
	case "root":
		os.Exit(rootChild(os.Getenv("CLI_CORE_EXECUTE_ARGS")))
	case "raise":
		os.Exit(raiseAfterStop(os.Getenv("CLI_CORE_EXECUTE_ARGS")))
	}
	flag.Bool("update", false, "rewrite the golden files under testdata")
	os.Exit(m.Run())
}

// signalRoot returns a tree whose root, named "tool", prints "ready" and waits for its context
// to be cancelled. Given "cancelled", it then returns the context's error; given "ignore", it
// prints "cancelled" and waits for its standard input to close. Its run function prints "ready"
// only once Execute has registered for signals.
func signalRoot() *spec.Command {
	return &spec.Command{
		Name: "tool",
		Args: spec.ExactArgs(1),
		Run: func(ctx context.Context, inv *spec.Invocation) error {
			_, _ = fmt.Fprintln(inv.Env.Stdout, "ready")
			<-ctx.Done()
			if inv.Args[0] == "ignore" {
				_, _ = fmt.Fprintln(inv.Env.Stdout, "cancelled")
				_, err := io.ReadAll(inv.Env.Stdin)
				return err
			}
			return ctx.Err()
		},
	}
}

// signalChild is the test binary running as the tool signalRoot builds, whose standard input
// stays open until the child exits.
type signalChild struct {
	t      *testing.T
	cmd    *exec.Cmd
	stderr bytes.Buffer
	lines  chan string
	exited chan struct{}
	code   int
}

// childDeadline bounds every wait on a child, so a child that hangs fails its test.
const childDeadline = 10 * time.Second

// startSignalChild starts the test binary as the tool signalRoot builds, with arg as its
// argument, and kills it when the test ends.
func startSignalChild(t *testing.T, arg string) *signalChild {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("signals cannot be sent to a process on Windows")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	c := &signalChild{t: t, lines: make(chan string, 16), exited: make(chan struct{})}
	c.cmd = exec.Command(exe)
	c.cmd.Env = append(os.Environ(), executeChild+"=signal", "CLI_CORE_EXECUTE_ARGS="+arg)
	c.cmd.Stderr = &c.stderr
	// The write end of the pipe stays open until Wait closes it, after the child exits.
	if _, err := c.cmd.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	stdout, err := c.cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := c.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		defer close(c.exited)
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			c.lines <- scanner.Text()
		}
		close(c.lines)
		if err := c.cmd.Wait(); err != nil {
			var exit *exec.ExitError
			if !errors.As(err, &exit) {
				c.code = -1
				return
			}
			c.code = exit.ExitCode()
		}
	}()
	t.Cleanup(func() {
		_ = c.cmd.Process.Kill()
		<-c.exited
	})
	return c
}

// waitLine fails the test unless the next line the child prints is want.
func (c *signalChild) waitLine(want string) {
	c.t.Helper()
	select {
	case line, ok := <-c.lines:
		if !ok {
			// Wait has filled stderr only once exited is closed.
			select {
			case <-c.exited:
			case <-time.After(childDeadline):
				c.t.Fatalf("child closed its standard output before printing %q and did not exit", want)
			}
			c.t.Fatalf("child exited before printing %q; stderr %q", want, c.stderr.String())
		}
		if line != want {
			c.t.Fatalf("child printed %q, want %q", line, want)
		}
	case <-time.After(childDeadline):
		c.t.Fatalf("child did not print %q", want)
	}
}

// signal sends sig to the child.
func (c *signalChild) signal(sig os.Signal) {
	c.t.Helper()
	if err := c.cmd.Process.Signal(sig); err != nil {
		c.t.Fatalf("sending %v: %v", sig, err)
	}
}

// wait returns the child's exit code and standard error once it exits.
func (c *signalChild) wait() (code int, stderr string) {
	c.t.Helper()
	select {
	case <-c.exited:
		return c.code, c.stderr.String()
	case <-time.After(childDeadline):
		c.t.Fatal("child did not exit")
		return 0, ""
	}
}

func TestExecuteSignalCancelsTheRun(t *testing.T) {
	for _, sig := range []os.Signal{os.Interrupt, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) {
			c := startSignalChild(t, "cancelled")
			c.waitLine("ready")
			c.signal(sig)
			code, stderr := c.wait()
			if code != cli.ExitInterrupted || stderr != "" {
				t.Errorf("child: code %d, stderr %q; want %d and no stderr",
					code, stderr, cli.ExitInterrupted)
			}
		})
	}
}

func TestExecuteSecondSignalAbandonsTheRun(t *testing.T) {
	c := startSignalChild(t, "ignore")
	c.waitLine("ready")
	c.signal(os.Interrupt)
	c.waitLine("cancelled")
	c.signal(os.Interrupt)
	code, stderr := c.wait()
	if code != cli.ExitInterrupted || stderr != "" {
		t.Errorf("child: code %d, stderr %q; want %d and no stderr",
			code, stderr, cli.ExitInterrupted)
	}
}

// raiseAfterStop is the main of a child that registers for interrupts as Execute does, stops,
// and then sends itself the signal numbered by arg. Once stop has returned the signal has its
// default effect, so it ends the child before the child prints "survived". A signal ignored when
// the child starts stays ignored after stop, and the child prints "ignored" and exits instead.
func raiseAfterStop(arg string) int {
	n, err := strconv.Atoi(arg)
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		return 99
	}
	sig := syscall.Signal(n)
	if signal.Ignored(sig) {
		_, _ = fmt.Println("ignored")
		return 0
	}
	_, stop := cli.NotifyInterrupts()
	stop()
	self, err := os.FindProcess(os.Getpid())
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		return 99
	}
	if err := self.Signal(sig); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		return 99
	}
	time.Sleep(5 * time.Second)
	_, _ = fmt.Println("survived")
	return 0
}

func TestNotifyInterruptsStopRestoresTheDefaultEffect(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("signals cannot be sent to a process on Windows")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			cmd := exec.Command(exe)
			cmd.Env = append(os.Environ(), executeChild+"=raise",
				"CLI_CORE_EXECUTE_ARGS="+strconv.Itoa(int(sig)))
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr
			if err := cmd.Run(); err != nil {
				var exit *exec.ExitError
				if !errors.As(err, &exit) {
					t.Fatalf("running the child: %v", err)
				}
			}
			if stdout.String() == "ignored\n" {
				t.Skipf("%v is ignored by the test process, and stop keeps it ignored", sig)
			}
			status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus)
			if !ok || !status.Signaled() || status.Signal() != sig {
				t.Errorf("child: %v, stdout %q, stderr %q; want it ended by %v",
					cmd.ProcessState, stdout.String(), stderr.String(), sig)
			}
		})
	}
}

// stopCycles is how many times a test starts a goroutine and stops it, asserting each time that
// none outlives stop.
const stopCycles = 500

// oneProcessor runs goroutines on a single processor until t ends, which makes the number of
// goroutines exact the moment stop returns. A goroutine stop wakes but does not wait for is
// runnable, and counted, until the goroutine calling stop blocks. A goroutine stop waits for
// wakes stop as it exits and goes on running until it has exited; with a second processor,
// stop could resume on it while the goroutine is still counted.
func oneProcessor(t *testing.T) {
	t.Helper()
	prev := runtime.GOMAXPROCS(1)
	t.Cleanup(func() { runtime.GOMAXPROCS(prev) })
}

// goroutineBaseline returns the number of goroutines once every goroutine that is runnable has
// had the processor. A goroutine left runnable by an earlier cycle, or an earlier test, that is
// about to exit would otherwise be counted in the baseline and hide one that outlives stop.
func goroutineBaseline() int {
	runtime.Gosched()
	return runtime.NumGoroutine()
}

func TestNotifyInterruptsStopJoinsTheForwarder(t *testing.T) {
	oneProcessor(t)
	// os/signal starts a goroutine of its own on the first registration, and it never exits.
	_, stop := cli.NotifyInterrupts()
	stop()
	for i := range stopCycles {
		baseline := goroutineBaseline()
		_, stop := cli.NotifyInterrupts()
		stop()
		if got := runtime.NumGoroutine(); got > baseline {
			t.Fatalf("cycle %d: %d goroutines once stop returned, want at most %d", i, got, baseline)
		}
	}
}

func TestWatchInterruptsStopJoinsTheWatcher(t *testing.T) {
	tests := []struct {
		name string
		// feed acts on the interrupts the watcher reads before stop is called.
		feed func(interrupts chan struct{}, second <-chan struct{})
		// cancels is whether cancel has been called once stop returns.
		cancels bool
	}{
		{
			name: "no interrupt",
			feed: func(chan struct{}, <-chan struct{}) {},
		},
		{
			name:    "one interrupt",
			feed:    func(interrupts chan struct{}, _ <-chan struct{}) { interrupts <- struct{}{} },
			cancels: true,
		},
		{
			name: "two interrupts",
			feed: func(interrupts chan struct{}, second <-chan struct{}) {
				interrupts <- struct{}{}
				interrupts <- struct{}{}
				<-second
			},
			cancels: true,
		},
		{
			name: "closed interrupts",
			feed: func(interrupts chan struct{}, _ <-chan struct{}) { close(interrupts) },
		},
	}
	oneProcessor(t)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for i := range stopCycles {
				baseline := goroutineBaseline()
				interrupts := make(chan struct{})
				// A plain variable: only stop waiting for the watcher orders its write before
				// the read below.
				cancelled := false
				second, _, stop := cli.WatchInterrupts(interrupts, func() { cancelled = true })
				tt.feed(interrupts, second)
				stop()
				if got := runtime.NumGoroutine(); got > baseline {
					t.Fatalf("cycle %d: %d goroutines once stop returned, want at most %d", i, got, baseline)
				}
				if cancelled != tt.cancels {
					t.Fatalf("cycle %d: cancelled %t once stop returned, want %t", i, cancelled, tt.cancels)
				}
			}
		})
	}
}

func TestWatchInterruptsHoldAfterStopDoesNothing(t *testing.T) {
	_, hold, stop := cli.WatchInterrupts(make(chan struct{}), func() {})
	stop()
	done := make(chan struct{})
	go func() {
		defer close(done)
		hold()()
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("hold or its release waits for a watcher that has exited")
	}
}

// runChild runs the test binary as the tool in dir, with mode selecting the main TestMain runs
// and extra added to its environment.
func runChild(t *testing.T, mode, dir string, extra ...string) result {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	cmd := exec.Command(exe)
	cmd.Env = append(append(os.Environ(), executeChild+"="+mode), extra...)
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader("input")
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	code := 0
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			t.Fatalf("running the child: %v", err)
		}
		code = exit.ExitCode()
	}
	return result{code: code, stdout: stdout.String(), stderr: stderr.String()}
}

func TestExecuteUsesTheProcess(t *testing.T) {
	t.Setenv("TOOL_TOKEN", "from the process")
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	got := runChild(t, "run", dir, "CLI_CORE_EXECUTE_ARGS=env")
	want := result{
		code:   cli.ExitOK,
		stdout: fmt.Sprintf("workdir=%s token=%q set=true stdin=%q\n", dir, "from the process", "input"),
		stderr: "to stderr\n",
	}
	if got != want {
		t.Errorf("child\n got: %+v\nwant: %+v", got, want)
	}

	got = runChild(t, "run", dir, "CLI_CORE_EXECUTE_ARGS=greet --bogus")
	want = result{code: cli.ExitUsage, stderr: "tool: greet: unknown flag: --bogus\n"}
	if got != want {
		t.Errorf("child with a usage error\n got: %+v\nwant: %+v", got, want)
	}
}

// TestExecutePanicNamesTheFailingFunction pins that the output of a tool that crashes says where:
// the trace the runtime prints is that of the goroutine that called Execute.
func TestExecutePanicNamesTheFailingFunction(t *testing.T) {
	got := runChild(t, "panic", t.TempDir())
	stack, crash, crashed := strings.Cut(got.stderr, "panic: boom")
	if got.code != 2 || !crashed || !strings.HasPrefix(stack, panicStackLine) ||
		!strings.Contains(stack, "core_test.panicSite(") {
		t.Errorf("child: %+v; want code 2, the stack of panicSite and the panic", got)
	}
	if !strings.Contains(crash, "core.Execute(") {
		t.Errorf("trace of the crash %q, want the caller of Execute", crash)
	}
}

func TestExecuteWithoutWorkingDirectory(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("removing the working directory of a process is reported by os.Getwd on Linux")
	}
	parent := t.TempDir()
	dir := filepath.Join(parent, "gone")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	got := runChild(t, "nowd", parent, "CLI_CORE_EXECUTE_DIR="+dir)
	if got.code != cli.ExitError || got.stdout != "" || !strings.HasPrefix(got.stderr, "tool: ") {
		t.Errorf("child: %+v; want code 1, no stdout and a stderr starting %q", got, "tool: ")
	}
}

func TestExecuteArgsHelpFlagShorthand(t *testing.T) {
	t.Run("help takes -h by default", func(t *testing.T) {
		got := run(t, "greet", "--help")
		if got.code != 0 {
			t.Fatalf("exit code = %d, want 0 (stderr %q)", got.code, got.stderr)
		}
		if !strings.Contains(got.stdout, "-h, --help") {
			t.Errorf("help does not list -h, --help:\n%s", got.stdout)
		}
	})

	t.Run("a flag holding -h keeps it", func(t *testing.T) {
		host := spec.StringFlag("host", "the host to use", spec.Shorthand("h"))
		root := &spec.Command{
			Name:  "tool",
			Flags: []spec.Flag{host},
			Run: func(_ context.Context, inv *spec.Invocation) error {
				_, _ = fmt.Fprintf(inv.Env.Stdout, "host=%s\n", host.Get(inv))
				return nil
			},
		}

		got := runTree(t, root, "-h", "example.org")
		if got.code != 0 || got.stdout != "host=example.org\n" {
			t.Errorf("-h example.org: code %d, stdout %q, stderr %q; want the flag set", got.code, got.stdout, got.stderr)
		}

		got = runTree(t, root, "--help")
		if got.code != 0 {
			t.Fatalf("--help: exit code = %d, want 0 (stderr %q)", got.code, got.stderr)
		}
		if !strings.Contains(got.stdout, "--host string") || strings.Contains(got.stdout, "-h, --help") {
			t.Errorf("--help output lists the help flag with -h or omits --host:\n%s", got.stdout)
		}
	})
}

// sentinelError is the error the exit-code tests register a code for.
type sentinelError struct{}

func (sentinelError) Error() string { return "sentinel" }

// registerSentinel is a registry matcher giving code to every error that is a sentinelError.
func registerSentinel(code int) func(error) (int, bool) {
	return func(err error) (int, bool) {
		if errors.Is(err, sentinelError{}) {
			return code, true
		}
		return 0, false
	}
}

// returning returns a tree of a tool named "tool" whose command "do" returns what run returns
// given the context it receives.
func returning(run func(ctx context.Context) error) *spec.Command {
	return &spec.Command{
		Name: "tool",
		Commands: []*spec.Command{{
			Name: "do",
			Run: func(ctx context.Context, _ *spec.Invocation) error {
				return run(ctx)
			},
		}},
	}
}

// fails returns a tree whose command "do" returns err.
func fails(err error) *spec.Command {
	return returning(func(context.Context) error { return err })
}

// runCtx executes root with "do" against buffers, with ctx and c.
func runCtx(ctx context.Context, root *spec.Command, c cli.ExecuteConfig, args ...string) result {
	if args == nil {
		args = []string{"do"}
	}
	var stdout, stderr bytes.Buffer
	env := &spec.Env{Stdout: &stdout, Stderr: &stderr}
	code := cli.ExecuteArgsContext(ctx, env, root, args, c)
	return result{code: code, stdout: stdout.String(), stderr: stderr.String()}
}

// cancelled returns a context that is already cancelled.
func cancelled() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

func TestExecuteArgsContextExitCodePrecedence(t *testing.T) {
	boom := errors.New("boom")
	usage := cli.NewUsageError(errors.New("bad usage"))
	runUsage := &spec.UsageError{Question: "continue?", Flag: "--yes"}
	registry := cli.ExecuteConfig{Registry: []func(error) (int, bool){registerSentinel(9)}}
	tests := []struct {
		name string
		ctx  context.Context
		root *spec.Command
		args []string
		c    cli.ExecuteConfig
		want result
	}{
		{
			name: "cancelled context, run returns its error",
			ctx:  cancelled(),
			root: returning(func(ctx context.Context) error { return ctx.Err() }),
			want: result{code: cli.ExitInterrupted},
		},
		{
			name: "cancelled context, run wraps its error",
			ctx:  cancelled(),
			root: returning(func(ctx context.Context) error { return fmt.Errorf("waiting: %w", ctx.Err()) }),
			want: result{code: cli.ExitInterrupted},
		},
		{
			name: "cancelled context outranks a coded error",
			ctx:  cancelled(),
			root: returning(func(ctx context.Context) error { return spec.Coded(5, ctx.Err()) }),
			c:    registry,
			want: result{code: cli.ExitInterrupted},
		},
		{
			name: "cancelled context, run succeeds",
			ctx:  cancelled(),
			root: fails(nil),
			want: result{code: cli.ExitOK},
		},
		{
			name: "cancelled context, another error is printed and coded",
			ctx:  cancelled(),
			root: fails(spec.Coded(7, boom)),
			want: result{code: 7, stderr: "tool: boom\n"},
		},
		{
			name: "cancelled context, another error is printed and registered",
			ctx:  cancelled(),
			root: fails(sentinelError{}),
			c:    registry,
			want: result{code: 9, stderr: "tool: sentinel\n"},
		},
		{
			name: "cancelled context, another error is printed",
			ctx:  cancelled(),
			root: fails(boom),
			want: result{code: cli.ExitError, stderr: "tool: boom\n"},
		},
		{
			name: "run's own timeout is not an interrupt",
			ctx:  context.Background(),
			root: returning(func(ctx context.Context) error {
				ctx, cancel := context.WithTimeout(ctx, 0)
				defer cancel()
				<-ctx.Done()
				return ctx.Err()
			}),
			want: result{code: cli.ExitError, stderr: "tool: context deadline exceeded\n"},
		},
		{
			name: "run's own cancelled context is not an interrupt",
			ctx:  context.Background(),
			root: returning(func(ctx context.Context) error {
				ctx, cancel := context.WithCancel(ctx)
				cancel()
				return ctx.Err()
			}),
			want: result{code: cli.ExitError, stderr: "tool: context canceled\n"},
		},
		{
			name: "coded",
			ctx:  context.Background(),
			root: fails(fmt.Errorf("wrapped: %w", spec.Coded(7, boom))),
			want: result{code: 7, stderr: "tool: wrapped\n  → boom\n"},
		},
		{
			name: "coded outranks the registry",
			ctx:  context.Background(),
			root: fails(spec.Coded(7, sentinelError{})),
			c:    registry,
			want: result{code: 7, stderr: "tool: sentinel\n"},
		},
		{
			name: "coded outranks usage",
			ctx:  context.Background(),
			root: fails(spec.Coded(7, usage)),
			want: result{code: 7, stderr: "tool: bad usage\n"},
		},
		{
			name: "registry",
			ctx:  context.Background(),
			root: fails(fmt.Errorf("wrapped: %w", sentinelError{})),
			c:    registry,
			want: result{code: 9, stderr: "tool: wrapped\n  → sentinel\n"},
		},
		{
			name: "registry outranks usage",
			ctx:  context.Background(),
			root: fails(cli.NewUsageError(sentinelError{})),
			c:    registry,
			want: result{code: 9, stderr: "tool: sentinel\n"},
		},
		{
			name: "registry matches a command line the tree rejects",
			ctx:  context.Background(),
			root: fails(nil),
			args: []string{"do", "extra"},
			c: cli.ExecuteConfig{Registry: []func(error) (int, bool){func(err error) (int, bool) {
				var count *spec.ArgCountError
				return 11, errors.As(err, &count)
			}}},
			want: result{code: 11, stderr: "tool: do: accepts no arguments, received 1 argument\n"},
		},
		{
			name: "registry without a match",
			ctx:  context.Background(),
			root: fails(boom),
			c:    registry,
			want: result{code: cli.ExitError, stderr: "tool: boom\n"},
		},
		{
			name: "usage",
			ctx:  context.Background(),
			root: fails(usage),
			c:    registry,
			want: result{code: cli.ExitUsage, stderr: "tool: bad usage\n"},
		},
		{
			name: "run usage",
			ctx:  context.Background(),
			root: fails(runUsage),
			c:    registry,
			want: result{code: cli.ExitUsage, stderr: "tool: continue? requires interactive input; pass --yes\n"},
		},
		{
			name: "wrapped run usage",
			ctx:  context.Background(),
			root: fails(fmt.Errorf("deploy: %w", runUsage)),
			want: result{
				code:   cli.ExitUsage,
				stderr: "tool: deploy\n  → continue? requires interactive input; pass --yes\n",
			},
		},
		{
			name: "coded outranks run usage",
			ctx:  context.Background(),
			root: fails(spec.Coded(7, runUsage)),
			want: result{code: 7, stderr: "tool: continue? requires interactive input; pass --yes\n"},
		},
		{
			name: "registry outranks run usage",
			ctx:  context.Background(),
			root: fails(runUsage),
			c: cli.ExecuteConfig{Registry: []func(error) (int, bool){func(err error) (int, bool) {
				var u *spec.UsageError
				return 11, errors.As(err, &u)
			}}},
			want: result{code: 11, stderr: "tool: continue? requires interactive input; pass --yes\n"},
		},
		{
			name: "reported",
			ctx:  context.Background(),
			root: fails(spec.Reported(boom)),
			want: result{code: cli.ExitError},
		},
		{
			name: "reported keeps its run usage code",
			ctx:  context.Background(),
			root: fails(spec.Reported(runUsage)),
			want: result{code: cli.ExitUsage},
		},
		{
			name: "reported keeps its coded code",
			ctx:  context.Background(),
			root: fails(spec.Reported(spec.Coded(7, boom))),
			want: result{code: 7},
		},
		{
			name: "coded and reported in either order",
			ctx:  context.Background(),
			root: fails(spec.Coded(7, spec.Reported(boom))),
			want: result{code: 7},
		},
		{
			name: "reported keeps its registered code",
			ctx:  context.Background(),
			root: fails(spec.Reported(sentinelError{})),
			c:    registry,
			want: result{code: 9},
		},
		{
			name: "reported keeps its usage code",
			ctx:  context.Background(),
			root: fails(spec.Reported(usage)),
			want: result{code: cli.ExitUsage},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := runCtx(tt.ctx, tt.root, tt.c, tt.args...); got != tt.want {
				t.Errorf("got: %+v\nwant: %+v", got, tt.want)
			}
		})
	}
}

func TestExecuteArgsContextIgnoresUnregistrableCodes(t *testing.T) {
	for _, code := range []int{-1, 0, cli.ExitUsage, cli.ExitInterrupted, 126, 200} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			registry := cli.ExecuteConfig{Registry: []func(error) (int, bool){registerSentinel(9)}}
			tests := []struct {
				name string
				err  error
				c    cli.ExecuteConfig
				want int
			}{
				{name: "to the registry", err: spec.Coded(code, sentinelError{}), c: registry, want: 9},
				{name: "to usage", err: spec.Coded(code, cli.NewUsageError(errors.New("bad"))),
					want: cli.ExitUsage},
				{name: "to run usage", err: spec.Coded(code, &spec.UsageError{Question: "continue?"}),
					want: cli.ExitUsage},
				{name: "to error", err: spec.Coded(code, errors.New("bad")), want: cli.ExitError},
			}
			for _, tt := range tests {
				got := runCtx(context.Background(), fails(tt.err), tt.c)
				if got.code != tt.want || got.stderr == "" {
					t.Errorf("%s: got %+v, want code %d and a message", tt.name, got, tt.want)
				}
			}
		})
	}
}

func TestExecuteArgsContextReachesTheRun(t *testing.T) {
	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), sentinelError{}, "value"))
	cancel()
	var gotValue any
	var gotErr error
	root := returning(func(ctx context.Context) error {
		gotValue, gotErr = ctx.Value(sentinelError{}), ctx.Err()
		return nil
	})
	if got := runCtx(ctx, root, cli.ExecuteConfig{}); got.code != cli.ExitOK {
		t.Fatalf("got %+v", got)
	}
	if gotValue != "value" || !errors.Is(gotErr, context.Canceled) {
		t.Errorf("run received a context with value %v and error %v", gotValue, gotErr)
	}
}

func TestExecuteArgsContextHooks(t *testing.T) {
	registry := []func(error) (int, bool){registerSentinel(9)}
	pre := func(err error) []func(context.Context, *spec.Invocation, spec.CommandInfo) (context.Context, error) {
		return []func(context.Context, *spec.Invocation, spec.CommandInfo) (context.Context, error){
			func(ctx context.Context, _ *spec.Invocation, _ spec.CommandInfo) (context.Context, error) {
				return ctx, err
			},
		}
	}
	post := func(err error) []func(context.Context, *spec.Invocation, spec.CommandInfo, error) error {
		return []func(context.Context, *spec.Invocation, spec.CommandInfo, error) error{
			func(context.Context, *spec.Invocation, spec.CommandInfo, error) error { return err },
		}
	}
	tests := []struct {
		name string
		ctx  context.Context
		run  error
		c    cli.ExecuteConfig
		want result
	}{
		{
			name: "pre-run error is registered",
			ctx:  context.Background(),
			c:    cli.ExecuteConfig{Registry: registry, PreRun: pre(fmt.Errorf("pre: %w", sentinelError{}))},
			want: result{code: 9, stderr: "tool: pre\n  → sentinel\n"},
		},
		{
			name: "pre-run error is coded",
			ctx:  context.Background(),
			c:    cli.ExecuteConfig{PreRun: pre(spec.Coded(7, errors.New("pre")))},
			want: result{code: 7, stderr: "tool: pre\n"},
		},
		{
			name: "pre-run error is an interrupt",
			ctx:  cancelled(),
			c:    cli.ExecuteConfig{PreRun: pre(context.Canceled)},
			want: result{code: cli.ExitInterrupted},
		},
		{
			name: "run error outranks a post-run error",
			ctx:  context.Background(),
			run:  spec.Coded(7, errors.New("run")),
			c:    cli.ExecuteConfig{Registry: registry, PostRun: post(sentinelError{})},
			want: result{code: 7, stderr: "tool: run\n"},
		},
		{
			name: "plain run error outranks a registered post-run error",
			ctx:  context.Background(),
			run:  errors.New("run"),
			c:    cli.ExecuteConfig{Registry: registry, PostRun: post(sentinelError{})},
			want: result{code: cli.ExitError, stderr: "tool: run\n"},
		},
		{
			name: "post-run error alone is an error",
			ctx:  context.Background(),
			c: cli.ExecuteConfig{
				Registry: registry,
				PostRun:  post(spec.Coded(7, fmt.Errorf("post: %w", sentinelError{}))),
			},
			want: result{code: cli.ExitError, stderr: "tool: post: sentinel\n"},
		},
		{
			name: "post-run usage error alone is an error",
			ctx:  context.Background(),
			c:    cli.ExecuteConfig{PostRun: post(cli.NewUsageError(errors.New("post")))},
			want: result{code: cli.ExitError, stderr: "tool: post\n"},
		},
		{
			name: "post-run run usage error alone is an error",
			ctx:  context.Background(),
			c:    cli.ExecuteConfig{PostRun: post(&spec.UsageError{Question: "continue?"})},
			want: result{code: cli.ExitError, stderr: "tool: continue? requires interactive input\n"},
		},
		{
			name: "pre-run run usage error is usage",
			ctx:  context.Background(),
			c:    cli.ExecuteConfig{PreRun: pre(&spec.UsageError{Question: "continue?"})},
			want: result{code: cli.ExitUsage, stderr: "tool: continue? requires interactive input\n"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := runCtx(tt.ctx, fails(tt.run), tt.c); got != tt.want {
				t.Errorf("got: %+v\nwant: %+v", got, tt.want)
			}
		})
	}
}

func TestExecuteArgsContextInvalidTreeIsPrinted(t *testing.T) {
	root := &spec.Command{Name: "tool", Commands: []*spec.Command{{Name: "x"}, {Name: "x"}}}
	c := cli.ExecuteConfig{Registry: []func(error) (int, bool){func(error) (int, bool) { return 9, true }}}
	got := runCtx(cancelled(), root, c)
	if got.code != cli.ExitError || !strings.HasPrefix(got.stderr, "tool: invalid command tree\n") {
		t.Errorf("got %+v, want ExitError and the invalid tree written", got)
	}
}

func TestExecuteArgsCodedAndReported(t *testing.T) {
	boom := errors.New("boom")
	tests := []struct {
		name string
		err  error
		want result
	}{
		{name: "coded", err: spec.Coded(7, boom), want: result{code: 7, stderr: "tool: boom\n"}},
		{name: "unregistrable code", err: spec.Coded(cli.ExitInterrupted, boom),
			want: result{code: cli.ExitError, stderr: "tool: boom\n"}},
		{name: "reported", err: spec.Reported(boom), want: result{code: cli.ExitError}},
		{name: "reported and coded", err: spec.Reported(spec.Coded(7, boom)), want: result{code: 7}},
		{name: "context canceled is not an interrupt", err: context.Canceled,
			want: result{code: cli.ExitError, stderr: "tool: context canceled\n"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := runTree(t, fails(tt.err), "do"); got != tt.want {
				t.Errorf("got: %+v\nwant: %+v", got, tt.want)
			}
		})
	}
}

// The package-level entry points take no option, so no tree they run has a "completion" command,
// while an App holding the same commands has one under WithCompletion.
func TestExecuteArgsNeverHasCompletion(t *testing.T) {
	unknown := result{code: cli.ExitUsage, stderr: "tool: unknown command \"completion\" for \"tool\"\n"}
	for _, args := range [][]string{{"completion"}, {"completion", "bash"}} {
		if got := run(t, args...); got != unknown {
			t.Errorf("ExecuteArgs(%q)\n got: %+v\nwant: %+v", args, got, unknown)
		}
		if got := runApp(t, newApp(cli.WithCompletion()), args...); got.code != cli.ExitOK || got.stdout == "" {
			t.Errorf("App.ExecuteArgs(%q) with WithCompletion = %+v, want 0 and output", args, got)
		}
	}
	if got := run(t, "--help"); strings.Contains(got.stdout, "completion") {
		t.Errorf("ExecuteArgs(--help) lists completion:\n%s", got.stdout)
	}
	if got := runApp(t, newApp(cli.WithCompletion()), "--help"); !strings.Contains(got.stdout, "completion") {
		t.Errorf("App.ExecuteArgs(--help) with WithCompletion lacks completion:\n%s", got.stdout)
	}
}

func TestExecuteNeverHasCompletion(t *testing.T) {
	got := runChild(t, "run", t.TempDir(), "CLI_CORE_EXECUTE_ARGS=completion bash")
	want := result{code: cli.ExitUsage, stderr: "tool: unknown command \"completion\" for \"tool\"\n"}
	if got != want {
		t.Errorf("Execute(completion bash)\n got: %+v\nwant: %+v", got, want)
	}
}

// aliasedRoot is a tool whose commands carry aliases, one of them nested.
func aliasedRoot(rootAliases ...string) *spec.Command {
	say := func(word string) func(context.Context, *spec.Invocation) error {
		return func(_ context.Context, inv *spec.Invocation) error {
			_, _ = fmt.Fprintln(inv.Env.Stdout, word)
			return nil
		}
	}
	return &spec.Command{
		Name:    "tool",
		Summary: "A tool to test aliases",
		Commands: []*spec.Command{
			{Name: "deploy", Summary: "Deploy", Aliases: rootAliases, Run: say("deployed")},
			{
				Name:    "remote",
				Summary: "Manage remotes",
				Commands: []*spec.Command{
					{Name: "remove", Summary: "Remove a remote", Aliases: []string{"rm"}, Run: say("removed")},
				},
			},
		},
	}
}

func TestExecuteArgsRunsACommandByItsAlias(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
	}{
		{name: "top level", args: []string{"ship"}, want: "deployed\n"},
		{name: "nested", args: []string{"remote", "rm"}, want: "removed\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := runTree(t, aliasedRoot("ship"), tt.args...)
			if want := (result{code: cli.ExitOK, stdout: tt.want}); got != want {
				t.Errorf("ExecuteArgs(%v)\n got: %+v\nwant: %+v", tt.args, got, want)
			}
		})
	}
}

func TestExecuteArgsHelpListsTheAliases(t *testing.T) {
	got := runTree(t, aliasedRoot("ship", "push"), "deploy", "--help")
	if got.code != cli.ExitOK || !strings.Contains(got.stdout, "Aliases:\n  deploy, ship, push\n") {
		t.Errorf("deploy --help = %+v, want 0 and an Aliases line naming ship and push", got)
	}
}

func TestExecuteArgsRefusesTheCompletionAliasWithCompletion(t *testing.T) {
	var stdout, stderr bytes.Buffer
	env := &spec.Env{Stdout: &stdout, Stderr: &stderr, WorkDir: t.TempDir()}
	app := cli.New(identity(), cli.WithCompletion())
	for _, c := range aliasedRoot("completion").Commands {
		app.Add(c)
	}
	code := app.ExecuteArgs(env, []string{"completion"})
	if code != cli.ExitError || !strings.Contains(stderr.String(), "invalid command tree") || stdout.Len() != 0 {
		t.Errorf("code %d, stdout %q, stderr %q; want 1, no stdout and an invalid command tree",
			code, stdout.String(), stderr.String())
	}
}

func TestExecuteArgsReportsANilChildWithCompletion(t *testing.T) {
	var stdout, stderr bytes.Buffer
	env := &spec.Env{Stdout: &stdout, Stderr: &stderr, WorkDir: t.TempDir()}
	app := cli.New(identity(), cli.WithCompletion())
	app.Add(nil)
	code := app.ExecuteArgs(env, []string{"completion"})
	if code != cli.ExitError || !strings.Contains(stderr.String(), "invalid command tree") || stdout.Len() != 0 {
		t.Errorf("code %d, stdout %q, stderr %q; want 1, no stdout and an invalid command tree",
			code, stdout.String(), stderr.String())
	}
}

func TestExecuteArgsAllowsTheCompletionAliasWithoutCompletion(t *testing.T) {
	got := runTree(t, aliasedRoot("completion"), "completion")
	if want := (result{code: cli.ExitOK, stdout: "deployed\n"}); got != want {
		t.Errorf("completion alias\n got: %+v\nwant: %+v", got, want)
	}
}

// Cobra's command-name completion lists names only, so a prefix only an alias matches offers
// nothing, while the arguments of a command typed by its alias complete as the command's do.
func TestCompleteResolvesAnAliasButDoesNotOfferIt(t *testing.T) {
	root := aliasedRoot("ship")
	root.Commands[0].Args = spec.ExactArgs(1)
	root.Commands[0].ArgCompletion = spec.CompleteChoices("red", "green")

	got := runTree(t, root, "__complete", "sh")
	if got.code != cli.ExitOK || got.stdout != ":4\n" {
		t.Errorf("__complete sh = %+v, want 0 and no candidate", got)
	}
	got = runTree(t, root, "__complete", "ship", "")
	if got.code != cli.ExitOK || got.stdout != "red\ngreen\n:4\n" {
		t.Errorf("__complete ship \"\" = %+v, want 0 and red, green", got)
	}
}

// groupApp returns an App, with -v/--verbose, --json and a pre-run hook recording its call in c
// as "pre", whose command "remote add" records its run in c as "run". "remote" declares the
// inherited --profile, and "add" declares --name, --url, --token and --user and lists groups.
func groupApp(c *calls, groups ...spec.FlagGroup) *cli.App {
	app := cli.New(identity(), cli.WithVerbose(), cli.WithJSON(), preHook(c, "", nil))
	app.Add(&spec.Command{
		Name:    "remote",
		Summary: "Manage remotes",
		Flags:   []spec.Flag{spec.StringFlag("profile", "the profile to use", spec.Inherited())},
		Commands: []*spec.Command{{
			Name:    "add",
			Summary: "Add a remote",
			Flags: []spec.Flag{
				spec.StringFlag("name", "the remote's name"),
				spec.StringFlag("url", "the remote's URL"),
				spec.StringFlag("token", "the token to authenticate with"),
				spec.StringFlag("user", "the user to authenticate as"),
			},
			FlagGroups: groups,
			Run: func(context.Context, *spec.Invocation) error {
				c.add("run")
				return nil
			},
		}},
	})
	return app
}

func TestExecuteArgsFlagGroups(t *testing.T) {
	exclusive := func(flags ...string) spec.FlagGroup {
		return spec.FlagGroup{Kind: spec.MutuallyExclusive, Flags: flags}
	}
	together := func(flags ...string) spec.FlagGroup {
		return spec.FlagGroup{Kind: spec.RequiredTogether, Flags: flags}
	}
	tests := []struct {
		name    string
		groups  []spec.FlagGroup
		args    []string
		want    result
		wantLog string
	}{
		{
			name:    "mutually exclusive, two set",
			groups:  []spec.FlagGroup{exclusive("name", "url", "token")},
			args:    []string{"remote", "add", "--token", "t", "--url", "u"},
			want:    result{code: cli.ExitUsage, stderr: "tool: remote add: --url and --token are mutually exclusive\n"},
			wantLog: "",
		},
		{
			name:    "mutually exclusive, all set, names the first two in declaration order",
			groups:  []spec.FlagGroup{exclusive("name", "url", "token")},
			args:    []string{"remote", "add", "--token", "t", "--url", "u", "--name", "n"},
			want:    result{code: cli.ExitUsage, stderr: "tool: remote add: --name and --url are mutually exclusive\n"},
			wantLog: "",
		},
		{
			name:    "mutually exclusive, an explicit default counts as set",
			groups:  []spec.FlagGroup{exclusive("name", "url")},
			args:    []string{"remote", "add", "--name=", "--url="},
			want:    result{code: cli.ExitUsage, stderr: "tool: remote add: --name and --url are mutually exclusive\n"},
			wantLog: "",
		},
		{
			name:    "mutually exclusive, one set",
			groups:  []spec.FlagGroup{exclusive("name", "url")},
			args:    []string{"remote", "add", "--url", "u"},
			want:    result{code: cli.ExitOK},
			wantLog: "pre run",
		},
		{
			name:    "mutually exclusive, none set",
			groups:  []spec.FlagGroup{exclusive("name", "url")},
			args:    []string{"remote", "add"},
			want:    result{code: cli.ExitOK},
			wantLog: "pre run",
		},
		{
			name:    "required together, one missing",
			groups:  []spec.FlagGroup{together("token", "user")},
			args:    []string{"remote", "add", "--user", "u"},
			want:    result{code: cli.ExitUsage, stderr: "tool: remote add: --user requires --token\n"},
			wantLog: "",
		},
		{
			name:    "required together, names the first set and the first unset",
			groups:  []spec.FlagGroup{together("name", "url", "token", "user")},
			args:    []string{"remote", "add", "--user", "u", "--url", "x"},
			want:    result{code: cli.ExitUsage, stderr: "tool: remote add: --url requires --name\n"},
			wantLog: "",
		},
		{
			name:    "required together, none set",
			groups:  []spec.FlagGroup{together("token", "user")},
			args:    []string{"remote", "add"},
			want:    result{code: cli.ExitOK},
			wantLog: "pre run",
		},
		{
			name:    "required together, all set",
			groups:  []spec.FlagGroup{together("token", "user")},
			args:    []string{"remote", "add", "--token", "t", "--user", "u"},
			want:    result{code: cli.ExitOK},
			wantLog: "pre run",
		},
		{
			name:    "groups are checked in order and the first violation is reported",
			groups:  []spec.FlagGroup{together("token", "user"), exclusive("name", "url")},
			args:    []string{"remote", "add", "--name", "n", "--url", "u", "--token", "t"},
			want:    result{code: cli.ExitUsage, stderr: "tool: remote add: --token requires --user\n"},
			wantLog: "",
		},
		{
			name:    "an inherited flag set after the subcommand",
			groups:  []spec.FlagGroup{exclusive("profile", "token")},
			args:    []string{"remote", "add", "--profile", "p", "--token", "t"},
			want:    result{code: cli.ExitUsage, stderr: "tool: remote add: --profile and --token are mutually exclusive\n"},
			wantLog: "",
		},
		{
			name:    "an inherited flag set before the subcommand",
			groups:  []spec.FlagGroup{together("profile", "user")},
			args:    []string{"remote", "--profile", "p", "add"},
			want:    result{code: cli.ExitUsage, stderr: "tool: remote add: --profile requires --user\n"},
			wantLog: "",
		},
		{
			name:    "a standard flag",
			groups:  []spec.FlagGroup{exclusive("json", "url")},
			args:    []string{"--json", "remote", "add", "--url", "u"},
			want:    result{code: cli.ExitUsage, stderr: "tool: remote add: --json and --url are mutually exclusive\n"},
			wantLog: "",
		},
		{
			name:    "a standard flag set alone",
			groups:  []spec.FlagGroup{together("verbose", "user")},
			args:    []string{"remote", "add", "-v"},
			want:    result{code: cli.ExitUsage, stderr: "tool: remote add: --verbose requires --user\n"},
			wantLog: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := &calls{}
			got := runApp(t, groupApp(c, tt.groups...), tt.args...)
			if got != tt.want {
				t.Errorf("ExecuteArgs(%q)\n got: %+v\nwant: %+v", tt.args, got, tt.want)
			}
			if c.String() != tt.wantLog {
				t.Errorf("ExecuteArgs(%q) calls %q, want %q", tt.args, c.String(), tt.wantLog)
			}
		})
	}
}

func TestExecuteArgsFlagGroupsLeaveHelpAlone(t *testing.T) {
	c := &calls{}
	app := groupApp(c, spec.FlagGroup{Kind: spec.MutuallyExclusive, Flags: []string{"name", "url"}})
	args := []string{"remote", "add", "--name", "n", "--url", "u", "--help"}
	got := runApp(t, app, args...)
	if got.code != cli.ExitOK || got.stderr != "" || !strings.Contains(got.stdout, "Add a remote") || c.String() != "" {
		t.Errorf("ExecuteArgs(%q) = %+v, calls %q; want help on stdout, exit 0 and no calls", args, got, c.String())
	}
}

func TestExecuteArgsFlagGroupsApplyToTheirOwnCommand(t *testing.T) {
	c := &calls{}
	app := cli.New(identity())
	app.Add(&spec.Command{
		Name:    "remote",
		Summary: "Manage remotes",
		Flags: []spec.Flag{
			spec.StringFlag("profile", "the profile to use", spec.Inherited()),
			spec.StringFlag("token", "the token", spec.Inherited()),
		},
		FlagGroups: []spec.FlagGroup{{Kind: spec.MutuallyExclusive, Flags: []string{"profile", "token"}}},
		Run: func(context.Context, *spec.Invocation) error {
			c.add("remote")
			return nil
		},
		Commands: []*spec.Command{{
			Name:    "add",
			Summary: "Add a remote",
			Run: func(context.Context, *spec.Invocation) error {
				c.add("add")
				return nil
			},
		}},
	})
	args := []string{"remote", "add", "--profile", "p", "--token", "t"}
	if got := runApp(t, app, args...); got != (result{code: cli.ExitOK}) || c.String() != "add" {
		t.Errorf("ExecuteArgs(%q) = %+v, calls %q; want exit 0 and calls \"add\"", args, got, c.String())
	}
}

func TestExecuteArgsRefusesFlagGroupsOnACommandWithoutRun(t *testing.T) {
	app := cli.New(identity())
	app.Add(&spec.Command{
		Name:       "remote",
		Summary:    "Manage remotes",
		Flags:      []spec.Flag{spec.StringFlag("profile", "the profile to use"), spec.StringFlag("token", "the token")},
		FlagGroups: []spec.FlagGroup{{Kind: spec.MutuallyExclusive, Flags: []string{"profile", "token"}}},
		Commands: []*spec.Command{{
			Name:    "add",
			Summary: "Add a remote",
			Run:     func(context.Context, *spec.Invocation) error { return nil },
		}},
	})
	got := runApp(t, app, "remote", "add")
	if got.code != cli.ExitError || got.stdout != "" || !strings.HasPrefix(got.stderr, "tool: invalid command tree\n") ||
		!strings.Contains(got.stderr, "FlagGroups on a command with no Run") {
		t.Errorf("ExecuteArgs = %+v, want ExitError, no stdout and an invalid command tree naming the groups", got)
	}
}

// exitsTwo is the annotation set that lets a command exit 2 through spec.Coded.
func exitsTwo() map[string]string {
	return map[string]string{spec.ExitsTwo: "yes"}
}

// exitsTwoCommands returns the commands of a tool where "do" carries spec.ExitsTwo and takes an
// int --n, its sibling "other" does not, and the group "group" carries it while its subcommand
// "leaf" does not. Each run function returns err.
func exitsTwoCommands(err error) []*spec.Command {
	run := func(context.Context, *spec.Invocation) error { return err }
	return []*spec.Command{
		{Name: "do", Annotations: exitsTwo(), Flags: []spec.Flag{spec.IntFlag("n", "a number")}, Run: run},
		{Name: "other", Run: run},
		{
			Name:        "group",
			Annotations: exitsTwo(),
			Commands:    []*spec.Command{{Name: "leaf", Run: run}},
		},
	}
}

// exitsTwoRoot returns a tree of a tool named "tool" holding exitsTwoCommands(err).
func exitsTwoRoot(err error) *spec.Command {
	return &spec.Command{Name: "tool", Commands: exitsTwoCommands(err)}
}

// exitsTwoApp returns an App configured by opts holding exitsTwoCommands(err).
func exitsTwoApp(err error, opts ...cli.Option) *cli.App {
	app := cli.New(identity(), opts...)
	for _, c := range exitsTwoCommands(err) {
		app.Add(c)
	}
	return app
}

// exitsTwoCases are the outcomes of the commands of exitsTwoCommands, whatever runs them.
func exitsTwoCases() []struct {
	name string
	err  error
	args []string
	want result
} {
	boom := errors.New("boom")
	return []struct {
		name string
		err  error
		args []string
		want result
	}{
		{name: "coded 2", err: spec.Coded(2, boom), args: []string{"do"},
			want: result{code: cli.ExitUsage, stderr: "tool: boom\n"}},
		{name: "coded 2 wrapped", err: fmt.Errorf("check: %w", spec.Coded(2, boom)), args: []string{"do"},
			want: result{code: cli.ExitUsage, stderr: "tool: check\n  → boom\n"}},
		{name: "plain error", err: boom, args: []string{"do"},
			want: result{code: cli.ExitError, stderr: "tool: boom\n"}},
		{name: "coded 4", err: spec.Coded(4, boom), args: []string{"do"},
			want: result{code: 4, stderr: "tool: boom\n"}},
		{name: "reported coded 2", err: spec.Reported(spec.Coded(2, boom)), args: []string{"do"},
			want: result{code: cli.ExitUsage}},
		{name: "outer 2 over inner 4", err: spec.Coded(2, spec.Coded(4, boom)), args: []string{"do"},
			want: result{code: cli.ExitUsage, stderr: "tool: boom\n"}},
		{name: "outer 4 over inner 2", err: spec.Coded(4, spec.Coded(2, boom)), args: []string{"do"},
			want: result{code: 4, stderr: "tool: boom\n"}},
		{name: "joined 2 first", err: errors.Join(spec.Coded(2, boom), spec.Coded(4, boom)), args: []string{"do"},
			want: result{code: cli.ExitUsage, stderr: "tool: 2 errors\n  • boom\n  • boom\n"}},
		{name: "joined 4 first", err: errors.Join(spec.Coded(4, boom), spec.Coded(2, boom)), args: []string{"do"},
			want: result{code: 4, stderr: "tool: 2 errors\n  • boom\n  • boom\n"}},
		{name: "malformed flag", err: spec.Coded(2, boom), args: []string{"do", "--n=x"},
			want: result{code: cli.ExitUsage, stderr: "tool: do: invalid argument \"x\" for \"--n\" flag: must be an integer\n"}},
		{name: "unannotated sibling", err: spec.Coded(2, boom), args: []string{"other"},
			want: result{code: cli.ExitError, stderr: "tool: boom\n"}},
		{name: "annotated parent", err: spec.Coded(2, boom), args: []string{"group", "leaf"},
			want: result{code: cli.ExitError, stderr: "tool: boom\n"}},
	}
}

func TestExecuteArgsExitsTwoAnnotation(t *testing.T) {
	for _, tt := range exitsTwoCases() {
		t.Run(tt.name, func(t *testing.T) {
			if got := runTree(t, exitsTwoRoot(tt.err), tt.args...); got != tt.want {
				t.Errorf("got: %+v\nwant: %+v", got, tt.want)
			}
		})
	}
}

func TestAppExitsTwoAnnotation(t *testing.T) {
	for _, tt := range exitsTwoCases() {
		t.Run(tt.name, func(t *testing.T) {
			if got := runApp(t, exitsTwoApp(tt.err), tt.args...); got != tt.want {
				t.Errorf("got: %+v\nwant: %+v", got, tt.want)
			}
		})
	}
}

func TestExecuteArgsExitsTwoAnnotationWithHooksAndRegistry(t *testing.T) {
	two := spec.Coded(2, errors.New("pre"))
	registry := []func(error) (int, bool){registerSentinel(9)}
	pre := []func(context.Context, *spec.Invocation, spec.CommandInfo) (context.Context, error){
		func(ctx context.Context, _ *spec.Invocation, _ spec.CommandInfo) (context.Context, error) {
			return ctx, two
		},
	}
	post := func(err error) []func(context.Context, *spec.Invocation, spec.CommandInfo, error) error {
		return []func(context.Context, *spec.Invocation, spec.CommandInfo, error) error{
			func(context.Context, *spec.Invocation, spec.CommandInfo, error) error { return err },
		}
	}
	tests := []struct {
		name string
		run  error
		c    cli.ExecuteConfig
		args []string
		want result
	}{
		{name: "pre-run coded 2", c: cli.ExecuteConfig{PreRun: pre}, args: []string{"do"},
			want: result{code: cli.ExitUsage, stderr: "tool: pre\n"}},
		{name: "pre-run coded 2 on an unannotated command", c: cli.ExecuteConfig{PreRun: pre},
			args: []string{"other"}, want: result{code: cli.ExitError, stderr: "tool: pre\n"}},
		{name: "post-run error after a success", c: cli.ExecuteConfig{PostRun: post(two)},
			args: []string{"do"}, want: result{code: cli.ExitError, stderr: "tool: pre\n"}},
		{name: "coded 2 with a failing post-run", run: spec.Coded(2, errors.New("run")),
			c: cli.ExecuteConfig{PostRun: post(errors.New("post"))}, args: []string{"do"},
			want: result{code: cli.ExitUsage, stderr: "tool: run\n"}},
		{name: "coded 2 beats a registration", run: spec.Coded(2, sentinelError{}),
			c: cli.ExecuteConfig{Registry: registry}, args: []string{"do"},
			want: result{code: cli.ExitUsage, stderr: "tool: sentinel\n"}},
		{name: "registration on an unannotated command", run: spec.Coded(2, sentinelError{}),
			c: cli.ExecuteConfig{Registry: registry}, args: []string{"other"},
			want: result{code: 9, stderr: "tool: sentinel\n"}},
		{name: "registration of an uncoded error", run: sentinelError{},
			c: cli.ExecuteConfig{Registry: registry}, args: []string{"do"},
			want: result{code: 9, stderr: "tool: sentinel\n"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := runCtx(context.Background(), exitsTwoRoot(tt.run), tt.c, tt.args...); got != tt.want {
				t.Errorf("got: %+v\nwant: %+v", got, tt.want)
			}
		})
	}
}

func TestExitsTwoPostRunHookReceivesTheRunError(t *testing.T) {
	runErr := spec.Coded(2, errors.New("run"))
	var got error
	post := cli.WithPostRun(func(_ context.Context, _ *spec.Invocation, _ spec.CommandInfo, err error) error {
		got = err
		return errors.New("post")
	})
	if res := runApp(t, exitsTwoApp(runErr, post), "do"); res.code != cli.ExitUsage {
		t.Errorf("exit code %d, want %d (stderr %q)", res.code, cli.ExitUsage, res.stderr)
	}
	if got != runErr {
		t.Errorf("post-run hook received %#v, want the run error %#v", got, runErr)
	}
}

func TestAppExitsTwoAnnotationWithHooksAndRegistrations(t *testing.T) {
	boom := errors.New("boom")
	preTwo := cli.WithPreRun(func(ctx context.Context, _ *spec.Invocation, _ spec.CommandInfo) (context.Context, error) {
		return ctx, spec.Coded(2, boom)
	})
	byType := cli.WithExitCodeAs(func(e exitErr) int { return e.code })
	tests := []struct {
		name string
		err  error
		opts []cli.Option
		args []string
		want int
	}{
		{name: "pre-run coded 2", opts: []cli.Option{preTwo}, args: []string{"do"}, want: cli.ExitUsage},
		{name: "pre-run coded 2 on an unannotated command", opts: []cli.Option{preTwo},
			args: []string{"other"}, want: cli.ExitError},
		{name: "pre-run coded 2 on version", opts: []cli.Option{preTwo, cli.WithBuildInfo(versionInfo())},
			args: []string{"version"}, want: cli.ExitError},
		{name: "pre-run coded 2 on config path", opts: []cli.Option{preTwo, cli.WithConfig(toolDefaults())},
			args: []string{"config", "path"}, want: cli.ExitError},
		{name: "post-run error after a success", args: []string{"do"},
			opts: []cli.Option{cli.WithPostRun(func(context.Context, *spec.Invocation, spec.CommandInfo, error) error {
				return spec.Coded(2, boom)
			})},
			want: cli.ExitError},
		{name: "coded 2 beats a registration", err: spec.Coded(2, errExitSentinel),
			opts: []cli.Option{cli.WithExitCode(7, errExitSentinel)}, args: []string{"do"}, want: cli.ExitUsage},
		{name: "registration on an unannotated command", err: spec.Coded(2, errExitSentinel),
			opts: []cli.Option{cli.WithExitCode(7, errExitSentinel)}, args: []string{"other"}, want: 7},
		{name: "a typed registration cannot give 2", err: exitErr{code: 2},
			opts: []cli.Option{byType}, args: []string{"do"}, want: cli.ExitError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newConfigEnv(t, "")
			if got := e.run(t, exitsTwoApp(tt.err, tt.opts...), tt.args...); got.code != tt.want {
				t.Errorf("exit code %d, want %d (stderr %q)", got.code, tt.want, got.stderr)
			}
		})
	}
}

func TestAppExitsTwoAnnotationVersionAndConfigSucceed(t *testing.T) {
	app := exitsTwoApp(spec.Coded(2, errors.New("boom")), cli.WithBuildInfo(versionInfo()),
		cli.WithConfig(toolDefaults()))
	for _, args := range [][]string{{"version"}, {"config", "path"}} {
		e := newConfigEnv(t, "")
		if got := e.run(t, app, args...); got.code != cli.ExitOK {
			t.Errorf("%q: exit code %d, want %d (stderr %q)", args, got.code, cli.ExitOK, got.stderr)
		}
	}
}

func TestAppExitsTwoAnnotationConfigLoadFailureExitsOne(t *testing.T) {
	e := newConfigEnv(t, "port: [1]\n")
	app := exitsTwoApp(spec.Coded(2, errors.New("boom")), cli.WithConfig(toolDefaults()))
	if got := e.run(t, app, "do"); got.code != cli.ExitError {
		t.Errorf("exit code %d, want %d (stderr %q)", got.code, cli.ExitError, got.stderr)
	}
}

func TestWithExitCodeTwoPanicsBesideAnExitsTwoCommand(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("New did not panic")
		}
	}()
	exitsTwoApp(nil, cli.WithExitCode(cli.ExitUsage, errExitSentinel))
}

func TestExecuteArgsExitsTwoAnnotationInterrupted(t *testing.T) {
	tests := []struct {
		name string
		err  func(ctx context.Context) error
		want result
	}{
		{name: "coded 2 context canceled", err: func(ctx context.Context) error { return spec.Coded(2, ctx.Err()) },
			want: result{code: cli.ExitInterrupted}},
		{name: "coded 2 after an interrupt", err: func(context.Context) error { return spec.Coded(2, errors.New("boom")) },
			want: result{code: cli.ExitUsage, stderr: "tool: boom\n"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := &spec.Command{
				Name: "tool",
				Commands: []*spec.Command{{
					Name:        "do",
					Annotations: exitsTwo(),
					Run: func(ctx context.Context, _ *spec.Invocation) error {
						<-ctx.Done()
						return tt.err(ctx)
					},
				}},
			}
			var stderr bytes.Buffer
			code := cli.ExecuteArgs(&spec.Env{Stderr: &stderr, Interrupts: interrupts(1)}, root, []string{"do"})
			if got := (result{code: code, stderr: stderr.String()}); got != tt.want {
				t.Errorf("got: %+v\nwant: %+v", got, tt.want)
			}
		})
	}
}

// TestExecuteArgsUnitOfWorkHoldsTheRootCommandName pins that the run function reads the
// root command's name as the service name.
func TestExecuteArgsUnitOfWorkHoldsTheRootCommandName(t *testing.T) {
	var got string
	root := returning(func(ctx context.Context) error {
		got = execctx.ServiceName(ctx)
		return nil
	})
	if code := cli.ExecuteArgsContext(context.Background(), &spec.Env{}, root, []string{"do"}, cli.ExecuteConfig{}); code != cli.ExitOK {
		t.Fatalf("code %d, want %d", code, cli.ExitOK)
	}
	if got != root.Name {
		t.Errorf("ServiceName = %q, want %q", got, root.Name)
	}
}
