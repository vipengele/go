package cli

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"

	"go.vipengele.org/cli/core/buildinfo"
	"go.vipengele.org/cli/core/command/version"
	"go.vipengele.org/cli/core/internal/cobra"
	"go.vipengele.org/cli/core/internal/errrender"
	"go.vipengele.org/cli/spec"
	"go.vipengele.org/cli/spec/paths"
	"go.vipengele.org/commons/redaction"
	"go.vipengele.org/host"
)

// App is the shell of one tool: its [spec.Identity] and the commands it runs. A tool builds one
// in its main with [New] and the [Option]s it wants, adds its commands with [App.Add] and runs
// them with [App.Execute]:
//
//	func main() {
//		app := cli.New(identity, cli.WithJSON())
//		app.Add(newGreet())
//		os.Exit(app.Execute())
//	}
//
// The App owns the "version" command, which prints its build information as the version
// package describes: every root it runs holds it after the added commands, so every tool
// answers "version --json". A tool does not add a command named "version"; one it adds makes
// the tree invalid. Under [WithConfig] it owns the "config" group as well, and under
// [WithCompletion] the "completion" command, as those options describe.
//
// Every execution assembles its own root command, named by the identity's Name and holding the
// added commands as its subcommands, and leaves the added commands as they are, so a built App
// may run any number of times with [App.ExecuteArgs], concurrently, with the process-wide logger of [WithLogging] shared
// as that option describes. Adding a command while the App runs is not safe.
type App struct {
	identity spec.Identity
	settings settings
	commands []*spec.Command
	// hostedConfig is what [UseConfiguration] set up, and nil without it.
	hostedConfig *hostedConfiguration
	// hostedCommand is how far the command of the latest [App.Task] got, and nil before Task is
	// called. It is atomic, as a run a Host abandons may still write it while [App.Report] reads it.
	hostedCommand *atomic.Int32
	// hostedLogs is the redacting writer of the logger [UseLogging] built, and nil until it has
	// built one.
	hostedLogs *redaction.Writer
}

// settings holds what the [Option]s given to [New] set.
type settings struct {
	// verbose, quiet, noColor, json and output opt the App into the standard flag of the same
	// name. json and output exclude each other.
	verbose bool
	quiet   bool
	noColor bool
	json    bool
	output  bool
	// logging opts the App into the flags of [WithLogging], which needs verbose and quiet.
	logging bool
	// redaction holds the rules every [WithRedaction] adds to the default of [WithLogging], and
	// redactionSet reports that the option was given at all, which needs
	// logging. Nothing changes them after [New], so concurrent executions share them.
	redaction    redaction.Redaction
	redactionSet bool
	// preRun and postRun are the hooks [WithPreRun] and [WithPostRun] add, in the order they
	// were added. Nothing changes them after [New], so concurrent executions share them.
	preRun  []PreRunHook
	postRun []PostRunHook
	// initialisers are the functions [WithInitialiser] adds, in the order they were added.
	initialisers []func(context.Context) error
	// buildInfo is what the "version" command prints: the Info [WithBuildInfo] gives, or
	// [buildinfo.Read] when no option gives one.
	buildInfo *buildinfo.Info
	// exitMatchers are the matchers [WithExitCode] and [WithExitCodeAs] add, in the order they
	// were added. Nothing changes them after [New], so concurrent executions share them.
	exitMatchers exitMatchers
	// errorRenderers are the renderers [WithErrorRenderer] adds, in the order they were added.
	// Nothing changes them after [New], so concurrent executions share them.
	errorRenderers []errrender.Renderer
	// config binds the configuration [WithConfig] gives to each execution, and is nil without
	// that option.
	config configurer
	// configOverlay is the overlay the last [WithConfigOverlay] gives, and is nil without that
	// option.
	configOverlay *configOverlay
	// completion gives every root the "completion" command of [WithCompletion].
	completion bool
	// pathsLayout is the layout [WithPathsLayout] gives every directory the App resolves, and
	// [paths.LayoutDefault] without that option.
	pathsLayout paths.Layout
	// goos and userHomeDir are the target operating system and the home directory lookup every
	// directory the App resolves is resolved for: "" and nil mean the running system's, as
	// [paths.Options] reads them. Only the package's tests set them.
	goos        string
	userHomeDir func() (string, error)
	// hostedEnv is the streams and the working directory of a command run by a Host, and nil means
	// those of the process. Only the package's tests set it.
	hostedEnv *spec.Env
}

// pathsOptions returns the [paths.Options] of every directory the App resolves, against lookup,
// the environment of the execution.
func (s settings) pathsOptions(lookup func(string) (string, bool)) paths.Options {
	return paths.Options{Layout: s.pathsLayout, GOOS: s.goos, LookupEnv: lookup, UserHomeDir: s.userHomeDir}
}

