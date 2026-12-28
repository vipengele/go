package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sync/atomic"

	"go.vipengele.org/cli/core/internal/cobra"
	"go.vipengele.org/cli/core/internal/errrender"
	clilogging "go.vipengele.org/cli/core/logging"
	"go.vipengele.org/cli/spec"
	"go.vipengele.org/cli/spec/terminal"
	"go.vipengele.org/host"
)

// taskName is the name of the Task of an App. It is fixed, so that a handler may add a Service or a
// Group named after the tool.
const taskName = "command line"

// The states of the command of a Task, in [App.hostedCommand], whose zero value is a command that
// never began.
const (
	// commandBegan is a command that runs, or that ended without being cancelled.
	commandBegan int32 = iota + 1
	// commandCancelled is a command that the stop of its Host cancelled.
	commandCancelled
)

// Task returns the App as a Task of h, for h to run beside its other members (ADR-0065). Report
// prints what the run came to and gives the exit code:
//
//	func main() {
//		h, err := host.New(host.WithServiceName(identity.Name))
//		// ...
//		h.Add(app.Task(h))
//		os.Exit(app.Report(h.Run(context.Background())))
//	}
//
// The Task runs the command line of [host.Host.Args] as [App.Execute] does, with the variables of
// [host.Host.LookupEnv] and the standard streams and working directory of the process. A handler
// that serves adds its services to h and returns: h starts them once the Task has completed. The
// Task starts after, and stops before, every member that does not have [host.OrderLast] too.
//
// Task calls [host.UseSignals], and h alone handles signals. The first one cancels the context of
// the handler, which then has the grace period of h to return; the second ends Run at once.
//
// h starts the static root, so [WithInitialiser] does not apply: with one, Run fails before it
// starts anything, and [host.WithInitialiser] takes its place.
//
// The command logs through the logger of h, which [LoggerFrom] returns. The flags of [WithLogging]
// and the rules of [WithRedaction] apply to that logger only when [UseLogging] has h build it from
// them, so Run fails before it starts anything when the App has either option and UseLogging did not
// build the logger of h. A tool with a logger of its own, given to h with [host.WithLogger], omits
// WithLogging and gives that logger its own Redaction.
//
// The error of a command is written to standard error as the command ends. The Task then exits with
// an error that holds its exit code alone and unwraps to nothing. A command that the stop of h
// cancelled and that returns [context.Canceled] is written nowhere: the Task exits with that error,
// which h takes as a clean stop, and Report gives [ExitInterrupted].
//
// Report reads the outcome of the command of the latest call of Task.
func (a *App) Task(h *host.Host) host.Task {
	host.UseSignals(h)
	if len(a.settings.initialisers) > 0 {
		h.Configure(func(*host.Host) error {
			return errors.New("cli: WithInitialiser has no effect under a Host: use host.WithInitialiser")
		})
	}
	if a.settings.logging || a.settings.redactionSet {
		// The logging step, which UseLogging sets before or after this call, runs ahead of this one.
		// Without WithRedaction, a WithLogging that lacks its companions is left to the command,
		// which reports the invalid tree. With it, no member starts on a logger without its rules.
		h.Configure(func(h *host.Host) error {
			logger := h.Logger()
			built := a.hostedLogs != nil && a.hostedLogs == logger.Writer()
			if built || !a.settings.redactionSet && loggingProblem(a.settings) != nil {
				return nil
			}
			return errors.New("cli: WithLogging and WithRedaction do not configure the logger of the Host: use cli.UseLogging")
		})
	}
	command := new(atomic.Int32)
	a.hostedCommand = command
	return host.NewTask(taskName, func(ctx context.Context) error {
		command.Store(commandBegan)
		env, err := a.hostedEnv(h)
		if err != nil {
			errrender.Render(a.hostedStderr(), a.identity.Name, err, nil)
			return &commandExit{code: ExitError}
		}
		switch code := a.run(ctx, env, h.Args(), h); code {
		case ExitOK:
			return nil
		case ExitInterrupted:
			// A run gives this code only once ctx is done, which is when h has called Stop: it
			// takes context.Canceled as that stop, not as a failure.
			command.Store(commandCancelled)
			return context.Canceled
		default:
			return &commandExit{code: code}
		}
	}, host.WithOrder(host.OrderLast))
}

