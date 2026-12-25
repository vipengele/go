package host

import (
	"context"
	"os"
	"slices"
	"testing"
	"time"

	"go.vipengele.org/commons/clock"
)

func TestSettingsDefaults(t *testing.T) {
	s, err := newSettings()
	if err != nil {
		t.Fatalf("newSettings: %v", err)
	}
	if s.grace != 10*time.Second || s.startTimeout != 30*time.Second || s.policy != PanicFail || !clock.IsSystem(s.clock) {
		t.Errorf("settings = %+v", s)
	}
}

// A process can be executed with no arguments at all, not even the program name. It replaces
// os.Args, so it must not run in parallel.
func TestSettingsWithoutAProgramName(t *testing.T) {
	args := os.Args
	t.Cleanup(func() { os.Args = args })
	os.Args = nil

	s, err := newSettings()
	if err != nil {
		t.Fatalf("newSettings: %v", err)
	}
	if len(s.args) != 0 {
		t.Errorf("args = %v, want none", s.args)
	}
}

func TestOptionsReject(t *testing.T) {
	for name, opt := range map[string]Option{
		"nil option":             nil,
		"zero grace":             WithGrace(0),
		"zero start timeout":     WithStartTimeout(0),
		"negative start timeout": WithStartTimeout(-1),
		"unknown policy":         WithPanicPolicy(PanicPolicy(99)),
		"nil observer":           WithObserver(nil),
		"nil clock":              WithClock(nil),
		"nil signal source":      WithSignalSource(nil),
		"nil logger":             WithLogger(nil),
		"nil environment lookup": WithLookupEnv(nil),
		"invalid service name":   WithServiceName("two words"),
		"nil initialiser":        WithInitialiser(nil),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := newSettings(opt); err == nil {
				t.Error("newSettings succeeded, want an error")
			}
		})
	}
}

func TestASecondaryHostTakesNoInitialiser(t *testing.T) {
	if _, err := New(WithInitialiser(func(context.Context) error { return nil }), Secondary()); err == nil {
		t.Error("New succeeded, want an error")
	}
}

func TestArgsAndLookupEnvAreThoseOfTheProcessUnlessGiven(t *testing.T) {
	t.Setenv("HOST_TEST_VARIABLE", "set")
	h := newHost(t, nil)
	equal(t, "Args", h.Args(), os.Args[1:])
	if v, ok := h.LookupEnv("HOST_TEST_VARIABLE"); !ok || v != "set" {
		t.Errorf("LookupEnv = %q, %v, want the process environment", v, ok)
	}

	given := []string{"serve", "-v"}
	h = newHost(t, []Option{WithArgs(given), env(nil)})
	given[0] = "changed"
	h.Args()[1] = "changed"
	equal(t, "Args", h.Args(), []string{"serve", "-v"})
	if _, ok := h.LookupEnv("HOST_TEST_VARIABLE"); ok {
		t.Error("LookupEnv = true, want the function given")
	}
	if got := newHost(t, []Option{WithArgs(nil)}).Args(); !slices.Equal(got, nil) {
		t.Errorf("Args = %v, want none", got)
	}
}
