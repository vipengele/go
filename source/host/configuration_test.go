package host

import (
	"context"
	"errors"
	"strings"
	"testing"

	"go.vipengele.org/config"
)

type settingsUnderTest struct {
	Port int
}

// fromEnv is a source that reads through the lookup of the Host.
func fromEnv(h *Host) []config.Provider {
	return []config.Provider{config.Env("APP", h.LookupEnv)}
}

func env(values map[string]string) Option {
	return WithLookupEnv(func(name string) (string, bool) {
		v, ok := values[name]
		return v, ok
	})
}

func TestConfigurationIsLoadedBeforeTheLaterSteps(t *testing.T) {
	log, records := recorder(t)
	h := newHost(t, []Option{WithLogger(log), env(map[string]string{"APP_PORT": "81"})})
	var seen []int
	read := func(h *Host) {
		res, ok := Config[settingsUnderTest](h)
		if !ok {
			t.Error("Config = false, want the loaded configuration")
		}
		seen = append(seen, res.Value().Port)
	}
	h.Configure(func(h *Host) error { read(h); return nil })
	ConfigureConfiguration(h, settingsUnderTest{Port: 80}, fromEnv)
	if _, ok := Config[settingsUnderTest](h); ok {
		t.Error("Config before Run = true, want false")
	}

	if err := h.Run(t.Context()); err != nil {
		t.Fatalf("Run = %v, want nil", err)
	}
	equal(t, "ports", seen, []int{81})
	if _, ok := Config[int](h); ok {
		t.Error("Config of another type = true, want false")
	}
	if got := records(); !strings.Contains(got, `msg="configuration loaded"`) {
		t.Errorf("records = %q, want the load", got)
	}
}

func TestAFailedConfigurationIsLoggedAndCallsNoLaterStep(t *testing.T) {
	log, records := recorder(t)
	h := newHost(t, []Option{WithLogger(log), env(map[string]string{"APP_PORT": "x"})})
	ConfigureConfiguration(h, settingsUnderTest{}, fromEnv)
	h.ConfigureLogging(failingLogging(errors.New("logging step called")))
	h.Configure(func(*Host) error { t.Error("Configure step called"); return nil })

	err := h.Run(t.Context())
	if err == nil || !strings.HasPrefix(err.Error(), "host: configuration: ") {
		t.Errorf("Run = %v, want the configuration error", err)
	}
	if _, ok := Config[settingsUnderTest](h); ok {
		t.Error("Config = true, want false")
	}
	if got := records(); !strings.Contains(got, `level=ERROR msg="configuration failed to load"`) ||
		!strings.Contains(got, "APP_PORT") {
		t.Errorf("records = %q, want the failure", got)
	}
}

func TestAConfigurationStepAddedAfterItsTurnFailsRun(t *testing.T) {
	h := newHost(t, nil)
	h.Configure(func(h *Host) error {
		ConfigureConfiguration(h, settingsUnderTest{}, fromEnv)
		return nil
	})
	h.Configure(func(*Host) error { t.Error("Configure step called"); return nil })

	wantMessage(t, h.Run(t.Context()), "host: configure: configuration step added after configuration has run")
}

func TestAConfigurationStepAddedWhileRunningStopsTheHost(t *testing.T) {
	h := newHost(t, nil)
	h.Add(NewTask("late", func(context.Context) error {
		ConfigureConfiguration(h, settingsUnderTest{}, fromEnv)
		return nil
	}))

	if err := h.Run(t.Context()); err == nil {
		t.Error("Run = nil, want the late step")
	}
}
