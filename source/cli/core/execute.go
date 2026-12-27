package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"runtime/debug"
	"slices"
	"syscall"

	"go.vipengele.org/cli/core/internal/cobra"
	"go.vipengele.org/cli/core/internal/errrender"
	"go.vipengele.org/cli/core/internal/interrupt"
	"go.vipengele.org/cli/spec"
	"go.vipengele.org/cli/spec/terminal"
	"go.vipengele.org/commons/execctx"
)

// The exit codes [Execute] and [ExecuteArgs] return.
const (
	// ExitOK is the exit code of a run function that returns nil, and of --help.
	ExitOK = 0
	// ExitError is the exit code of a run function that returns an error, and of a tree that
	// [spec.Command.Validate] rejects.
	ExitError = 1
	// ExitUsage is the exit code of a command line the tree does not accept: an unknown flag, a
	// flag value that does not parse, an unknown subcommand, or a number of positional arguments
	// the command's [spec.ArgPolicy] rejects. It is also the exit code of a [spec.UsageError] a
	// run function or a hook returns, for a command line that cannot proceed without input the
	// user cannot give interactively, and of a [spec.Coded] error of code 2 that the run function
	// or a pre-run hook of a command annotated [spec.ExitsTwo] returns. No other command, and no
	// option, can give it to an error.
	ExitUsage = 2
)

// Execute runs root with the arguments of the process, os.Args[1:], against the environment of
// the process: its standard streams, working directory and environment variables. It returns
// the exit code, which a tool's main passes to os.Exit:
//
//	func main() {
//		os.Exit(cli.Execute(newRoot()))
//	}
//
// It behaves as [ExecuteArgs] does, with SIGINT and SIGTERM as the values of
// [spec.Env.Interrupts]: the first cancels the run's context and the second returns
// [ExitInterrupted]. Both signals are ignored while "config edit" has an editor open, as
// [ExecuteArgs] describes.
//
// It starts the static root of the process with [execctx.Start], named by root's Name, and the
// command's unit of work is a child of it, so main calls neither [execctx.Start] nor Execute a
// second time. It returns [ExitError] after writing the error, as [ExecuteArgs] writes one, to
// os.Stderr when the working directory cannot be determined or the static root cannot be started.
func Execute(root *spec.Command) int {
	return executeProcess(name(root), nil, func(ctx context.Context, env *spec.Env, args []string) int {
		return executeArgs(ctx, env, root, args, cobra.Config{Output: outputResolver{}.resolve})
	})
}

// executeProcess starts the static root of the process, named tool, with initialisers, calls run
// with a context holding that root and the environment and the arguments of the process, and
// returns its exit code. It returns [ExitError] without calling run after writing the error, with
// tool as its prefix and no renderers, to os.Stderr when the working directory cannot be
// determined or the root cannot be started: the failure precedes the run, so no option's renderer
// or exit code applies to it.
//
// The root holds no Correlation ID, so run starts a unit of work under it for the command.
//
// A signal received while the initialisers run ends the process, as nothing could cancel them.
// While run runs, SIGINT and SIGTERM reach it as values of env.Interrupts instead of ending the
// process; once executeProcess returns, they have their default effect again.
func executeProcess(tool string, initialisers []func(context.Context) error,
	run func(ctx context.Context, env *spec.Env, args []string) int,
) int {
	env, err := processEnv()
	if err != nil {
		errrender.Render(os.Stderr, tool, err, nil)
		return ExitError
	}
	ctx, err := startRoot(tool, initialisers)
	if err != nil {
		errrender.Render(os.Stderr, tool, err, nil)
		return ExitError
	}
	interrupts, stop := notifyInterrupts()
	defer stop()
	env.Interrupts = interrupts
	return run(ctx, env, os.Args[1:])
}

