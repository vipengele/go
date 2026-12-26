package host

import (
	"context"
	"errors"
	"log/slog"

	"go.vipengele.org/config"
)

// ConfigureConfiguration sets the configuration step of h, the first thing Run does: it loads a T
// with config.Load from defaults and the providers sources returns, which may read h.Args and
// h.LookupEnv. Config reads what was loaded.
//
// The record of a load is written once the logging step has succeeded, to the logger it built, and
// without a logging step to h.Logger. A logging step that fails leaves no record of the load. The
// record of a failure to load comes before the logging step, so h.Logger writes it: the logger of
// WithLogger, or else logging.Default(). The error Run returns may quote a configuration value, so
// the failure is logged without its text: the record carries the attributes FieldErrorAttrs returns
// for it.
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

// loadConfiguration calls the configuration step, if there is one, keeps what it loaded and reports
// whether it loaded a configuration. It logs a failure only: the record of a load is for Run to
// write, once the logger of the logging step exists.
func (h *Host) loadConfiguration(ctx context.Context) (bool, error) {
	h.mu.Lock()
	step := h.configuration
	h.configurationTaken = true
	h.mu.Unlock()
	if step == nil {
		return false, nil
	}

	loaded, err := step(h)
	if err != nil {
		// The value and the error text may hold a configuration value, so neither is logged.
		h.Logger().LogAttrs(ctx, slog.LevelError, "configuration failed to load", FieldErrorAttrs(err)...)
		return false, err
	}
	h.mu.Lock()
	h.loaded = loaded
	h.mu.Unlock()
	return true, nil
}