// Report returns the exit code for err, what [host.Host.Run] returned for a Host that runs the Task
// of the App, and writes to standard error what no command has written. The exit code is, first
// match wins:
//
//   - [ExitInterrupted], written nowhere, for nil when the command never began, as when a signal
//     or the cancellation of the context of Run stops h while it is starting, or when a stop of h
//     cancelled the command;
//   - [ExitOK] for any other nil, and for nil when Task was never called;
//   - [ExitInterrupted], written nowhere, for [host.ErrInterrupted];
//   - the code the command ended with, when it is neither [ExitOK] nor [ExitInterrupted]. A
//     cancelled command beside another failure has no code of its own: it was cancelled because of
//     that failure, or the stop an interrupt began went wrong;
//   - [ExitError] when a member panicked;
//   - the code [App.ExecuteArgs] gives an error of a command, for the errors of the other members.
//
// Those errors are written as ExecuteArgs writes one, without the ones that carry a
// [spec.ReportedError]. The stack of every [host.PanicError] in err follows them.
func (a *App) Report(err error) int {
	if err == nil {
		if c := a.hostedCommand; c != nil && c.Load() != commandBegan {
			return ExitInterrupted
		}
		return ExitOK
	}
	if errors.Is(err, host.ErrInterrupted) {
		return ExitInterrupted
	}
	failures, _ := prune(err, isA[*commandExit])
	unwritten, _ := prune(failures, isA[*spec.ReportedError])
	errrender.Render(a.hostedStderr(), a.identity.Name, unwritten, a.settings.errorRenderers)
	writeStacks(a.hostedStderr(), failures)

	var exit *commandExit
	if errors.As(err, &exit) {
		return exit.code
	}
	if panicked := (*host.PanicError)(nil); errors.As(failures, &panicked) {
		return ExitError
	}
	return exitCode(failures, a.settings.exitMatchers)
}

// commandExit is the exit of a Task whose command ended with a code other than [ExitOK] and
// [ExitInterrupted] and has written its error. It does not unwrap to that error: a Host drops an
// exit whose every leaf is [context.Canceled] or [host.ErrStop], and the exit code with it.
type commandExit struct{ code int }

func (e *commandExit) Error() string { return fmt.Sprintf("exit code %d", e.code) }

// prune returns err without the errors of its tree that drop reports, nil when nothing else is left,
// and whether it dropped any. A layer around a dropped error goes with it, as it only says where that
// error came from. A [host.PanicError] is kept whole, whatever the panic value.
func prune(err error, drop func(error) bool) (kept error, dropped bool) {
	if err == nil {
		return nil, false
	}
	if drop(err) {
		return nil, true
	}
	switch e := err.(type) {
	case *host.PanicError:
	case interface{ Unwrap() error }:
		if child, dropped := prune(e.Unwrap(), drop); dropped {
			return child, true
		}
	case interface{ Unwrap() []error }:
		var children []error
		for _, child := range e.Unwrap() {
			child, d := prune(child, drop)
			children = append(children, child)
			dropped = dropped || d
		}
		if dropped {
			return errors.Join(children...), true
		}
	}
	return err, false
}

// writeStacks writes to w the stack of every [host.PanicError] in the tree of err.
func writeStacks(w io.Writer, err error) {
	if panicked, ok := err.(*host.PanicError); ok {
		_, _ = w.Write(panicked.Stack)
	}
	switch e := err.(type) {
	case interface{ Unwrap() error }:
		writeStacks(w, e.Unwrap())
	case interface{ Unwrap() []error }:
		for _, child := range e.Unwrap() {
			writeStacks(w, child)
		}
	}
}

// isA reports whether err itself, and not an error it wraps, is an E.
func isA[E error](err error) bool {
	_, ok := err.(E)
	return ok
}

// hostedEnv returns the environment of a command run by h. Its Interrupts are nil, so that h is the
// only one to handle signals.
func (a *App) hostedEnv(h *host.Host) (*spec.Env, error) {
	env := a.settings.hostedEnv
	if env == nil {
		var err error
		if env, err = processEnv(); err != nil {
			return nil, err
		}
	}
	hosted := *env
	hosted.LookupEnv = h.LookupEnv
	hosted.Interrupts = nil
	return &hosted, nil
}

