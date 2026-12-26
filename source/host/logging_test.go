package host

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"go.vipengele.org/commons/logging"
)

// recorder returns a Logger and what it has written.
func recorder(t *testing.T) (*logging.Logger, func() string) {
	t.Helper()
	var out bytes.Buffer
	log, err := logging.New(logging.Options{Writer: &out, Level: slog.LevelDebug})
	if err != nil {
		t.Fatalf("logging.New: %v", err)
	}
	return log, out.String
}

func failingLogging(err error) func(*Host) (*logging.Logger, error) {
	return func(*Host) (*logging.Logger, error) { return nil, err }
}

func TestTheLoggingStepReplacesTheLoggerOfWithLogger(t *testing.T) {
	first, _ := recorder(t)
	built, _ := recorder(t)
	h := newHost(t, []Option{WithLogger(first)})
	ConfigureConfiguration(h, settingsUnderTest{Port: 80}, fromEnv)
	h.ConfigureLogging(func(h *Host) (*logging.Logger, error) {
		if h.Logger() != first {
			t.Error("Logger in the logging step is not that of WithLogger")
		}
		if res, ok := Config[settingsUnderTest](h); !ok || res.Value().Port != 80 {
			t.Errorf("Config in the logging step = %v, %v, want port 80", res.Value(), ok)
		}
		return built, nil
	})
	h.Configure(func(h *Host) error {
		if h.Logger() != built {
			t.Error("Logger in a Configure step is not that of the logging step")
		}
		return nil
	})

	if err := h.Run(t.Context()); err != nil {
		t.Fatalf("Run = %v, want nil", err)
	}
	if h.Logger() != built {
		t.Error("Logger after Run is not that of the logging step")
	}
}

func TestTheLoggerOfTheLoggingStepRecordsTheConfigurationLoad(t *testing.T) {
	initial, initialRecords := recorder(t)
	built, builtRecords := recorder(t)
	h := newHost(t, []Option{WithLogger(initial)})
	ConfigureConfiguration(h, settingsUnderTest{}, fromEnv)
	h.ConfigureLogging(func(*Host) (*logging.Logger, error) { return built, nil })

	if err := h.Run(t.Context()); err != nil {
		t.Fatalf("Run = %v, want nil", err)
	}
	if got := builtRecords(); !strings.Contains(got, `msg="configuration loaded"`) {
		t.Errorf("records of the logging step = %q, want the load", got)
	}
	if got := initialRecords(); got != "" {
		t.Errorf("records of the initial logger = %q, want none", got)
	}
}

func TestAHostWithNoConfigurationRecordsNoLoad(t *testing.T) {
	log, records := recorder(t)
	h := newHost(t, []Option{WithLogger(log)})

	if err := h.Run(t.Context()); err != nil {
		t.Fatalf("Run = %v, want nil", err)
	}
	if got := records(); got != "" {
		t.Errorf("records = %q, want none", got)
	}
}

func TestAHostGivenNoLoggerHasOne(t *testing.T) {
	if newHost(t, nil).Logger() == nil {
		t.Error("Logger = nil, want the default")
	}
}

func TestAFailedLoggingStepCallsNoLaterStep(t *testing.T) {
	for name, tt := range map[string]struct {
		step func(*Host) (*logging.Logger, error)
		want string
	}{
		"error":     {failingLogging(errors.New("boom")), "host: logging: boom"},
		"no logger": {failingLogging(nil), "host: logging: logging step returned no logger"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHost(t, nil)
			h.ConfigureLogging(tt.step)
			h.Configure(func(*Host) error { t.Error("Configure step called"); return nil })
			wantMessage(t, h.Run(t.Context()), tt.want)
		})
	}
}

func TestALoggingStepAddedAfterItsTurnFailsRun(t *testing.T) {
	h := newHost(t, nil)
	h.Configure(func(h *Host) error {
		h.ConfigureLogging(failingLogging(nil))
		return nil
	})

	wantMessage(t, h.Run(t.Context()), "host: configure: logging step added after logging has been set up")
}
