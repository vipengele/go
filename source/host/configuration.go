package host

import (
	"context"
	"errors"
	"log/slog"

	"go.vipengele.org/config"
)

// ConfigureConfiguration sets the configuration step of h, the first thing Run does: it loads a T
// with config.Load from defaults and the providers sources returns, which may read h.Args and
// h.LookupEnv. Config reads what was loaded. h.Logger logs the load and its failure, the failure
// without the text of the error, which may hold a configuration value; Run returns the error.
//
// A Host has one configuration: a second call replaces the step. A call once Run has passed the
// step, from a Configure step for instance, is a failure of Run.
func ConfigureConfiguration[T any](h *Host, defaults T, sources func(*Host) []config.Provider) {
	step := func(h *Host) (any, error) {
		return config.Load(defaults, sources(h)...)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.configurationTaken {
		h.rejectStep(errors.New("configuration step added after configuration has run"))
		return
	}
	h.configuration = step
}

// Config returns the configuration h loaded. It returns false before the configuration step has
// succeeded, without one, and when what was loaded is not a T.
func Config[T any](h *Host) (config.Result[T], bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	res, ok := h.loaded.(config.Result[T])
	return res, ok
}

// loadConfiguration calls the configuration step, if there is one, and keeps what it loaded.
func (h *Host) loadConfiguration(ctx context.Context) error {
	h.mu.Lock()
	step := h.configuration
	h.configurationTaken = true
	h.mu.Unlock()
	if step == nil {
		return nil
	}

	loaded, err := step(h)
	if err != nil {
		h.Logger().LogAttrs(ctx, slog.LevelError, "configuration failed to load")
		return err
	}
	h.mu.Lock()
	h.loaded = loaded
	h.mu.Unlock()
	h.Logger().LogAttrs(ctx, slog.LevelInfo, "configuration loaded")
	return nil
}
