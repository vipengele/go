package host

import (
	"context"
	"errors"
	"fmt"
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

// refusedToken is a configuration whose validator refuses its token.
type refusedToken struct {
	Token string
}

func (refusedToken) Validate() error {
	return &config.FieldError{Key: "token", Err: errors.New("refused")}
}

// failedLoad runs a Host whose configuration step rejects the value of variable, and checks that
// the failure is logged with attrs and without the value, that Run names the variable and that no
// later step runs.
func failedLoad[T any](t *testing.T, defaults T, variable string, attrs ...string) {
	t.Helper()
	const rejected = "rejected-s3cr3t"
	log, records := recorder(t)
	h := newHost(t, []Option{WithLogger(log), env(map[string]string{variable: rejected})})
	ConfigureConfiguration(h, defaults, fromEnv)
	h.ConfigureLogging(failingLogging(errors.New("logging step called")))
	h.Configure(func(*Host) error { t.Error("Configure step called"); return nil })

	err := h.Run(t.Context())
	if err == nil || !strings.HasPrefix(err.Error(), "host: configuration: ") ||
		!strings.Contains(err.Error(), variable) {
		t.Errorf("Run = %v, want the configuration error naming %s", err, variable)
	}
	if _, ok := Config[T](h); ok {
		t.Error("Config = true, want false")
	}
	got := records()
	if !strings.Contains(got, `level=ERROR msg="configuration failed to load"`) {
		t.Errorf("records = %q, want the failure", got)
	}
	for _, attr := range attrs {
		if !strings.Contains(got, attr) {
			t.Errorf("records = %q, want %s", got, attr)
		}
	}
	if strings.Contains(got, rejected) {
		t.Errorf("records = %q, want no configuration value", got)
	}
}

func TestAFailedConfigurationIsLoggedAndCallsNoLaterStep(t *testing.T) {
	t.Run("a value that does not convert", func(t *testing.T) {
		failedLoad(t, settingsUnderTest{}, "APP_PORT")
	})
	t.Run("a value a validator refuses", func(t *testing.T) {
		failedLoad(t, refusedToken{}, "APP_TOKEN", "key=token", `origin="env APP_TOKEN"`)
	})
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

func TestFieldErrorAttrsNameTheKeyAndOriginAndNeverTheValueOrText(t *testing.T) {
	const secret = "s3cr3t"
	refused := errors.New(secret + " refused")
	tests := []struct {
		name string
		err  error
		want string
	}{
		{
			name: "field error with an origin",
			err:  fmt.Errorf(secret+": %w", &config.FieldError{Key: "db.password", Value: secret, Origin: "env APP_PASSWORD", Err: refused}),
			want: "[key=db.password origin=env APP_PASSWORD]",
		},
		{
			name: "field error without an origin",
			err:  &config.FieldError{Key: "db.password", Value: secret, Err: refused},
			want: "[key=db.password]",
		},
		{
			name: "first of two field errors",
			err:  errors.Join(&config.FieldError{Key: "a"}, &config.FieldError{Key: "b"}),
			want: "[key=a]",
		},
		{name: "any other error", err: refused, want: "[]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := fmt.Sprint(FieldErrorAttrs(tt.err)); got != tt.want {
				t.Errorf("FieldErrorAttrs = %s, want %s", got, tt.want)
			}
		})
	}
}
