package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"

	"go.vipengele.org/cli/core/internal/cobra"
	clilogging "go.vipengele.org/cli/core/logging"
	"go.vipengele.org/cli/spec"
	"go.vipengele.org/commons/logging"
	"go.vipengele.org/commons/redaction"
)

// WithLogging gives the App the flags --log-level and --log-format, which configure the
// process-wide logger the go.vipengele.org/cli/core/logging package builds. Both are declared on
// the root and inherited by every command, as [WithVerbose] describes, after the standard flags.
//
// --log-level names the minimum level of a record: debug, info, warn or error. --log-format names
// the format of the records, text or json, the spellings of [WithOutput], and is text when the
// command line does not set it.
//
// The logger redacts the HTTP credentials and the personal identity data of
// redaction.NewRedaction().HTTP().Identity() (see [redaction.Redaction]), and what [WithRedaction]
// adds. The records and the text written to the writer [LogWriterFrom] returns pass through the
// same redactor; env.Stderr itself is not redacted.
//
// Before every run function, after the configuration hook of [WithConfig] and ahead of every
// [WithPreRun] hook, a pre-run hook installs the logger with [clilogging.Setup], writing to the
// env.Stderr of the execution, and stores it in the context it hands on, where [LoggerFrom] reads
// it. The level is info, debug under -v, error under -q, and the one --log-level names when the
// command line sets it. --log-level set beside -v or -q, a --log-level other than debug, info,
// warn or error, in any letter case, and a --log-format other than text or json are usage errors:
// the hook writes the problem, naming the flag, and the execution returns [ExitUsage] without
// calling the run function.
//
// The hook installs a [slog.Logger] over the handler of that logger as the process-wide
// [slog.Default], so executions that overlap in one process, of one App or of two, share the one
// installed last, and a record written through the default may reach the env.Stderr of another
// execution. Code that needs the logger of its own execution reads it with [LoggerFrom].
//
// The App also needs [WithVerbose] and [WithQuiet]: without either, every execution returns
// [ExitError] after writing "<name>: invalid command tree" to env.Stderr, followed by a row naming
// the options it lacks, and calls no run function.
//
// Under a Host, [UseLogging] takes the place of this option. Without it the command gets the logger
// of the Host, and [App.Task] fails the run when that logger writes through the [slog] default.
func WithLogging() Option {
	return func(s *settings) { s.logging = true }
}

// WithRedaction adds the rules of r to the ones the logger of [WithLogging] redacts, such as a
// tool's token prefixes, its field names or another rule set, as [redaction.Redaction] describes.
// The rules of redaction.NewRedaction().HTTP().Identity() apply whether or not the option is given,
// and a tool adds to them and cannot remove from them. The option can be given more than once; the
// rules of every call apply, merged with [redaction.Redaction.With].
//
// The option needs [WithLogging]: without it, every execution returns [ExitError] after writing
// "<name>: invalid command tree" to env.Stderr, followed by a row naming the option it lacks, and
// calls no run function. The redaction covers the records of the logger and whatever a run function
// writes to the writer [LogWriterFrom] returns.
//
// Under a Host, the rules apply only to the logger of [UseLogging], and [App.Task] fails the run of
// an App that has the option without it.
func WithRedaction(r redaction.Redaction) Option {
	return func(s *settings) {
		s.redaction = s.redaction.With(r)
		s.redactionSet = true
	}
}

// loggingFlags holds the handles of the flags [WithLogging] declares for one execution. Both
// handles are nil when the App does not take the option.
type loggingFlags struct {
	// redaction is what the logger redacts: the default rules and the App's additions.
	redaction redaction.Redaction
	// writer holds the redacting writer the hook installs, for flush to find when the run ends.
	// It is nil when the App does not take the option.
	writer *writerSlot

	// level declares no default: the level a command line that does not set --log-level runs at
	// follows -v and -q, so a declared default would show in --help as a level that does not
	// apply, and "" reads unambiguously as not given beside [spec.FlagOf.IsSet].
	level  *spec.FlagOf[string]
	format *spec.FlagOf[string]
}

// writerSlot holds the [*redaction.Writer] of one execution. The hook stores it and flush
// reads it, both on the goroutine that runs the command.
type writerSlot struct {
	w *redaction.Writer
}