// startRoot starts the static root of the process with service as its service name, running
// initialisers in order until one fails, and returns a context holding it.
func startRoot(service string, initialisers []func(context.Context) error) (context.Context, error) {
	var root context.Context
	err := execctx.Start(func(ctx context.Context) error {
		root = ctx
		for _, initialise := range initialisers {
			if err := initialise(ctx); err != nil {
				return err
			}
		}
		return nil
	}, execctx.WithServiceName(service))
	return root, err
}

// notifyInterrupts registers for SIGINT and SIGTERM and starts the goroutine that forwards each
// of them as a value of interrupts. stop unregisters, asks the goroutine to exit and waits until
// it has. The goroutine never blocks the delivery of a signal: os/signal drops a signal its
// channel has no room for rather than wait, and every send to interrupts also watches for stop.
// interrupts holds two values, the most a run reacts to, so two signals in quick succession
// both reach it.
func notifyInterrupts() (interrupts <-chan struct{}, stop func()) {
	sigs := make(chan os.Signal, 2)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	interruptc := make(chan struct{}, 2)
	done := make(chan struct{})
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		for {
			select {
			case <-sigs:
				select {
				case interruptc <- struct{}{}:
				case <-done:
					return
				}
			case <-done:
				return
			}
		}
	}()
	return interruptc, func() {
		signal.Stop(sigs)
		close(done)
		<-exited
	}
}

// processEnv returns the environment of the process.
func processEnv() (*spec.Env, error) {
	wd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	return &spec.Env{
		Stdin:     os.Stdin,
		Stdout:    os.Stdout,
		Stderr:    os.Stderr,
		WorkDir:   wd,
		LookupEnv: os.LookupEnv,
	}, nil
}

// ExecuteArgs runs root with args against env, and returns the exit code. It touches no part of
// the process that env does not give it: a nil env, or a nil field of env, holds the inert
// default [spec.Env.Resolved] gives it, and a nil args is no arguments. It registers no signal
// handler of its own.
//
// Every run function and hook receives a context cancelled when ExecuteArgs returns, holding
// the node of the execution's own unit of work, with a new Correlation ID and root's Name as its
// service name, unless a pre-run hook returns a context holding another node, which what follows
// then reads. ExecuteArgs neither starts nor reads the static root of [execctx], so that node has
// no parent. The first value env.Interrupts delivers cancels the context and does nothing else: the
// run goes on, and what it returns decides the exit code as it does without an interrupt, except that
// [context.Canceled] then returns [ExitInterrupted] and is written nowhere. A run that returns nil
// returns [ExitOK], and any other error is written and keeps its code. The second value returns
// [ExitInterrupted] at once, without waiting for the run: the abandoned run goes on in the
// background until its run function returns, and may still call its PostRun hooks and write to
// env's streams, though ExecuteArgs writes nothing more for it. While "config edit" has the editor
// of $VISUAL or $EDITOR open, the values are taken and ignored, and count as neither the first nor
// the second. A nil env.Interrupts watches nothing and starts no goroutine.
//
// A panic in a run function or a hook propagates to the caller of ExecuteArgs with the same
// value, whether env.Interrupts is nil or not, after ExecuteArgs has stopped watching
// env.Interrupts. With a non-nil env.Interrupts the run has a goroutine of its own, which the trace
// of that panic does not show, so ExecuteArgs first writes the stack the run panicked with to
// env.Stderr. The panic of a run abandoned on a second interrupt is recovered and dropped, and its
// stack written nowhere: nothing waits for that run any more.
//
// It checks root with [spec.Command.Validate] on every call, and returns [ExitError] after
// writing "<name>: invalid command tree" to env.Stderr, followed by one row per problem found,
// when the tree is invalid. It then selects the command args name and calls its run function.
// --help, on any command, writes the command's help to env.Stdout and returns [ExitOK]. A command
// with subcommands and no Run, given no positional argument, does the same. There is no help or
// completion subcommand: "completion" is an unknown command, as it is in an [App] without
// [WithCompletion]. The hidden request a completion script sends is answered, and runs no hook.
//
// Every error is written to env.Stderr as a tree, unless it carries a [spec.ReportedError]: the
// run function has then shown it already, and nothing is written. The tree's first line is
// "<name>: " and the text of the error's outermost layer, where name is root's Name, or that text
// alone when the name is empty. Each further layer of a wrapped error is a row marked "→"
// indented under the first, and each error of an [errors.Join] a row marked "•" indented under
// the layer it is joined beneath, itself printed as a tree:
//
//	tool: load config
//	  → validate tool.yaml
//	    • name: required
//	    • port: out of range
//
// A layer is the text an error adds before ": " and the message of the error it wraps; an error
// whose message does not end that way prints whole, with nothing beneath it. An error that
// neither wraps nor joins, a usage error and a [spec.UsageError], print on the first line alone,
// as "<name>: <error>". An [App] can render an error of its own type in its own way with
// [WithErrorRenderer]. The exit code of an error is, first match wins:
//   - [ExitInterrupted], written nowhere, when an interrupt cancelled the run's context and the
//     error is [context.Canceled], itself or wrapped, joined with no other error;
//   - the code of a [spec.CodedError] the error carries, when it is 1 or 3 through 125; a code
//     outside that range is ignored, except 2 on a command annotated [spec.ExitsTwo], which that
//     annotation describes;
//   - [ExitUsage] for a command line the tree does not accept, and for an error that carries a
//     [spec.UsageError];
//   - [ExitError] otherwise.
//
// A nil env.Terminal is filled with [terminal.Detect] of the resolved env's Stdin, Stdout and
// Stderr, so [spec.Env.IsTerminal] answers for a real file instead of panicking; a non-nil
// env.Terminal is used as is. The Terminal is set on the resolved copy, and env is not modified.
//
// Every run function receives a [spec.Invocation] whose Output decides colour for [spec.Stdout]
// and [spec.Stderr] separately, each as [spec.ColorAllowed] decides it from env with no
// --no-color flag and no identity, so no prefixed NO_COLOR variable is read.
//
// One tree may be run any number of times, concurrently: each call parses its own flag values.
func ExecuteArgs(env *spec.Env, root *spec.Command, args []string) int {
	//nolint:forbidigo // ExecuteArgs is an entry point: it starts the execution context
	return executeArgs(context.Background(), env, root, args, cobra.Config{Output: outputResolver{}.resolve})
}

