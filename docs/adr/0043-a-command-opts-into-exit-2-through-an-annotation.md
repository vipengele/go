# A command opts into exit 2 through an annotation

Status: amends ADR-0015 (`0015-a-run-function-claims-exit-2-only-through-spec-usageerror.md`, as two
files share the number).

A Claude Code hook command blocks the action it guards by exiting 2. A tool built on `cli/core` can
write such a command, but ADR-0015 reserved 2 for a command line the tool does not accept, reached
by a run function only through `spec.UsageError`, and ignores `spec.Coded(2, err)`. The command
cannot say "block" in the one way its caller listens for.

## The rule

- **The annotation is `spec.ExitsTwo`, `"vipengele.exits-2"`.** Any value, the empty string
  included, opts the command that carries it in. It applies to that command alone and is never
  inherited by its subcommands.
- **On an annotated command, `spec.Coded(2, err)` exits 2.** It does so when returned by the run
  function or a pre-run hook. On any other command it stays ignored and `WithExitCode(2, ...)` still
  panics in `New`. A usage error exits 2 on every command.
- **One predicate decides.** The first `*spec.CodedError` that `errors.As` finds in the error,
  depth-first, decides. On an annotated command `Coded(2, Coded(4, e))` exits 2 and
  `Coded(4, Coded(2, e))` exits 4; a join of errors is read in `errors.As` order. The code ranks as
  any other `Coded` does, ahead of every registration.
- **A post-run hook's error after a successful run stays exit 1.** The adapter marks the error with
  a type of `internal/cobra` only after every post-run hook has run, so `PostRunHook` sees the error
  unwrapped, as the run function returned it.
- **Exit 2 is out of reach of `WithExitCodeAs`.** A registration cannot produce it, so a tool cannot
  widen it by a function over error types.
- **The annotation on a group does nothing,** since a group has no run function of its own, and
  `Validate` does not flag it.
- **Other failures keep their code.** A failed `WithConfig` load, a pre-run hook error not wrapped
  in `Coded(2, ...)`, an invalid command tree and a failed `os.Getwd` exit 1; an interrupt exits
  130, because rule 1 outranks rule 2; a panic propagates. A hook command that must block whenever
  it fails therefore carries `spec.SkipConfig` and wraps everything it returns in `Coded(2, ...)`.

## Considered options

- **A registrable code 2.** Letting a command or `WithExitCode` give 2 would end the guarantee that
  2 means the command line was not accepted, as ADR-0015 records.
- **A sentinel per command.** The registry cannot take 2, and a tool would register one sentinel
  for every command that needs it, as ADR-0015 records.
- **A hint field on `Coded`.** It would split one meaning across two spellings and make the reserved
  code reachable by a boolean, as ADR-0015 records.
- **A per-App option.** It would lose "2 means the command line was not accepted" for the whole
  tool, where the annotation loses it for the one command that asks.
- **A distinct wrapper type a run function returns.** It would be a second way to spell a code the
  error already carries, and every caller would need to know it besides `Coded`.
- **Every error exits 2.** An internal fault of the hook command would also block the action it
  guards, where only a deliberate decision should.
