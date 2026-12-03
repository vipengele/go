package spec

import (
	"context"
	"errors"
	"fmt"

	"go.vipengele.org/commons/validate"
)

// Command describes one command of a tool and, through Commands, the tree below it. It is
// immutable data: it holds no state of an execution, so one tree may be run any number of
// times, concurrently. Everything an execution produces lives in its [Invocation].
type Command struct {
	// Name is the word that selects the command: a lowercase slug as [validate.Slug] accepts.
	Name string
	// Aliases are further words that select the command, each a lowercase slug as [validate.Slug]
	// accepts. An alias differs from Name, from the command's other aliases, and from the names and
	// aliases of its siblings. The root command takes none, as no word on the command line selects
	// it.
	Aliases []string
	// Summary is the one-line description shown in the parent's list of commands.
	Summary string
	// Description is the full description shown in the command's own help.
	Description string
	// Args is the number of positional arguments the command accepts. The zero value is
	// [NoArgs].
	Args ArgPolicy
	// ArgCompletion is how a shell completes the command's positional arguments. The zero value
	// is [NoCompletion]; a command whose Args accepts no argument takes none.
	ArgCompletion Completion
	// Flags are the flags the command declares, created by [BoolFlag], [StringFlag], [IntFlag],
	// [DurationFlag], [StringSliceFlag] and [Int64Flag]. An inherited flag is also available to
	// every descendant.
	Flags []Flag
	// FlagGroups constrain which of the flags visible to the command may, or must, be set
	// together on its command line, as [FlagGroup] describes. A group applies to this command
	// alone, not to its subcommands, and only a command with a Run may list one.
	FlagGroups []FlagGroup
	// Run executes the command. It may be nil only for a command that has subcommands.
	Run func(ctx context.Context, inv *Invocation) error
	// Commands are the subcommands.
	Commands []*Command
	// Hidden leaves the command out of its parent's help, while it still runs.
	Hidden bool
	// Annotations are key-value metadata about the command, read by the framework and by
	// hooks through [CommandInfo]; [SkipUpdateCheck] is one such key. An annotation applies to
	// the command that carries it alone, not to its subcommands.
	Annotations map[string]string
}

// SkipUpdateCheck is the annotation key that exempts a command from the update check that
// otherwise runs around it. Any value, the empty string included, exempts it.
const SkipUpdateCheck = "vipengele.skip-update-check"

// SkipConfig is the annotation key that runs a command without configuration loaded. Any value,
// the empty string included, exempts it. An annotation applies to the command that carries it
// alone, not to its subcommands.
const SkipConfig = "vipengele.skip-config"

// ExitsTwo is the annotation key that lets a command exit 2 by returning [Coded] with code 2. Any
// value, the empty string included, opts it in. An annotation applies to the command that carries
// it alone, not to its subcommands, and a command without a Run has no error of its own to give
// the code to, so a tool annotates each command that needs it.
//
// go.vipengele.org/cli/core reserves 2 for a command line the tree does not accept, and on every
// other command ignores a [CodedError] of code 2. On a command carrying the key, the error its run
// function or a pre-run hook returns exits 2 when the first [*CodedError] errors.As finds in it,
// depth-first, has code 2: Coded(2, Coded(4, err)) exits 2 and Coded(4, Coded(2, err)) exits 4.
// That code ranks as any other [CodedError] does, ahead of every exit code a tool registers. Only
// Coded(2, ...) exits 2 this way: a run error carrying no code exits 1, one carrying another code
// keeps it, a usage error exits 2 on every command, and an error a post-run hook returns after the
// run succeeds exits 1. Every other failure keeps its code: a configuration that fails to load
// and any pre-run hook error not wrapped in Coded(2, ...) exit 1, an invalid command tree exits 1,
// an interrupt exits 130, and a panic propagates. A command that must exit 2 whenever it fails
// therefore also carries [SkipConfig] and wraps everything it returns in Coded(2, ...).
const ExitsTwo = "vipengele.exits-2"

