// Package cli is the root of the vipengele libraries for building command-line tools. It runs
// commands described with go.vipengele.org/cli/spec.
//
// A tool builds an [App] in its main from its [spec.Identity] and the [Option]s it wants, adds
// its commands, each a [spec.Command] tree, and runs them with [App.Execute], which reads the
// arguments, standard streams, working directory and environment variables of the process and
// returns the exit code:
//
//	func main() {
//		app := cli.New(identity, cli.WithVerbose(), cli.WithJSON(), cli.WithPreRun(checkForUpdate))
//		app.Add(newGreet())
//		os.Exit(app.Execute())
//	}
//
// The App's root command is named by the identity's Name and holds the added commands as its
// subcommands; it has no run function, so given no argument it writes its help. [Execute] runs
// a root command the tool builds itself instead.
//
// The App owns the "version" command of the command/version package: every root it runs holds it,
// printing the build information of the running binary, so every tool answers "version --json"
// with the JSON contract the buildinfo package specifies. A tool does not add "version"; a
// command of that name it adds makes the tree invalid.
//
// The standard flags are opt-in: [WithVerbose], [WithQuiet], [WithNoColor], [WithJSON] and
// [WithOutput] each declare one inherited flag on the root. A run function reads them, together
// with whether colour is allowed on each of the standard output and the standard error, from the
// [spec.Output] of its [spec.Invocation], never from a flag handle. Without [WithJSON], --json is
// a local flag of "version" alone; with it, "version" reads the standard flag.
//
// The format of the output, [spec.Output.Format], is text unless the command line asks for JSON.
// An App takes one of two standard flags for it, and [New] panics when it is given both:
// [WithJSON]'s --json, true for JSON, or [WithOutput]'s --output, text or json. Under --output, a
// command that declares its own --json, as "version" does, reads that --json together with the
// Format, and the two must agree: --output text with a --json that is true, --output json with
// --json=false, and any --output other than text or json are usage errors. A flag given twice
// takes its last value.
//
// Hooks run around every run function: [WithPreRun] adds a [PreRunHook] called before it and
// [WithPostRun] a [PostRunHook] called after it. A hook receives the [spec.CommandInfo] of the
// command that runs, whose annotations, the Annotations of its [spec.Command], let a hook skip
// a command: an update check skips one annotated with [spec.SkipUpdateCheck], as "version" is.
// This package does not import the update project; the tool's main wires its update check as a
// hook. A pre-run hook returns the context that every later pre-run hook, the run function and
// every post-run hook receive, so a hook that loads state, such as configuration, hands it on
// as a value of that context.
//
// [WithConfig] gives the App a configuration of a struct type, as go.vipengele.org/config binds
// it: the "config" group of the command/config package, with the subcommands "path", "show",
// "validate" and "edit", and a hook that loads config.yaml of the tool's configuration directory,
// under the environment variables of the identity's EnvPrefix, into the context before every
// other hook. A run function reads it with [ConfigFrom]. A command annotated [spec.SkipConfig]
// runs without it, as "path", "validate", "edit" and "version" do, so a broken file can still be
// diagnosed and repaired. A configuration that does not load stops the execution as a pre-run
// hook's error does, with exit code 1. Without [WithConfig] the App has no "config" command and
// reads no file. [WithConfigOverlay] adds one more file layer above config.yaml and below the
// environment: its resolver receives the environment lookup on every execution and returns the
// file's path, an empty path or a missing file adds no layer, and a resolver or read error fails
// the execution. Its allow-list names the only keys the overlay may set; any other key is an error
// at its line. It needs [WithConfig], and the last call wins. "config validate" checks the
// defaults, config.yaml and the overlay together, without the environment.
//
// [WithPathsLayout] makes every directory the App resolves, the configuration directory of
// [WithConfig] among them, follow one layout of the cli/spec/paths package on every operating
// system, such as the XDG layout on macOS. Without it the operating system chooses the layout. A
// layout the package does not name makes every execution an invalid command tree, exit code 1.
//
// [WithLogging] gives the App the flags --log-level and --log-format, and a hook that installs the
// process-wide [log/slog] logger, built by the logging package, before every run function. The
// level is info, debug under -v and error under -q, or the one --log-level names; --log-level
// beside -v or -q is a usage error. The hook runs after the configuration hook and ahead of every
// other pre-run hook, writes to the standard error of the execution, and hands the Redacting
// logger of go.vipengele.org/commons/logging beneath it on in the context, where [LoggerFrom]
// reads it. The logger redacts HTTP credentials and personal identity data from its records and
// from raw output written to its RedactingWriter; [WithRedaction] adds a tool's own rules. The App also needs
// [WithVerbose] and [WithQuiet]. Without [WithLogging] the App declares neither flag and installs
// no logger.
//
// # Execution context
//
// [Execute] and [App.Execute] start the static root of the process with
// [go.vipengele.org/commons/execctx.Start], so a tool's main calls one of them once and does not
// call Start itself. [WithInitialiser] adds a function App.Execute runs under that root before its
// properties are frozen, to set what every command reads. A root that cannot be started, because
// it is already started or an initialiser fails, is written to the standard error, runs no command
// and exits 1. Each execution runs its command in a unit of work of its own, with a new Correlation
// ID, under the root.
//
// [App.ExecuteArgs] and [ExecuteArgs] run the same commands against a [spec.Env] and arguments
// the caller gives, and touch nothing else of the process, so a test runs the tool's commands
// against buffers, a fixed environment and a temporary working directory. They start no root and
// run no initialiser.
//
// Every execution checks the tree with [spec.Command.Validate] before running it and writes every
// error to the standard error, unless the error carries a [spec.ReportedError], as a tree headed
// "<name>: ", where name is the root command's Name: each layer of a wrapped error is a row
// marked "→" and each error of an [errors.Join] a row marked "•", indented under the layer it is
// joined beneath, as [ExecuteArgs] describes. An error that neither wraps nor joins prints as
// "<name>: <error>". [WithErrorRenderer] renders an error of a type the tool chooses, and what it
// wraps, in the tool's own way. Each command answers --help by writing its help to the
// standard output. The commands are run with github.com/spf13/cobra, which no API of this package
// exposes: a tool's commands depend on spec alone.
//
// # Running under a Host
//
// A tool that also serves runs its App as a task of a [go.vipengele.org/host.Host], so that the
// command line and the services share one configuration, logger, root context and grace period.
// [App.Task] returns the task, and [App.Report] turns what [go.vipengele.org/host.Host.Run]
// returned into the exit code. A handler that serves adds its services to the Host and returns;
// a command that adds none ends the program. [UseConfiguration] has the Host load the
// configuration, and is called after every command is added, and [UseLogging] has it build the
// logger of [WithLogging]; both are called before the Host runs:
//
//	func main() {
//		h, err := host.New(host.WithServiceName(identity.Name))
//		if err != nil {
//			log.Fatal(err)
//		}
//		app := cli.New(identity, cli.WithVerbose(), cli.WithQuiet())
//		app.Add(newServe(h))
//		cli.UseConfiguration(h, app, defaults)
//		cli.UseLogging(h, app)
//		h.Add(app.Task(h))
//		os.Exit(app.Report(h.Run(context.Background())))
//	}
//
// The Host alone handles signals: the first stops it, the second ends Run at once. A command that
// ended with a code of its own keeps it. A command that returns [context.Canceled] once a stop of
// the Host has cancelled it, whether a signal began the stop or not, exits 130, unless another
// failure decides the code. A command that never began, because the Host stopped while starting,
// exits 130 too, as does a run a second signal ends. The Host starts the root, so
// [WithInitialiser] does not apply and [go.vipengele.org/host.WithInitialiser] takes its place.
//
// # Exit codes
//
// An execution returns one of these codes:
//
//	0        success, and --help ([ExitOK])
//	1        a general error ([ExitError])
//	2        a usage error: a command line the tree does not accept, or a [spec.UsageError]
//	         a run function returns ([ExitUsage]); also a [spec.Coded] of 2 on a command
//	         annotated [spec.ExitsTwo]
//	3-125    registrable: a tool gives them to its own errors
//	130      interrupted ([ExitInterrupted])
//
// 0, 2 and 130 are reserved for the runs they describe, and no registration or [spec.Coded] can
// give them to an error, with one exception: a command annotated [spec.ExitsTwo] exits 2 when its
// run function or a pre-run hook returns an error whose first [spec.CodedError], as errors.As
// finds it, has code 2. The annotation applies to the command that carries it, never to its
// subcommands, and widens only rule 2 below: an error without that code exits as on any other
// command. A run function exits 2 otherwise by returning a [spec.UsageError]. 1 can also
// be given to an error by registration. 125 is the highest registrable code, because a shell
// reports 126 and above for its own failures and a code above 255 does not survive the exit
// status.
//
// The exit code of an error is, first match wins:
//  1. 130, with nothing written, when the run's context is cancelled and the error is
//     [context.Canceled], itself or wrapped. One that joins it with any other error is not an
//     interruption, whether [errors.Join] or a [fmt.Errorf] with several %w joined them: rules 2
//     to 5 give its code and it is written whole, so a failed cleanup is not lost. A run function
//     that cancels or times out a context it derived itself while the run's context is live is not
//     interrupted;
//  2. the code of the first [spec.CodedError] the error carries, when it is 1 or 3 through 125,
//     or 2 on a command annotated [spec.ExitsTwo]; any other code is ignored;
//  3. the code of the first match among the [WithExitCode] and [WithExitCodeAs] registrations, in
//     the order the options were given, also for an error that is a join of several;
//  4. 2 for a usage error, the command line's or a [spec.UsageError] the error carries;
//  5. 1 otherwise.
//
// The run's context is cancelled by an interrupt. The first value [spec.Env.Interrupts] delivers
// cancels the context every hook and run function receives, and does nothing else: the run goes
// on, and the error it returns is mapped by the rules above, so [context.Canceled] exits 130 with
// nothing written and any other error is written and keeps the code rules 2 to 5 give it. The
// second value returns 130 at once, without waiting for the run, which is abandoned. [Execute] and
// [App.Execute] deliver SIGINT and SIGTERM as those values. While "config edit" has the editor of
// $VISUAL or $EDITOR open, the values are ignored, SIGTERM included.
//
// The registrations belong to the [App] and are read-only after [New]. The package-level
// [Execute] and [ExecuteArgs] have none, so for them rules 1, 2, 4 and 5 apply.
//
// [spec.Reported] suppresses the written error and nothing else: the code is still chosen
// by rules 2 to 5, so a reported usage error exits 2 silently. The "invalid command tree" message,
// one row per problem [spec.Command.Validate] finds, is never suppressed.
//
// A [PreRunHook] error, that of the configuration hook included, is mapped as a run function's
// error is. A [PostRunHook] error after a run
// that succeeded is opaque: it is written and exits 1, whatever it wraps. When the run function
// fails, its error decides, whatever a post-run hook returns, and the post-run hooks receive it as
// the run function returned it.
//
// On a command annotated [spec.ExitsTwo], only an error of its run function or of a pre-run hook
// reaches 2 through [spec.Coded]. Every other failure exits as it does on any command: a
// configuration that fails to load and any pre-run hook error not wrapped in Coded(2, ...) exit 1,
// an invalid command tree and a working directory [Execute] cannot determine exit 1, an interrupt
// exits 130, since rule 1 outranks rule 2, and a panic propagates. A command that must exit 2
// whenever it fails carries [spec.SkipConfig] as well and wraps everything it returns. The
// package-level [Execute] and [ExecuteArgs] honour the annotation as an [App] does.
package cli
