package cli

import (
	"errors"
	"fmt"
	"log/slog"

	clilogging "go.vipengele.org/cli/core/logging"
	"go.vipengele.org/cli/spec"
	"go.vipengele.org/commons/logging"
	"go.vipengele.org/host"
)

// The keys of the configuration the logging step of [UseLogging] reads.
const (
	levelKey  = "logging.level"
	formatKey = "logging.format"
)

// UseLogging has h build its logger from the command line of app, as the logging step of h
// ([host.Host.ConfigureLogging]). It gives app what [WithLogging] gives it, so app takes
// [WithVerbose] and [WithQuiet] too, and the logger redacts as that option describes,
// [WithRedaction] included. It writes to the standard error of the hosted command and is what
// [host.Host.Logger] and [LoggerFrom] return. h alone decides whether it becomes slog's default.
//
// The level and the format are each, first match wins: what --log-level, -v, -q and --log-format
// set; the key "logging.level" or "logging.format" of the configuration [UseConfiguration] loads,
// when it has one that is not empty; info and text. No other configuration of h is read. A value of
// either key that its flag would refuse is a failure of [host.Host.Run] that names the key. A
// command line that is refused sets nothing, and the command reports the usage error.
//
// [App.Report] writes what the logger still holds of a line without its newline. Call UseLogging
// before h runs, before or after UseConfiguration, and leave the logging step of h to it.
func UseLogging(h *host.Host, app *App) {
	WithLogging()(&app.settings)
	h.ConfigureLogging(app.hostedLogger)
	// The flags of the logger decide what the command line parses to.
	if c := app.hostedConfig; c != nil && c.host == h {
		c.register()
	}
}

// hostedLogger is the logging step of [UseLogging].
func (a *App) hostedLogger(h *host.Host) (*logging.Logger, error) {
	opts := logging.Options{
		Level:     slog.LevelInfo,
		Format:    logging.FormatText,
		Writer:    a.hostedStderr(),
		Redaction: newLoggingFlags(a.settings).redaction,
	}
	if c := a.hostedConfig; c != nil && c.host == h {
		if value := c.value(levelKey); value != "" {
			level, err := clilogging.ParseLevel(value)
			if err != nil {
				return nil, fmt.Errorf("%s must be debug, info, warn or error, not %q", levelKey, value)
			}
			opts.Level = level
		}
		switch value := c.value(formatKey); value {
		case "", spec.FormatText.String():
		case spec.FormatJSON.String():
			opts.Format = logging.FormatJSON
		default:
			return nil, fmt.Errorf("%s must be %s or %s, not %q", formatKey, spec.FormatText, spec.FormatJSON, value)
		}
	}
	if parsed, ok := a.dryRun(h); ok {
		f := parsed.logFlags
		// The hook of the command reports the error.
		if flagged, err := f.options(parsed.inv, parsed.verbose, parsed.quiet); err == nil {
			if f.level.IsSet(parsed.inv) || isSet(parsed.verbose, parsed.inv) || isSet(parsed.quiet, parsed.inv) {
				opts.Level = flagged.Level
			}
			if f.format.IsSet(parsed.inv) {
				opts.Format = logging.FormatText
				if flagged.Format == spec.FormatJSON {
					opts.Format = logging.FormatJSON
				}
			}
		}
	}
	logger, err := logging.New(opts)
	if err != nil {
		return nil, err
	}
	a.hostedLogs = logger.Writer()
	return logger, nil
}

// closeHostedLogs writes what the logger of [UseLogging] holds after its last newline, err being
// what [host.Host.Run] returned. After a second interrupt or a stop that timed out, abandoned work
// may still be writing, and a flush in the middle of a line would split a secret past the redactor,
// as [loggingFlags.flush] describes, so the held bytes stay.
func (a *App) closeHostedLogs(err error) {
	if a.hostedLogs == nil || errors.Is(err, host.ErrInterrupted) || errors.Is(err, host.ErrStopTimeout) {
		return
	}
	// The run is over and has nowhere to report an error of the destination.
	_ = a.hostedLogs.Close()
}
