package host

import (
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
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := newSettings(opt); err == nil {
				t.Error("newSettings succeeded, want an error")
			}
		})
	}
}
