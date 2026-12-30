// Package spec holds the framework-neutral pieces of a command-line tool that cli/core, update
// and daemon share. It depends on no command-line framework. This package performs no I/O: it
// imports no os and touches neither the environment nor the file system. The subpackage
// [go.vipengele.org/cli/spec/paths] resolves the platform directories a tool keeps its files in,
// and does touch the file system.
//
// [Identity] is the set of values fixed per tool.
//
// A [Command] describes a command as data: its name, descriptions, the positional arguments it
// accepts as an [ArgPolicy], its flags, its subcommands and the function that runs it. A flag is
// created by [BoolFlag], [StringFlag], [IntFlag], [DurationFlag], [StringSliceFlag],
// [StringArrayFlag] or [Int64Flag], which return a typed handle; the handle is
// listed in the Flags of the command that declares it, and its Get reads the flag's value from
// the [Invocation] the run function receives, and its IsSet whether the command line sets the
// flag explicitly, which tells --json=false from a --json not given. An Invocation carries one
// execution's positional arguments, flag values, the names of the flags set explicitly and [Env], the standard streams, working directory and environment
// variables the run function reaches the process through, and the [Output] the adapter resolves
// for it: whether the execution is verbose or quiet, writes JSON and may use colour, which is
// decided for the standard output and the standard error separately by [ColorAllowed]. The
// [Styler] of a stream writes the glyphs and coloured text that decision allows.
//
// A command can be selected by further words, its Aliases, and the flags of one command line can be
// constrained by [FlagGroup]s: [MutuallyExclusive] flags allow at most one of them and
// [RequiredTogether] flags require all of them once any is set. [Command.Validate] checks both;
// the adapter that runs the tree resolves the aliases and enforces the groups.
//
// A flag's value and a command's positional arguments can be given a [Completion], built by
// [CompleteChoices], [CompleteFiles], [CompleteDirs] or [CompleteFunc]: [Complete] attaches it to
// a flag and [Command].ArgCompletion sets it for the arguments. It describes what a shell
// proposes and runs nothing itself; the adapter maps it to its framework.
//
// A command's Annotations are key-value metadata, such as [SkipUpdateCheck], that the framework
// and its hooks read through the [CommandInfo] of the command that runs.
//
// A command's JSON output is one flat object, written by
// [go.vipengele.org/commons/envelope.Write]: its first key is "schema", an integer that versions
// the shape of the keys after it (ADR-0007). Adding a key is a compatible change and keeps the
// schema; renaming, removing or retyping a key increments it.
//
// A tree of commands holds no per-execution state, so it can be run any number of times,
// concurrently, and by a test that substitutes the Env. An adapter in another module runs it:
// it checks the tree with [Command.Validate], maps each command and [Flag] to its framework,
// checks positional arguments with [ArgPolicy.Check], and builds each Invocation with
// [NewInvocation], naming the flags its framework reports as changed with [ExplicitFlags].
package spec
