package logging

import (
	"fmt"
	"io"
	"log/slog"
	"strings"

	"go.vipengele.org/cli/spec"
	commonslog "go.vipengele.org/commons/logging"
	"go.vipengele.org/commons/redaction"
)

// Options configures [Setup].
type Options struct {
	// Level is the minimum level a record needs to be written.
	Level slog.Level
	// Format selects the text or JSON handler. The zero value is [spec.FormatText].
	Format spec.Format
	// Writer receives the records. A nil Writer means [os.Stderr].
	Writer io.Writer
	// Redaction names what the logger redacts, used as given. The zero value redacts nothing;
	// the cli package passes redaction.NewRedaction().HTTP().Identity() and the rules of its
	// WithRedaction options.
	Redaction redaction.Redaction
}

// Result is what [Setup] builds.
type Result struct {
	// Logger is the Redacting logger Setup builds. The [slog] default Setup installs writes through
	// its handler, and [commonslog.Logger.Writer] returns the redacting writer between that handler
	// and Options.Writer, which reads each line by its shape, whatever Options.Format.
	Logger *commonslog.Logger
}

// ParseLevel returns the level named by s: debug, info, warn or error, in any letter case.
func ParseLevel(s string) (slog.Level, error) {
	switch strings.ToLower(s) {
	case "debug":
		return slog.LevelDebug, nil
	case "info":
		return slog.LevelInfo, nil
	case "warn":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	}
	return 0, fmt.Errorf("unknown log level %q: want debug, info, warn or error", s)
}

// Setup builds a Redacting logger from opts with [commonslog.New], installs a [slog.Logger] over
// its handler as the [slog] default and returns it. One redactor, built from opts.Redaction, serves
// both layers: the handler redacts each record's message and attributes, and the writer redacts
// each line on its way to opts.Writer, read by its shape whatever opts.Format. Setup returns an
// error, and leaves the default untouched, when opts.Format is not [spec.FormatText] or
// [spec.FormatJSON].
func Setup(opts Options) (Result, error) {
	// A format with no commonslog counterpart maps to a value New rejects, so New is the one place
	// that refuses a format.
	format := commonslog.Format(-1)
	switch opts.Format {
	case spec.FormatText:
		format = commonslog.FormatText
	case spec.FormatJSON:
		format = commonslog.FormatJSON
	}

	logger, err := commonslog.New(commonslog.Options{
		Level:     opts.Level,
		Format:    format,
		Writer:    opts.Writer,
		Redaction: opts.Redaction,
	})
	if err != nil {
		return Result{}, err
	}
	// The default is a plain slog.Logger over the handler of a Logger built by New, which writes to
	// its own writer; a handler of commonslog.Default would write through the default it is
	// installed as, and recurse without end.
	slog.SetDefault(slog.New(logger.Handler()))
	return Result{Logger: logger}, nil
}