// Option configures an [App] when [New] builds it.
type Option func(*settings)

// New returns an App for the tool identity names, configured by opts in order. It checks
// the options alone, not the commands: the root command and the commands under it are checked on
// every execution. It panics when opts register an exit code [WithExitCode] refuses, or hold both
// [WithJSON] and [WithOutput], in either order. It reads the build information of the running
// binary with [buildinfo.Read] unless [WithBuildInfo] gives it.
func New(identity spec.Identity, opts ...Option) *App {
	a := &App{identity: identity}
	for _, opt := range opts {
		opt(&a.settings)
	}
	if a.settings.json && a.settings.output {
		panic("cli: WithJSON and WithOutput cannot be used together: an App takes one of --json and --output")
	}
	if a.settings.buildInfo == nil {
		info := buildinfo.Read()
		a.settings.buildInfo = &info
	}
	return a
}

// WithBuildInfo makes the App's "version" command print info instead of the build information
// [buildinfo.Read] reports for the running binary.
func WithBuildInfo(info buildinfo.Info) Option {
	return func(s *settings) { s.buildInfo = &info }
}

// WithInitialiser adds fn to the initialisers [App.Execute] runs, in the order they were added, as
// it starts the static root of the process ([go.vipengele.org/commons/execctx.Start]). fn receives a context holding that
// root, so a property it sets with [go.vipengele.org/commons/execctx.Key.Set] is read by every command and by every runner
// of a daemon a command runs; the root's properties are frozen once the last initialiser returns.
//
// The initialisers run before the command line is parsed and before the App's configuration is
// checked, so --help, a completion request and an App with an invalid command tree run them too,
// and SIGINT and SIGTERM end the process while they run. The first error stops them:
// App.Execute writes it with no [WithErrorRenderer] renderer, runs no command and returns
// [ExitError], whatever code the error carries. [App.ExecuteArgs] starts no root and runs no
// initialiser. A nil fn is ignored.
func WithInitialiser(fn func(context.Context) error) Option {
	return func(s *settings) {
		if fn != nil {
			s.initialisers = append(s.initialisers, fn)
		}
	}
}

// WithCompletion gives the App the "completion" command, which writes the completion script of
// bash, zsh, fish or powershell, as "completion <shell>" names it, to standard output and exits
// with [ExitOK]; "completion <shell> --help" describes how to load that script. Without it the App has no
// "completion" command: "completion" is an unknown command and root --help does not list it.
//
// The command runs neither the hook of [WithConfig] nor any [WithPreRun] or [WithPostRun] hook,
// nor does it need [spec.SkipConfig] or [spec.SkipUpdateCheck], so a configuration file that
// does not load or a failing update check cannot stop a script from being written. A tool that
// adds a command named "completion" of its own keeps that command instead.
//
// The completions a script asks for are answered by the hidden request every App takes, with or
// without this option: it writes the candidates of the [spec.Completion] of the flag or the
// positional arguments being completed, and runs no hook, so a completion function finds no
// configuration or logger in its context and closes over what it needs.
func WithCompletion() Option {
	return func(s *settings) { s.completion = true }
}

// WithExitCode makes [App.Execute] and [App.ExecuteArgs] exit with code for an error that
// matches sentinel by errors.Is. The codes 0, [ExitUsage] and [ExitInterrupted] are reserved and
// a code outside 1 through 125 is refused: [New] panics with a message naming the code. 1 and 3
// through 125 are accepted. A nil sentinel matches no error. An error is given [ExitUsage] by
// carrying a [spec.UsageError], which a registration that matches it overrides, or, on a command
// annotated [spec.ExitsTwo], by a [spec.Coded] of 2, which no registration overrides.
//
// When an error matches several registrations, the one registered first decides. A
// [spec.CodedError] the error carries, with a code 1 or 3 through 125, or 2 on a command annotated
// [spec.ExitsTwo], takes precedence over every registration; the package documentation's "Exit
// codes" section describes the whole order.
func WithExitCode(code int, sentinel error) Option {
	return func(s *settings) {
		s.exitMatchers = append(s.exitMatchers, sentinelMatcher(code, sentinel))
	}
}

// WithExitCodeAs makes [App.Execute] and [App.ExecuteArgs] exit with the code fn returns for an
// error that matches E by errors.As, given the error found. A code fn returns that 0, [ExitUsage],
// [ExitInterrupted] or a number outside 1 through 125 is ignored, as if the error did not match,
// because [New] cannot know it. A nil fn is ignored.
//
// It orders against [WithExitCode] by registration, and yields to a [spec.CodedError], as that
// option describes.
func WithExitCodeAs[E error](fn func(E) int) Option {
	return func(s *settings) {
		if fn != nil {
			s.exitMatchers = append(s.exitMatchers, typedMatcher(fn))
		}
	}
}