// executeArgs is [ExecuteArgs] with the run's context derived from ctx and the adapter configured
// by cfg.
func executeArgs(ctx context.Context, env *spec.Env, root *spec.Command, args []string, cfg cobra.Config) int {
	return executeArgsCtx(ctx, env, root, args, cfg, nil)
}

// executeArgsCtx is [ExecuteArgs] with the adapter configured by cfg, every run function
// receiving the run's context, derived from ctx, which the first value of env.Interrupts
// that [interrupt.Hold] does not hold cancels, the matchers of registry giving exit codes to errors, and renderers offered each error
// of the tree it writes, in order. The exit code of an error is, first match wins:
//  1. [ExitInterrupted], written nowhere, when the run's context is done, because ctx is done or
//     an interrupt cancelled it, and the error is [context.Canceled], by the rule of
//     [isCancellation]. A run function that cancels or times out a context of its own while the
//     run's context is not done is not interrupted;
//  2. the code of a [spec.CodedError] the error carries, when [registrableExitCode] accepts it,
//     and [ExitUsage] for a [*cobra.ExitTwoError]: the error of a command annotated
//     [spec.ExitsTwo], from its run function or a PreRun, whose first [spec.CodedError] has code 2;
//  3. the code of the first matcher of registry that matches the error;
//  4. [ExitUsage] for a [*cobra.UsageError], and for a [spec.UsageError] the error carries;
//  5. [ExitError].
//
// A [spec.UsageError] ranks as a [*cobra.UsageError] does: a [spec.CodedError] that carries it, or
// a matcher of registry that matches it, decides its code first, as for any other error.
// Outside rule 1, the error is written to env.Stderr by [errrender.Render] unless it carries a
// [spec.ReportedError], which changes no exit code. The invalid-tree error is written whatever it
// carries. An error a PostRun returns after the run function succeeds reaches rules 2 to 4 as a
// [*cobra.HookError], which unwraps to nothing, so its code is [ExitError], interrupted or not.
func executeArgsCtx(ctx context.Context, env *spec.Env, root *spec.Command, args []string,
	cfg cobra.Config, registry exitMatchers, renderers ...errrender.Renderer,
) int {
	return executeArgsEnded(ctx, env, root, args, cfg, nil, registry, renderers...)
}