// CommandError reports a problem with one command of a tree.
type CommandError struct {
	// Path is the space-separated names from the root to the command, as in "tool remote add".
	Path string
	// Err is the problem. It wraps [validate.ErrEmpty] for an empty name and
	// [validate.ErrInvalid] for every other problem.
	Err error
}

// Error names the command by its path, followed by the problem.
func (e *CommandError) Error() string {
	return fmt.Sprintf("command %q: %v", e.Path, e.Err)
}

// Unwrap returns the problem, so errors.Is and errors.As see through a CommandError.
func (e *CommandError) Unwrap() error {
	return e.Err
}

// Validate checks c and every command below it, and returns nil when the whole tree is valid.
// Otherwise it returns one error joining a [*CommandError] for each problem, so a caller sees
// every problem at once. It rejects:
//
//   - a nil command, and a nil entry in Commands or Flags;
//   - a Name that is not a lowercase slug, as [validate.Slug] accepts;
//   - two subcommands of one command with the same name;
//   - an alias on the root command;
//   - an alias that is not a lowercase slug, as [validate.Slug] accepts, an alias equal to the
//     command's Name, and an alias listed twice by one command;
//   - an alias of one subcommand equal to the name or an alias of another subcommand of the same
//     command;
//   - a command with neither Run nor Commands;
//   - an invalid Args, as [ArgPolicy.Validate] reports it;
//   - an ArgCompletion on a command whose Args accepts no argument or that has no Run, and an
//     ArgCompletion built
//     by [CompleteFunc] with a nil function;
//   - a flag with an invalid name, an invalid shorthand, or a default of another type;
//   - a bool flag given a completion by [Complete], and a flag completion built by
//     [CompleteFunc] with a nil function;
//   - two flags with the same name, or the same shorthand, visible to one command: declared by
//     it, or inherited from one of its ancestors;
//   - a flag group with a Kind other than [MutuallyExclusive] or [RequiredTogether], the zero
//     value included, with fewer than two flags, naming a flag twice, or naming a flag not
//     visible to its command: neither declared by it nor inherited from one of its ancestors.
//     The standard flags of a tool built by cli/core are inherited flags of its root, so a group
//     may name them;
//   - FlagGroups on a command with no Run, reported once for the command however many groups
//     it lists.
func (c *Command) Validate() error {
	if c == nil {
		return &CommandError{Err: fmt.Errorf("%w: command is nil", validate.ErrInvalid)}
	}
	var errs []error
	c.validate("", flagScope{}, &errs)
	return errors.Join(errs...)
}

// flagScope maps the names and shorthands of the inherited flags of a command's ancestors to
// the path of the command declaring each.
type flagScope struct {
	names  map[string]string
	shorts map[string]string
}

func (s flagScope) with(f Flag, path string) flagScope {
	next := flagScope{names: map[string]string{}, shorts: map[string]string{}}
	for k, v := range s.names {
		next.names[k] = v
	}
	for k, v := range s.shorts {
		next.shorts[k] = v
	}
	next.names[f.Name()] = path
	if f.Shorthand() != "" {
		next.shorts[f.Shorthand()] = path
	}
	return next
}

