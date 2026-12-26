package host

import (
	"context"
	"errors"
	"log/slog"

	"go.vipengele.org/config"
)

// ConfigureConfiguration sets the configuration step of h, the first thing Run does: it loads a T
// with config.Load from defaults and the providers sources returns, which may read h.Args and
// h.LookupEnv. Config reads what was loaded. h.Logger logs the load and its failure. The error Run
// returns may quote a configuration value, so the failure is logged without its text: the record
// carries the attributes FieldErrorAttrs returns for it.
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

// FieldErrorAttrs returns what a log record may say about err, the failure to load a configuration:
// the key of the first *config.FieldError in it, under "key", and its origin, when it has one, under
// "origin". It returns nil for an error holding none. The text of such an error may quote a
// configuration value, a secret included, so a record carries these in place of the error.
func FieldErrorAttrs(err error) []slog.Attr {
	var fe *config.FieldError
	if !errors.As(err, &fe) {
		return nil
	}
	attrs := []slog.Attr{slog.String("key", fe.Key)}
	if fe.Origin != "" {
		attrs = append(attrs, slog.String("origin", fe.Origin))
	}
	return attrs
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
		// The value and the error text may hold a configuration value, so neither is logged.
		h.Logger().LogAttrs(ctx, slog.LevelError, "configuration failed to load", FieldErrorAttrs(err)...)
		return err
	}
	h.mu.Lock()
	h.loaded = loaded
	h.mu.Unlock()
	h.Logger().LogAttrs(ctx, slog.LevelInfo, "configuration loaded")
	return nil
}