// WithErrorRenderer makes [App.Execute] and [App.ExecuteArgs] write an error of the tree they
// print that is an E, by type assertion on that error itself, as fn renders it. The first line fn
// returns is the error's row, and each further line a detail row indented under it; fn's output
// replaces the error's whole subtree, so nothing it wraps or joins is printed. An empty string
// renders the error as if no renderer matched it. A nil fn is ignored.
//
// When an error matches several renderers, the one registered first renders it. The
// package-level [Execute] and [ExecuteArgs] have no renderers.
func WithErrorRenderer[E error](fn func(E) string) Option {
	return func(s *settings) {
		if fn != nil {
			s.errorRenderers = append(s.errorRenderers, typedRenderer(fn))
		}
	}
}

// WithPathsLayout makes every directory the App resolves follow layout, as the cli/spec/paths
// package resolves a directory for a [paths.Layout], instead of the layout of the operating
// system the tool runs on: [paths.LayoutXDG] honours the XDG variables on macOS and Windows as
// well. It applies to the configuration directory of [WithConfig]. [paths.LayoutDefault] chooses
// the layout from the operating system, as an App without the option does. Given more than once,
// the last one decides.
//
// A layout that is not a [paths.Layout] the package names is refused: [App.ExecuteArgs] returns
// [ExitError] after writing "invalid command tree".
func WithPathsLayout(layout paths.Layout) Option {
	return func(s *settings) { s.pathsLayout = layout }
}

// pathsProblem reports an App given a [WithPathsLayout] that is not a valid [paths.Layout].
func pathsProblem(s settings) error {
	if !s.pathsLayout.Valid() {
		return fmt.Errorf("WithPathsLayout: unknown layout %v", s.pathsLayout)
	}
	return nil
}

// Add adds cmd as a subcommand of the root, after the commands added before it. It checks
// nothing: a nil command, an invalid one, or a name another added command already has is
// reported by [App.ExecuteArgs] as an invalid command tree.
func (a *App) Add(cmd *spec.Command) {
	a.commands = append(a.commands, cmd)
}

// Execute runs the App with the arguments of the process, os.Args[1:], against the environment
// of the process: its standard streams, working directory and environment variables. It
// returns the exit code, which a tool's main passes to os.Exit. It behaves as [App.ExecuteArgs]
// does, with SIGINT and SIGTERM as the values of [spec.Env.Interrupts]: the first cancels the
// run's context and the second returns [ExitInterrupted]. Both signals are ignored while
// "config edit" has an editor open, as [ExecuteArgs] describes.
//
// It starts the static root of the process as [Execute] does, named by the identity's Name, and
// runs the initialisers of [WithInitialiser], so main calls it once and does not call
// [go.vipengele.org/commons/execctx.Start]. It returns [ExitError] after writing the error, as [ExecuteArgs] writes one and
// with no [WithErrorRenderer] renderer, to os.Stderr when the working directory cannot be
// determined, the static root is already started or an initialiser fails.
func (a *App) Execute() int {
	return executeProcess(a.identity.Name, a.settings.initialisers, a.executeArgs)
}