// newLoggingFlags returns the handles of the flags [WithLogging] declares, or none when s does
// not opt into it.
func newLoggingFlags(s settings) loggingFlags {
	if !s.logging {
		return loggingFlags{}
	}
	return loggingFlags{
		redaction: redaction.NewRedaction().HTTP().Identity().With(s.redaction),
		writer:    &writerSlot{},
		level: spec.StringFlag("log-level", "write log records at or above debug, info, warn or error",
			spec.Inherited()),
		format: spec.StringFlag("log-format", "write log records as text or json",
			spec.Default(spec.FormatText.String()), spec.Inherited()),
	}
}

// hook returns the pre-run hook of [WithLogging], which reads the level from f and from verbose
// and quiet, the -v and -q of the execution, or nil when the App does not take the option.
func (f loggingFlags) hook(verbose, quiet *spec.FlagOf[bool]) PreRunHook {
	if f.level == nil {
		return nil
	}
	return func(ctx context.Context, inv *spec.Invocation, cmd spec.CommandInfo) (context.Context, error) {
		// Setup fails only on a format other than text or json, which is a problem of the command
		// line like every one options reports, so both are one usage error.
		opts, err := f.options(inv, verbose, quiet)
		var result clilogging.Result
		if err == nil {
			result, err = clilogging.Setup(opts)
		}
		if err != nil {
			return ctx, &cobra.UsageError{Path: commandPath(cmd), Err: err}
		}
		f.writer.w = result.Logger.Writer()
		return context.WithValue(ctx, loggerKey{}, result.Logger), nil
	}
}

// flush ends the stream of the execution's redacting writer, which writes every byte it still holds
// after the last newline, the start of a marker a dropped token runs up to included, to the
// env.Stderr it wraps, or does nothing when the hook installed none. The run's end is the end of
// that stream, so it closes the writer, which leaves env.Stderr open. The App calls it on the
// goroutine of the run once the run function and every PostRun hook have returned, whatever the
// outcome, and never when [App.ExecuteArgs] returns: a run abandoned on a second interrupt goes on
// writing, and a flush in the middle of it would write held bytes that end inside a header name
// or a prefix as they stand, leaving the rest of the secret to arrive in a later line that matches
// nothing. The abandoned run's last line is flushed when that run ends, after ExecuteArgs has
// returned, and is lost when the process exits first. An error of the destination is dropped: the
// run is over and has nowhere to report it.
func (f loggingFlags) flush() {
	if f.writer == nil || f.writer.w == nil {
		return
	}
	_ = f.writer.w.Close()
}

// options returns the [clilogging.Options] the command line of inv selects, writing to the
// execution's env.Stderr, or the problem of a command line that sets a level twice or names a
// level or a format that does not exist.
func (f loggingFlags) options(inv *spec.Invocation, verbose, quiet *spec.FlagOf[bool]) (clilogging.Options, error) {
	opts := clilogging.Options{Level: slog.LevelInfo, Writer: inv.Env.Stderr, Redaction: f.redaction}
	switch {
	case f.level.IsSet(inv):
		if isSet(verbose, inv) {
			return opts, errors.New("--log-level and --verbose cannot be used together")
		}
		if isSet(quiet, inv) {
			return opts, errors.New("--log-level and --quiet cannot be used together")
		}
		value := f.level.Get(inv)
		level, err := clilogging.ParseLevel(value)
		if err != nil {
			return opts, fmt.Errorf("--log-level must be debug, info, warn or error, not %q", value)
		}
		opts.Level = level
	case isSet(verbose, inv):
		opts.Level = slog.LevelDebug
	case isSet(quiet, inv):
		opts.Level = slog.LevelError
	}
	switch value := f.format.Get(inv); value {
	case spec.FormatText.String():
		opts.Format = spec.FormatText
	case spec.FormatJSON.String():
		opts.Format = spec.FormatJSON
	default:
		return opts, fmt.Errorf("--log-format must be %s or %s, not %q", spec.FormatText, spec.FormatJSON, value)
	}
	return opts, nil
}

// loggerKey is the context key under which the hook of [WithLogging] stores the Redacting logger
// it builds.
type loggerKey struct{}

