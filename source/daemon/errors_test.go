package daemon

import (
	"errors"
	"fmt"
	"testing"

	"go.vipengele.org/host"
)

func TestSentinelMessages(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"reload timeout", ErrReloadTimeout, "daemon: member reload timed out"},
		{"restart required", ErrRestartRequired, "daemon: restart required"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.err.Error(); got != tt.want {
				t.Errorf("Error() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestSentinelsMatchThroughWrapping(t *testing.T) {
	sentinels := []struct {
		name string
		err  error
	}{
		{"reload timeout", ErrReloadTimeout},
		{"restart required", ErrRestartRequired},
		{"already running", ErrAlreadyRunning},
	}
	for _, tt := range sentinels {
		wrappers := []struct {
			name string
			wrap func(error) error
		}{
			{"wrapped", func(e error) error { return fmt.Errorf("ctx: %w", e) }},
			{"joined", func(e error) error { return errors.Join(errors.New("other"), e) }},
		}
		for _, w := range wrappers {
			t.Run(tt.name+" "+w.name, func(t *testing.T) {
				if !errors.Is(w.wrap(tt.err), tt.err) {
					t.Errorf("errors.Is lost %v through %s", tt.err, w.name)
				}
				for _, other := range sentinels {
					if other.err != tt.err && errors.Is(w.wrap(tt.err), other.err) {
						t.Errorf("%v matches %v", tt.err, other.err)
					}
				}
			})
		}
	}
}

func TestRestartRequired(t *testing.T) {
	restart := fmt.Errorf("reload: %w", ErrRestartRequired)
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"bare", ErrRestartRequired, true},
		{"wrapped", fmt.Errorf("run: %w", ErrRestartRequired), true},
		{"wrapped twice", fmt.Errorf("outer: %w", restart), true},
		{"joined restarts only", errors.Join(ErrRestartRequired, restart), true},
		{"joined restarts inside a wrapper", fmt.Errorf("run: %w", errors.Join(ErrRestartRequired, restart)), true},
		{"joined with stop timeout", errors.Join(ErrRestartRequired, host.ErrStopTimeout), false},
		{"wrapped join with stop timeout", fmt.Errorf("run: %w", errors.Join(restart, host.ErrStopTimeout)), false},
		{"panic", &host.PanicError{Member: "http", Value: "oops"}, false},
		{"panic wrapping a restart", &host.PanicError{Member: "http", Value: ErrRestartRequired}, false},
		{"panic joined with a restart", errors.Join(ErrRestartRequired, &host.PanicError{Member: "http", Value: "oops"}), false},
		{"wrapped panic wrapping a restart", fmt.Errorf("run: %w", &host.PanicError{Member: "http", Value: ErrRestartRequired}), false},
		{"nil", nil, false},
		{"unrelated", errors.New("other"), false},
		{"wrapped unrelated", fmt.Errorf("run: %w", host.ErrServiceExited), false},
		{"joined with no members", emptyJoin{}, false},
		{"wrapped join with no members", fmt.Errorf("run: %w", emptyJoin{}), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := RestartRequested(tt.err); got != tt.want {
				t.Errorf("RestartRequested(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}

// emptyJoin is a joined error with no members.
type emptyJoin struct{}

func (emptyJoin) Error() string   { return "empty" }
func (emptyJoin) Unwrap() []error { return nil }