// completionAliasError reports a child of root that carries the alias "completion" while cfg
// gives the root cobra's completion command, which that alias would shadow. A child named
// "completion" is not reported: it replaces cobra's command.
func completionAliasError(root *spec.Command, cfg cobra.Config) error {
	if !cfg.Completion || root == nil {
		return nil
	}
	var errs []error
	for _, c := range root.Commands {
		if c != nil && slices.Contains(c.Aliases, "completion") {
			errs = append(errs, fmt.Errorf("command %q: alias %q collides with the completion command", c.Name, "completion"))
		}
	}
	return errors.Join(errs...)
}

// executeArgsEnded is [executeArgsCtx] that calls ended, when it is not nil, on the goroutine
// that runs the command, once the run is over: after cobra.Run returns or while its panic
// unwinds, and before the outcome is reported. A run abandoned on a second interrupt calls it
// when that run ends, after executeArgsEnded has returned, so ended never runs while the run can
// still write. It is not called when the tree is invalid, as no run starts.
func executeArgsEnded(ctx context.Context, env *spec.Env, root *spec.Command, args []string,
	cfg cobra.Config, ended func(), registry exitMatchers, renderers ...errrender.Renderer,
) int {
	env = env.Resolved()
	if env.Terminal == nil {
		env.Terminal = terminal.Detect(env.Stdin, env.Stdout, env.Stderr)
	}
	if err := errors.Join(root.Validate(), completionAliasError(root, cfg)); err != nil {
		errrender.Render(env.Stderr, name(root), fmt.Errorf("invalid command tree: %w", err), renderers)
		return ExitError
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	if env.Interrupts == nil {
		return report(runCtx, env, root, runThenEnd(runCtx, env, root, args, cfg, ended), registry, renderers)
	}

	second, hold, stop := watchInterrupts(env.Interrupts, cancel)
	runCtx = interrupt.With(runCtx, hold)
	done := make(chan outcome, 1)
	go func() {
		defer func() {
			if v := recover(); v != nil {
				done <- outcome{panicked: true, value: v, stack: debug.Stack()}
			}
		}()
		done <- outcome{err: runThenEnd(runCtx, env, root, args, cfg, ended)}
	}()
	select {
	case out := <-done:
		stop()
		if out.panicked {
			_, _ = fmt.Fprintf(env.Stderr, "cli: the command panicked with this stack:\n%s\n", out.stack)
			panic(out.value)
		}
		return report(runCtx, env, root, out.err, registry, renderers)
	case <-second:
		return ExitInterrupted
	}
}

// runThenEnd returns what cobra.Run returns, calling ended, when it is not nil, once cobra.Run
// has returned or panicked. cobra.Run runs in a unit of work of its own
// ([execctx.ExecuteUnitOfWork]): a child of the node ctx holds, if any, with a new Correlation ID
// and the root command's name as its service name (when it is not a valid service name, the one of
// the node ctx holds). The static root holds no Correlation ID, so a plain child of it would leave
// the command's records and calls without one. The node closes when cobra.Run returns or panics,
// before ended is called; a run abandoned on a second interrupt closes it when that run ends.
func runThenEnd(ctx context.Context, env *spec.Env, root *spec.Command, args []string,
	cfg cobra.Config, ended func(),
) error {
	if ended != nil {
		defer ended()
	}
	return execctx.ExecuteUnitOfWork(ctx, func(ctx context.Context) error {
		return cobra.Run(ctx, env, root, args, cfg)
	}, execctx.WithServiceName(name(root)))
}

// outcome is how a run on its own goroutine ended: it returned err, or it panicked with value on
// stack.
type outcome struct {
	err      error
	panicked bool
	value    any
	stack    []byte
}

// report writes err to env.Stderr and returns its exit code by the rules of [executeArgsCtx],
// runCtx being the run's context. Rule 1 reads runCtx rather than the context executeArgsCtx was
// given, so a run an interrupt cancelled is interrupted as one whose parent context is done is.
func report(runCtx context.Context, env *spec.Env, root *spec.Command, err error,
	registry exitMatchers, renderers []errrender.Renderer,
) int {
	if err == nil {
		return ExitOK
	}
	if runCtx.Err() != nil && isCancellation(err) {
		return ExitInterrupted
	}
	var reported *spec.ReportedError
	if !errors.As(err, &reported) {
		errrender.Render(env.Stderr, name(root), err, renderers)
	}
	return exitCode(err, registry)
}

// isCancellation reports whether every leaf of err, which may be joined, is [context.Canceled]. An
// error that joins nothing is a leaf together with what it wraps, so the Is method of any of them
// counts.
func isCancellation(err error) bool {
	for e := err; e != nil; e = errors.Unwrap(e) {
		if joined, ok := e.(interface{ Unwrap() []error }); ok {
			errs := joined.Unwrap()
			return len(errs) > 0 && !slices.ContainsFunc(errs, func(err error) bool { return !isCancellation(err) })
		}
	}
	return errors.Is(err, context.Canceled)
}

// exitCode returns the exit code of err, which is not an interruption, by rules 2 to 5 of
// [executeArgsCtx].
func exitCode(err error, registry exitMatchers) int {
	var coded *spec.CodedError
	if errors.As(err, &coded) && registrableExitCode(coded.Code()) {
		return coded.Code()
	}
	var two *cobra.ExitTwoError
	if errors.As(err, &two) {
		return ExitUsage
	}
	if code, ok := registry.code(err); ok {
		return code
	}
	var usage *cobra.UsageError
	if errors.As(err, &usage) {
		return ExitUsage
	}
	var runUsage *spec.UsageError
	if errors.As(err, &runUsage) {
		return ExitUsage
	}
	return ExitError
}

// watchInterrupts starts the goroutine that watches interrupts for one run. It calls cancel on
// the first value and closes second on the next one, then exits. stop asks it to exit and waits
// until it has, so every cancel it makes happens before stop returns. stop is called at most
// once. A closed interrupts delivers no more values.
//
// Between hold and the release it returns, the goroutine takes each value and ignores it. The
// goroutine itself starts and ends a hold, in turn with the values, so a value it has taken is
// settled before hold or release returns. Once the goroutine has exited, both do nothing.
func watchInterrupts(interrupts <-chan struct{}, cancel context.CancelFunc) (
	second <-chan struct{}, hold func() (release func()), stop func(),
) {
	secondc := make(chan struct{})
	holdc := make(chan bool)
	stopc := make(chan struct{})
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		seen, held := false, false
		for {
			select {
			case held = <-holdc:
			case _, ok := <-interrupts:
				if !ok {
					interrupts = nil
					continue
				}
				if held {
					continue
				}
				if seen {
					close(secondc)
					return
				}
				seen = true
				cancel()
			case <-stopc:
				return
			}
		}
	}()
	set := func(held bool) {
		select {
		case holdc <- held:
		case <-exited:
		}
	}
	hold = func() func() {
		set(true)
		return func() { set(false) }
	}
	return secondc, hold, func() {
		close(stopc)
		<-exited
	}
}

// name returns root's name, and "" for a nil root.
func name(root *spec.Command) string {
	if root == nil {
		return ""
	}
	return root.Name
}