// hostedStderrKey is the context key under which [loggingFlags.hostedHook] stores the standard error
// of a command run by a Host, which the writers of [LogWriterFrom] write to.
type hostedStderrKey struct{}

// LoggerFrom returns the Redacting logger the hook of [WithLogging] built for the command that
// runs, whose handler the installed [slog.Default] writes through, from the context its run
// function, a later [PreRunHook] or a [PostRunHook] receives, and whether the context carries one.
// It reports false when the App has no [WithLogging].
//
// Under a Host ([App.Task]) it returns the logger of the Host, with or without WithLogging, which
// redacts what it was built to redact.
func LoggerFrom(ctx context.Context) (*logging.Logger, bool) {
	logger, ok := ctx.Value(loggerKey{}).(*logging.Logger)
	return logger, ok
}

// LogWriterFrom returns the redacting writer beneath the logger the hook of [WithLogging]
// built, its [logging.Logger.Writer], and whether the context carries one, from the same contexts
// as [LoggerFrom]. It
// reports false when the App has no [WithLogging], and under a Host, with or without that option,
// exactly when the logger of the Host has no such writer, as one of [logging.Default] or
// [logging.Wrap] has none. Text written to it, raw or subprocess output
// included, is redacted like the records of the logger, each line read as JSON or as plain text by
// its own shape whatever --log-format, and reaches the env.Stderr of the execution line by line.
// Without a Host the App ends the writer itself: it flushes what the writer still holds, a line
// without its newline, when the run ends, which for a run abandoned on a second interrupt is after
// the execution returns.
//
// Under a Host every call returns a writer of its own, for one stream: take one for the standard
// output and one for the standard error of a subprocess. It redacts by the rules of the logger of the
// Host and writes to the standard error of the command, wherever that logger writes. Call
// [redaction.Writer.Close] when the stream ends: the App closes no such writer, and a last line
// without its newline is lost if nobody does.
func LogWriterFrom(ctx context.Context) (*redaction.Writer, bool) {
	logger, ok := LoggerFrom(ctx)
	if !ok || logger.Writer() == nil {
		return nil, false
	}
	if stderr, ok := ctx.Value(hostedStderrKey{}).(io.Writer); ok {
		return logger.RedactingWriter(stderr), true
	}
	return logger.Writer(), true
}

// commandPath returns the path of cmd with the root's name left out, as a usage error of the
// command line names the command: "" for the root, "remote add" for a grandchild. Every name of
// a valid tree is a slug, so the first space of the joined path ends the root's name; a path of
// the root alone, or the empty path of a zero [spec.CommandInfo], has none and yields "".
func commandPath(cmd spec.CommandInfo) string {
	_, rest, _ := strings.Cut(cmd.String(), " ")
	return rest
}

// chainHooks returns a pre-run hook that calls the non-nil hooks of hs in order, each receiving
// the context the one before it returned, a nil one keeping the context it was given, and stops
// at the first error. It returns nil when every hook of hs is nil.
func chainHooks(hs ...PreRunHook) PreRunHook {
	var chain []PreRunHook
	for _, h := range hs {
		if h != nil {
			chain = append(chain, h)
		}
	}
	if len(chain) == 0 {
		return nil
	}
	return func(ctx context.Context, inv *spec.Invocation, cmd spec.CommandInfo) (context.Context, error) {
		for _, h := range chain {
			next, err := h(ctx, inv, cmd)
			if err != nil {
				return ctx, err
			}
			if next != nil {
				ctx = next
			}
		}
		return ctx, nil
	}
}

// list returns the flags the root declares for [WithLogging], in the order --log-level,
// --log-format.
func (f loggingFlags) list() []spec.Flag {
	if f.level == nil {
		return nil
	}
	return []spec.Flag{f.level, f.format}
}

// loggingProblem returns the problem of options s that hold [WithLogging] without both
// [WithVerbose] and [WithQuiet], or [WithRedaction] without [WithLogging], and nil for any other
// options. The two cannot apply together, as the first needs the logging the second lacks.
func loggingProblem(s settings) error {
	switch {
	case s.logging && (!s.verbose || !s.quiet):
		return errors.New("WithLogging requires WithVerbose and WithQuiet")
	case s.redactionSet && !s.logging:
		return errors.New("WithRedaction requires WithLogging")
	}
	return nil
}