// ExecuteArgs runs the App with args against env, and returns the exit code, as the
// package-level [ExecuteArgs] runs the App's root command: a root named by the identity's Name,
// with no run function of its own and the added commands, in the order they were added, as its
// subcommands followed by the "config" group under [WithConfig] and the "version" command, the
// "completion" command under [WithCompletion], and the standard flags the App's options opt
// into as its inherited flags. Given no argument, the root writes its help to env.Stdout and
// returns [ExitOK].
// The root is checked on every call, so an App with two commands of one name, "version"
// included, returns [ExitError] after writing "<name>: invalid command tree" to env.Stderr,
// followed by one row per problem found. So does a command that declares a flag with the name or
// the shorthand of a standard flag the App takes, and an App given [WithLogging] without both
// [WithVerbose] and [WithQuiet], [WithRedaction] without [WithLogging], [WithConfigOverlay]
// without [WithConfig], or a [WithPathsLayout] that names no layout.
//
// Every error is written to env.Stderr as [ExecuteArgs] writes one, with each error of its tree
// offered to the renderers [WithErrorRenderer] adds, in the order they were added.
//
// "version --json" writes JSON whether or not the App takes the standard --json. Without it,
// --json is a local flag of "version"; with it, "version" declares no flag of its own and reads
// the standard one, given before or after "version". Under [WithOutput], "version --output json"
// writes JSON as well, and "version --json" still does.
//
// Every run function receives a [spec.Invocation] whose Output reports the standard flags the
// command line sets; a standard flag the App does not take reads as unset. --verbose with
// --quiet returns [ExitUsage] and calls no run function, as does an --output that [WithOutput]
// refuses. The Output decides colour for
// [spec.Stdout] and [spec.Stderr] separately, each as [spec.ColorAllowed] decides it from
// --no-color, the identity, which names <EnvPrefix>_NO_COLOR, and env, so a redirected standard
// output forbids colour there and leaves it allowed on a standard error that is a terminal.
//
// The hooks [WithPreRun] and [WithPostRun] add run around every run function it calls, as they
// describe.
//
// Interrupts are handled as [ExecuteArgs] handles them. The exit code of an error is, first match
// wins: [ExitInterrupted], written nowhere, when an interrupt cancelled the run's context and the
// error is [context.Canceled], itself or wrapped, joined with no other error; the code of a
// [spec.CodedError] the error carries, when it is 1 or 3 through 125, or 2 on a command annotated
// [spec.ExitsTwo] as that annotation describes; the code of the first registered [WithExitCode] or
// [WithExitCodeAs] that matches; [ExitUsage] for a command line the tree does not accept, and for
// an error that carries a [spec.UsageError]; [ExitError] otherwise.
func (a *App) ExecuteArgs(env *spec.Env, args []string) int {
	//nolint:forbidigo // ExecuteArgs is an entry point: it starts the execution context
	return a.executeArgs(context.Background(), env, args)
}

// executeArgs is [App.ExecuteArgs] with the run's context derived from ctx.
func (a *App) executeArgs(ctx context.Context, env *spec.Env, args []string) int {
	return a.run(ctx, env, args, nil)
}

// run is [App.executeArgs] for a command run by h, or by no Host when h is nil.
func (a *App) run(ctx context.Context, env *spec.Env, args []string, h *host.Host) int {
	if err := errors.Join(loggingProblem(a.settings), configProblem(a.settings), pathsProblem(a.settings)); err != nil {
		errrender.Render(env.Resolved().Stderr, a.identity.Name,
			fmt.Errorf("invalid command tree: %w", err), a.settings.errorRenderers)
		return ExitError
	}
	flags := newStandardFlags(a.settings)
	logFlags := newLoggingFlags(a.settings)
	resolver := outputResolver{identity: &a.identity, flags: flags}
	conf := a.configFor(env.Resolved().LookupEnv)
	if c := a.hostedConfig; c != nil && c.host == h {
		conf.hook = c.hook
	}
	hook := chainHooks(a.settings.layoutHook(), conf.hook, logFlags.hook(flags.verbose, flags.quiet))
	if h != nil {
		// A Host loads no configuration for a command line whose logging flags are refused, so the
		// refusal runs ahead of the configuration hook, which fails without one.
		hook = chainHooks(a.settings.layoutHook(), logFlags.hostedHook(h, flags.verbose, flags.quiet), conf.hook)
	}
	pre, post := a.settings.hookFuncs(hook)
	cfg := cobra.Config{Output: resolver.resolve, PreRun: pre, PostRun: post, Completion: a.settings.completion}
	return executeArgsEnded(ctx, env, a.root(flags, logFlags, conf.group), args, cfg,
		logFlags.flush, a.settings.exitMatchers, a.settings.errorRenderers...)
}

// root returns a fresh root command for one execution, declaring flags followed by logFlags as
// its inherited flags.
// Its Commands is a copy of the added commands followed by configGroup, when it is not nil, and
// a "version" command of its own, so no execution shares a slice the App appends to or a flag
// handle another execution reads.
func (a *App) root(flags standardFlags, logFlags loggingFlags, configGroup *spec.Command) *spec.Command {
	commands := append([]*spec.Command(nil), a.commands...)
	if configGroup != nil {
		commands = append(commands, configGroup)
	}
	return &spec.Command{
		Name:     a.identity.Name,
		Flags:    append(flags.list(), logFlags.list()...),
		Commands: append(commands, a.version(flags)),
	}
}

// version returns the "version" command for one execution, annotated [spec.SkipConfig] beside
// the annotations of [version.New], so it runs whatever the configuration file holds. It declares
// a local --json unless flags holds the standard --json, which it then reads through the
// invocation's Output.
func (a *App) version(flags standardFlags) *spec.Command {
	var opts []version.Option
	if flags.json != nil {
		opts = append(opts, version.WithOutputJSON())
	}
	cmd := version.New(*a.settings.buildInfo, opts...)
	cmd.Annotations[spec.SkipConfig] = ""
	return cmd
}