// hostedStderr returns the standard error of a command run by a Host.
func (a *App) hostedStderr() io.Writer {
	if a.settings.hostedEnv != nil {
		return a.settings.hostedEnv.Stderr
	}
	return os.Stderr
}

// parsedLine is a command line that names a command with a run function and that the tree and the
// flags of [WithLogging] accept.
type parsedLine struct {
	inv      *spec.Invocation
	cmd      spec.CommandInfo
	logFlags loggingFlags
	// logOptions is what logFlags select, and zero when the App does not take [WithLogging].
	logOptions     clilogging.Options
	verbose, quiet *spec.FlagOf[bool]
}

// errParsed stops a dry run ahead of the run function.
var errParsed = errors.New("cli: command line parsed")

// dryRun parses the command line of h without running any run function or hook, and writes nothing.
// It reports false for a command line that runs no command, such as --help or a usage error, for an
// invalid tree, and for a completion request, which would call the completion functions of the
// commands a second time.
func (a *App) dryRun(h *host.Host) (parsedLine, bool) {
	var parsed parsedLine
	args := h.Args()
	if len(args) > 0 && (args[0] == "__complete" || args[0] == "__completeNoDesc") {
		return parsed, false
	}
	if errors.Join(loggingProblem(a.settings), configProblem(a.settings), pathsProblem(a.settings)) != nil {
		return parsed, false
	}
	hosted, err := a.hostedEnv(h)
	if err != nil {
		return parsed, false
	}
	env := hosted.Resolved()
	env.Stdin, env.Stdout, env.Stderr = bytes.NewReader(nil), io.Discard, io.Discard
	env.Terminal = terminal.Detect(env.Stdin, env.Stdout, env.Stderr)

	flags := newStandardFlags(a.settings)
	logFlags := newLoggingFlags(a.settings)
	var group *spec.Command
	if a.settings.config != nil {
		group = a.configFor(env.LookupEnv).group
	}
	root := a.root(flags, logFlags, group)
	if root.Validate() != nil {
		return parsed, false
	}
	cfg := cobra.Config{
		Output:     outputResolver{identity: &a.identity, flags: flags}.resolve,
		Completion: a.settings.completion,
		PreRun: []func(context.Context, *spec.Invocation, spec.CommandInfo) (context.Context, error){func(ctx context.Context, inv *spec.Invocation, cmd spec.CommandInfo) (context.Context, error) {
			var opts clilogging.Options
			if logFlags.level != nil {
				var err error
				if opts, err = logFlags.options(inv, flags.verbose, flags.quiet); err != nil {
					return ctx, errParsed
				}
			}
			parsed = parsedLine{
				inv: inv, cmd: cmd, logFlags: logFlags, logOptions: opts,
				verbose: flags.verbose, quiet: flags.quiet,
			}
			return ctx, errParsed
		}},
	}
	if completionAliasError(root, cfg) != nil {
		return parsed, false
	}
	// The error is errParsed, or what the run of the command line reports.
	//nolint:forbidigo // the dry run calls nothing that reads its context
	_ = cobra.Run(context.Background(), env, root, args, cfg)
	return parsed, parsed.inv != nil
}

// hostedHook returns the pre-run hook of a command run by h, which stores the logger of h in the
// context, where [LoggerFrom] reads it, and refuses the values of the flags of [WithLogging] that
// [loggingFlags.hook] refuses. It installs no logger and leaves the writer slot empty, as the App
// never closes the writer of the Host's logger.
func (f loggingFlags) hostedHook(h *host.Host, verbose, quiet *spec.FlagOf[bool]) PreRunHook {
	return func(ctx context.Context, inv *spec.Invocation, cmd spec.CommandInfo) (context.Context, error) {
		if f.level != nil {
			if _, err := f.options(inv, verbose, quiet); err != nil {
				return ctx, &cobra.UsageError{Path: commandPath(cmd), Err: err}
			}
		}
		return context.WithValue(ctx, loggerKey{}, h.Logger()), nil
	}
}
