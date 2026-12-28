package cli_test

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	cli "go.vipengele.org/cli/core"
	"go.vipengele.org/cli/core/command/config"
	"go.vipengele.org/cli/spec"
)

// editorConfig is the configuration "config edit" edits in these tests.
type editorConfig struct {
	Name string
}

// editorRun runs "config edit" with the default launcher and a script as the editor, on pipes: the
// script prints "ready", waits for a line of its standard input and then saves "name: edited".
type editorRun struct {
	t          *testing.T
	interrupts chan struct{}
	path       string
	ready      *bufio.Reader
	answer     *os.File
	code       chan int
	ended      chan struct{}
}

// startEditorRun starts a run under ctx whose "config edit" is followed, in the same run function,
// by after with the run's context. A non-empty editor replaces the script. The run function has
// returned when t ends.
func startEditorRun(t *testing.T, ctx context.Context, editor string, after func(ctx context.Context)) *editorRun {
	t.Helper()
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("no /bin/sh")
	}
	dir := t.TempDir()
	if editor == "" {
		script := filepath.Join(dir, "editor.sh")
		if err := os.WriteFile(script, []byte("echo ready\nread line\necho 'name: edited' > \"$1\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		editor = "/bin/sh " + script
	}
	stdin, answer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	ready, stdout, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr, err := os.Create(filepath.Join(dir, "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	r := &editorRun{
		t:          t,
		interrupts: make(chan struct{}),
		path:       filepath.Join(dir, "config", "config.yaml"),
		ready:      bufio.NewReader(ready),
		answer:     answer,
		code:       make(chan int, 1),
		ended:      make(chan struct{}),
	}
	group := config.New(config.Options[editorConfig]{Path: r.path})
	for _, c := range group.Commands {
		if c.Name != "edit" {
			continue
		}
		edit := c.Run
		c.Run = func(ctx context.Context, inv *spec.Invocation) error {
			defer close(r.ended)
			err := edit(ctx, inv)
			after(ctx)
			return err
		}
	}
	env := &spec.Env{
		Stdin: stdin, Stdout: stdout, Stderr: stderr,
		Terminal:   func(spec.Stream) bool { return true },
		LookupEnv:  func(key string) (string, bool) { return editor, key == "EDITOR" },
		Interrupts: r.interrupts,
	}
	root := &spec.Command{Name: "tool", Commands: []*spec.Command{group}}
	go func() {
		r.code <- cli.ExecuteArgsContext(ctx, env, root, []string{"config", "edit"}, cli.ExecuteConfig{})
	}()
	t.Cleanup(func() {
		_ = answer.Close()
		await(t, r.ended, "the run function to return")
		for _, f := range []io.Closer{stdin, ready, stdout, stderr} {
			_ = f.Close()
		}
	})
	return r
}

// await fails t when ch delivers nothing in time.
func await[T any](t *testing.T, ch <-chan T, what string) (v T) {
	t.Helper()
	select {
	case v = <-ch:
	case <-time.After(10 * time.Second):
		t.Errorf("timed out waiting for %s", what)
	}
	return v
}

// interrupt sends n interrupts, each once the watcher has taken the one before it.
func (r *editorRun) interrupt(n int) {
	r.t.Helper()
	for range n {
		select {
		case r.interrupts <- struct{}{}:
		case <-time.After(10 * time.Second):
			r.t.Error("timed out sending an interrupt")
		}
	}
}

// waitReady waits until the editor runs.
func (r *editorRun) waitReady() {
	r.t.Helper()
	if line, err := r.ready.ReadString('\n'); err != nil || line != "ready\n" {
		r.t.Fatalf("editor printed %q, %v; want %q", line, err, "ready\n")
	}
}

// finishEditor lets the editor save its change and exit.
func (r *editorRun) finishEditor() {
	r.t.Helper()
	if _, err := r.answer.WriteString("\n"); err != nil {
		r.t.Fatal(err)
	}
}

// wantCode fails the test unless the run exits with want.
func (r *editorRun) wantCode(want int) {
	r.t.Helper()
	if got := await(r.t, r.code, "the exit code"); got != want {
		r.t.Errorf("code %d, want %d", got, want)
	}
}

// wantEdited fails the test unless the edit is in the configuration file.
func (r *editorRun) wantEdited() {
	r.t.Helper()
	if got, err := os.ReadFile(r.path); err != nil || string(got) != "name: edited\n" {
		r.t.Errorf("configuration file holds %q, %v; want the edit", got, err)
	}
}

func TestInterruptsWhileTheEditorRunsAreIgnored(t *testing.T) {
	for _, tt := range []struct {
		name string
		n    int
	}{{"one", 1}, {"two", 2}} {
		t.Run(tt.name, func(t *testing.T) {
			r := startEditorRun(t, t.Context(), "", func(context.Context) {})
			r.waitReady()
			r.interrupt(tt.n)
			r.finishEditor()
			r.wantCode(cli.ExitOK)
			r.wantEdited()
		})
	}
}

func TestAnInterruptAfterTheEditorCancelsTheRun(t *testing.T) {
	exited := make(chan struct{})
	r := startEditorRun(t, t.Context(), "", func(ctx context.Context) {
		if err := ctx.Err(); err != nil {
			t.Errorf("context after the editor exited: %v, want nil", err)
		}
		close(exited)
		await(t, ctx.Done(), "the interrupt to cancel the run")
	})
	r.waitReady()
	r.interrupt(2)
	r.finishEditor()
	await(t, exited, "the editor to exit")
	r.interrupt(1)
	// The interrupts of the editor do not count, so this one cancels the run and does not abandon it.
	r.wantCode(cli.ExitOK)
	r.wantEdited()
}

func TestTwoInterruptsAfterTheEditorAbandonTheRun(t *testing.T) {
	exited, gate := make(chan struct{}), make(chan struct{})
	r := startEditorRun(t, t.Context(), "", func(context.Context) {
		close(exited)
		<-gate
	})
	defer close(gate)
	r.waitReady()
	r.interrupt(1)
	r.finishEditor()
	await(t, exited, "the editor to exit")
	r.interrupt(2)
	r.wantCode(cli.ExitInterrupted)
}

func TestAnInterruptAfterAnEditorThatDidNotStartCancelsTheRun(t *testing.T) {
	exited := make(chan struct{})
	r := startEditorRun(t, t.Context(), filepath.Join(t.TempDir(), "missing"), func(ctx context.Context) {
		close(exited)
		await(t, ctx.Done(), "the interrupt to cancel the run")
	})
	await(t, exited, "the editor to fail")
	r.interrupt(1)
	r.wantCode(cli.ExitError)
}

func TestCancellingTheParentContextEndsTheEditor(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r := startEditorRun(t, ctx, "", func(context.Context) {})
	r.waitReady()
	r.interrupt(1)
	cancel()
	r.wantCode(cli.ExitError)
	if _, err := os.Stat(r.path); !os.IsNotExist(err) {
		t.Errorf("Stat of the configuration file = %v, want none written", err)
	}
}

// readerFunc is an io.Reader that calls itself.
type readerFunc func(p []byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// TestAnInterruptAtTheReEditPromptKeepsTheEdit interrupts the run while the prompt waits for the
// answer, which is then to edit again.
func TestAnInterruptAtTheReEditPromptKeepsTheEdit(t *testing.T) {
	const invalid = "bogus: 1\n"
	path := filepath.Join(t.TempDir(), "config.yaml")
	interrupts := make(chan struct{})
	var (
		runCtx context.Context
		opened []string
		stderr bytes.Buffer
	)
	group := config.New(config.Options[editorConfig]{
		Path: path,
		Editor: func(ctx context.Context, _ *spec.Env, temp string) error {
			runCtx, opened = ctx, append(opened, temp)
			return os.WriteFile(temp, []byte(invalid), 0o600)
		},
	})
	env := &spec.Env{
		Stdin: readerFunc(func(p []byte) (int, error) {
			interrupts <- struct{}{}
			await(t, runCtx.Done(), "the interrupt to cancel the run")
			return copy(p, "\n"), nil
		}),
		Stdout: io.Discard, Stderr: &stderr,
		Terminal:   func(spec.Stream) bool { return true },
		Interrupts: interrupts,
	}
	root := &spec.Command{Name: "tool", Commands: []*spec.Command{group}}
	var err error
	for _, c := range group.Commands {
		if run := c.Run; c.Name == "edit" {
			c.Run = func(ctx context.Context, inv *spec.Invocation) error {
				err = run(ctx, inv)
				return err
			}
		}
	}
	if code := cli.ExecuteArgs(env, root, []string{"config", "edit"}); code != cli.ExitInterrupted {
		t.Errorf("code %d, want %d", code, cli.ExitInterrupted)
	}
	if len(opened) != 1 {
		t.Fatalf("editor opened %d times, want once", len(opened))
	}
	if got, readErr := os.ReadFile(opened[0]); readErr != nil || string(got) != invalid {
		t.Errorf("copy holds %q, %v; want the edit", got, readErr)
	}
	want := "the edit is kept in " + opened[0]
	if !strings.Contains(stderr.String(), want) {
		t.Errorf("stderr = %q, want %q", stderr.String(), want)
	}
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), want) {
		t.Errorf("error = %v, want context.Canceled with %q", err, want)
	}
	if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
		t.Errorf("Stat of the configuration file = %v, want none written", statErr)
	}
}