func (c *Command) validate(parent string, inherited flagScope, errs *[]error) {
	path := c.Name
	if parent != "" {
		path = parent + " " + c.Name
	}
	report := func(err error) {
		*errs = append(*errs, &CommandError{Path: path, Err: err})
	}

	if err := validate.Slug("Name", c.Name); err != nil {
		report(err)
	}
	c.validateAliases(parent == "", report)
	if c.Run == nil && len(c.Commands) == 0 {
		report(fmt.Errorf("%w: has neither Run nor Commands", validate.ErrInvalid))
	}
	if err := c.Args.Validate(); err != nil {
		report(err)
	}
	if c.ArgCompletion.Kind() != NoCompletion {
		if limit, bounded := c.Args.Max(); bounded && limit == 0 {
			report(fmt.Errorf("%w: ArgCompletion on a command that accepts no arguments", validate.ErrInvalid))
		} else if c.Run == nil {
			report(fmt.Errorf("%w: ArgCompletion on a command with no Run, which takes no positional argument of its own", validate.ErrInvalid))
		}
	}
	if err := c.ArgCompletion.problem(); err != nil {
		report(fmt.Errorf("ArgCompletion: %w", err))
	}

	children := inherited
	names := map[string]bool{}
	shorts := map[string]bool{}
	for i, f := range c.Flags {
		if f == nil {
			report(fmt.Errorf("%w: Flags[%d] is nil", validate.ErrInvalid, i))
			continue
		}
		for _, err := range f.problems() {
			report(err)
		}
		name, short := f.Name(), f.Shorthand()
		if owner, ok := inherited.names[name]; ok {
			report(fmt.Errorf("%w: flag --%s collides with the flag inherited from command %q",
				validate.ErrInvalid, name, owner))
		} else if names[name] {
			report(fmt.Errorf("%w: flag --%s is declared twice", validate.ErrInvalid, name))
		}
		if short != "" {
			if owner, ok := inherited.shorts[short]; ok {
				report(fmt.Errorf("%w: shorthand -%s of flag --%s collides with the flag inherited from command %q",
					validate.ErrInvalid, short, name, owner))
			} else if shorts[short] {
				report(fmt.Errorf("%w: shorthand -%s is declared twice", validate.ErrInvalid, short))
			}
		}
		names[name] = true
		if short != "" {
			shorts[short] = true
		}
		if f.Inherited() {
			children = children.with(f, path)
		}
	}
	c.validateFlagGroups(inherited, names, report)

	claimed := map[string]claim{}
	for i, sub := range c.Commands {
		if sub == nil {
			report(fmt.Errorf("%w: Commands[%d] is nil", validate.ErrInvalid, i))
			continue
		}
		if prior, ok := claimed[sub.Name]; !ok {
			claimed[sub.Name] = claim{owner: sub.Name}
		} else if prior.alias {
			report(fmt.Errorf("%w: subcommand %q collides with an alias of subcommand %q",
				validate.ErrInvalid, sub.Name, prior.owner))
		} else {
			report(fmt.Errorf("%w: subcommand %q is declared twice", validate.ErrInvalid, sub.Name))
		}
		own := map[string]bool{sub.Name: true}
		for _, alias := range sub.Aliases {
			// A repeat within one command, or of its own name, is the subcommand's own problem,
			// reported under its path.
			if own[alias] {
				continue
			}
			own[alias] = true
			prior, ok := claimed[alias]
			switch {
			case !ok:
				claimed[alias] = claim{owner: sub.Name, alias: true}
			case prior.alias:
				report(fmt.Errorf("%w: alias %q of subcommand %q collides with an alias of subcommand %q",
					validate.ErrInvalid, alias, sub.Name, prior.owner))
			default:
				report(fmt.Errorf("%w: alias %q of subcommand %q collides with subcommand %q",
					validate.ErrInvalid, alias, sub.Name, prior.owner))
			}
		}
		sub.validate(path, children, errs)
	}
}

// claim records which subcommand selects a word among the subcommands of one command, and
// whether the word is its alias rather than its name.
type claim struct {
	owner string
	alias bool
}

// validateAliases reports the problems of c's aliases that c alone decides; a collision with a
// sibling is reported by the parent, which sees every sibling.
func (c *Command) validateAliases(root bool, report func(error)) {
	if root && len(c.Aliases) > 0 {
		report(fmt.Errorf("%w: the root command takes no Aliases", validate.ErrInvalid))
		return
	}
	seen := map[string]bool{}
	for i, alias := range c.Aliases {
		if err := validate.Slug(fmt.Sprintf("Aliases[%d]", i), alias); err != nil {
			report(err)
			continue
		}
		switch {
		case alias == c.Name:
			report(fmt.Errorf("%w: alias %q is the command's own name", validate.ErrInvalid, alias))
		case seen[alias]:
			report(fmt.Errorf("%w: alias %q is declared twice", validate.ErrInvalid, alias))
		}
		seen[alias] = true
	}
}
