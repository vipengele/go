package daemon

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"testing"

	"go.vipengele.org/commons/execctx"
	"go.vipengele.org/commons/logging"
)

// rootChildEnv marks the process TestRunUnderTheStaticRoot runs its checks in. A started root lasts
// as long as its process, so it cannot share one with the tests that run without a root.
const rootChildEnv = "DAEMON_TEST_ROOT_CHILD"

func TestRunUnderTheStaticRoot(t *testing.T) {
	if os.Getenv(rootChildEnv) == "" {
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestRunUnderTheStaticRoot$")
		cmd.Env = append(os.Environ(), rootChildEnv+"=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("child: %v\n%s", err, out)
		}
		return
	}

	key := execctx.NewKey[string]("root.property")
	err := execctx.Start(func(ctx context.Context) error {
		key.Set(ctx, "root")
		return nil
	}, execctx.WithServiceName("tool"))
	if err != nil {
		t.Fatalf("execctx.Start: %v", err)
	}
	command, end := execctx.NewUnitOfWork(context.Background(), execctx.WithServiceName("command"))
	defer end()
	key.Set(command, "command")

	for _, tt := range []struct {
		name string
		opts []Option
		want string
	}{
		{name: "own service name", opts: []Option{WithServiceName("orders")}, want: "orders"},
		{name: "service name of the root", want: "tool"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// An error wrapping ErrNotStarted is the Runner's own, not a reason to run again.
			starts := 0
			run := func(ctx context.Context) error {
				starts++
				if execctx.ID(ctx) == "" {
					t.Error("Runner context holds no execution context")
				}
				if got := execctx.CorrelationID(ctx); got != "" {
					t.Errorf("Correlation ID = %q, want none", got)
				}
				if got := execctx.ServiceName(ctx); got != tt.want {
					t.Errorf("service name = %q, want %q", got, tt.want)
				}
				if got, _ := key.Get(ctx); got != "root" {
					t.Errorf("property = %q, want the root's", got)
				}
				return execctx.ErrNotStarted
			}
			s, err := New([]Runner{Func("a", run)}, append(tt.opts, WithLogger(logging.Discard()))...)
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			if err := s.Run(command); !errors.Is(err, execctx.ErrNotStarted) {
				t.Errorf("Run = %v, want the Runner's error", err)
			}
			if starts != 1 {
				t.Errorf("Runner ran %d times, want 1", starts)
			}
		})
	}
}
