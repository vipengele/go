# The config command group is an opt-in App option

Status: accepted. It builds on `0073-pre-run-hooks-return-the-context.md` and on
`0012-configuration-is-a-provider-based-project.md`, whose loader it binds to the App.

A tool built on `cli.App` passes `cli.WithConfig(defaults)` and gets two things: a `config` group
with the subcommands `path`, `show`, `validate` and `edit`, and the configuration loaded before
every command that is not annotated `spec.SkipConfig`, which a run function reads with
`cli.ConfigFrom[T](ctx)`. Without the option the App has no `config` command and reads no file.

The group is made of `*spec.Command` values (ADR-0005), not cobra commands: cobra lives only in
`internal/cobra`, so the issue's "cobra constructor" is `config.New`, which returns a `*spec.Command`.

## Decisions

- **Home.** The group is the public package `cli/core/command/config`, and `command/` is the root
  of every command the library provides. The `version` command moves there as `command/version`.
  `cli/core` has no release, so the move breaks no consumer.
- **Path.** The file is `<Dirs.Config()>/config.yaml`, the Config directory `cli/spec/paths` resolves
  for the App's `spec.Identity`. No `--config` flag and no environment variable names another
  file, so every tool has one place to look and `config path` always answers it.
- **Loading.** `WithConfig[T]` mounts the group and adds a pre-run hook that loads the layers
  defaults, under the file, under the overlay when there is one, under the environment, the
  environment read through `inv.Env.LookupEnv` with the identity's `EnvPrefix`. Config keys generate
  no flags. The hook seeds no default file; a missing file is valid and loads as the defaults. The
  hook runs ahead of every `WithPreRun` hook whatever the order of the options, so a user hook can
  read the configuration.
- **Exposure.** The hook stores the `cfg.Result[T]` in the context (ADR-0073). The context key and
  the accessors `config.With[T]` and `config.From[T]` live in the leaf package `command/config`,
  which never imports `cli`; `cli` imports it to mount the group and store the result, so there is
  no import cycle. `cli.ConfigFrom[T]` is a thin wrapper, so a tool need not import the package.
  `ok` is false when no configuration is loaded: the App has no `WithConfig` of type `T`, or the
  command is skipped.
- **Scope of the checks.** `validate` merges the defaults, the file and the overlay when there is
  one, without the environment, parsed strictly and checked by the type's `Validator`; the check
  inside `edit` loads the defaults under the user file alone. They judge the files, not the shell
  they are run from. `show` reports the full stack with the origin of each value: `default`, a file
  and line, or the environment variable.
- **`edit`.** The editor is `$VISUAL`, then `$EDITOR`, read through `inv.Env.LookupEnv` and split on
  whitespace so `code -w` works; with neither, it fails. It needs a terminal on the standard input.
  It makes a temporary directory `.edit-*` of mode 0700 beside `config.yaml` and edits a copy there,
  named `config.yaml` so problems read `config.yaml:3`; a missing file is seeded with the commented
  default. An invalid result prints its problems and prompts `re-edit? [Y/n]` on the same copy;
  declining, or leaving the copy unchanged, leaves the original untouched. The bytes that were checked
  replace the file at 0600 by `state.WriteFile` of `go.vipengele.org/cli/state`, which syncs the file
  and its directory. When `config.yaml` is a symbolic link, as a dotfile manager makes it, "the file"
  is the one the link leads to, and the link stays. A link that leads to no file, and anything but a
  regular file, is an error before any editor opens.
- **An edit is not lost to a failed write.** A directory of the file that cannot be written, as behind
  a link into a read-only store, is an error before the editor opens. When the write fails all the
  same, the temporary directory stays and the error names the copy. In every other case it is removed.
- **Root edits only below its own directories.** For the effective uid 0, `edit` ends before it creates
  anything when the path of `config.yaml` passes through a directory another account owns, directly or
  behind a link. That account can change the directory while the editor is open, and so choose which
  file root reads and overwrites. The rule is the one `update` holds the `StateDir` to (ADR-0027): the
  owner decides, not the mode. So `sudo` with a kept `HOME` is refused; the error names the directory
  and its owner and says to run the command as that account.
- **The editor's streams.** The default launcher hands
  the editor the invocation's standard streams as they are and so requires all three to be
  `*os.File`, because `exec.Cmd` copies any other reader or writer through a pipe and the editor
  then has no terminal; tests inject an `Editor` instead.
- **Interrupts while the editor is open.** They belong to the editor, as under `git`: the terminal
  sends Ctrl-C to the run and to the editor, and an editor may go on after it. The default launcher
  holds the run's interrupts (`internal/interrupt`) from just before the process starts until it has
  exited. A held value neither cancels the run nor counts toward the second one, which abandons it
  (ADR-0070). SIGTERM arrives as the same value, so it is ignored too: ending the tool then takes
  ending the editor first. Any other cancellation of the run's context still kills the editor. An
  injected `Editor` holds nothing; its contract is the run's context. A run under a `host.Host` has
  no `Interrupts` to hold, so there a signal stops the Host and kills the editor.
- **Skips.** `path`, `validate`, `edit` and the App's `version` carry `spec.SkipConfig`. Annotations
  belong to one command and are not inherited, so each says so. `show` is not skipped: it reads the
  loaded configuration and fails on a broken file, and `validate` is the diagnostic.
- **JSON.** `show --json` and `path --json` declare no flag. They read `inv.Output`, so they write
  JSON only when the tool opted into `WithJSON` or `WithOutput`; otherwise they write text.
- **Errors.** A configuration that does not load fails the pre-run hook and exits 1 (`ExitError`),
  with every problem of every layer in the error tree. The refusal of `edit` on a standard input
  that is not a terminal also exits 1, not 2: the usage-error type lives in `internal/cobra`, and
  the leaf package never imports a CLI framework.
- **The overlay.** `cli.WithConfigOverlay(resolve func(lookup func(string) (string, bool)) (string,
  error), allow ...string)` adds one more file layer, for a file that is not the user's, such as a
  project file. There is one overlay and the last call wins; without `WithConfig` the command tree
  is invalid. The resolver runs on every invocation with the environment lookup and returns the
  path: an empty path or a missing file adds no layer, and a resolver error or any other stat or
  read error fails the run. The order is defaults, user file, overlay, environment. The overlay is
  read as `File(path).Allow(allow...)`: a key outside the list, or outside a group it names, is an
  error at its line, "key ... is not settable in <file>", never silently dropped, and `Allow()` with
  no keys allows everything. A collection in the overlay replaces or merges with the one beneath as
  its tag says (ADR-0091), so an empty collection there replaces the one beneath. ADR-0091 records
  the divergences from gt; the overlay makes two visible: an `auto_update` in the overlay outside
  the allow-list is an error where gt drops it, and an empty list in the overlay replaces the user's
  where gt keeps it.
- **Commands with an overlay.** `show` covers the full stack and names each layer: a text header
  lists defaults, file, overlay when present, and environment with its path or prefix, and the JSON
  keeps `path` and gains `layers`, a list of `{name, path}`. `validate` merges the defaults, the
  user file and the overlay without the environment, reports each problem at file:line, names both
  files in the error when an overlay is present and lists every file it covered on success. `edit`
  and `path` work on the user file only, so `edit` cannot see a problem that appears only once the
  overlay is merged; `validate` is the check for that.

## Considered options

- **A new project `source/cli/config`.** A project of its own needs a lydite component, a `gomod`
  entry, a `go.work` line and a Worker deploy, for a package that only joins `cli/spec` and the
  loader.
- **Config in `cli/spec`.** Its root package does no I/O (ADR-0012), and `edit` runs an editor and
  writes files.
- **A loader-owned `--config` flag or environment variable.** It would put a second source of the
  path in every tool and make `config path` ambiguous.
- **Typed values on `Invocation`.** `cli/spec` would name every tool's configuration type
  (ADR-0073).
- **Flags generated per config key.** The set of flags would depend on the type, collide with the
  standard flags, and duplicate what the file and the environment already say.
- **Validating the full stack, environment included, in `validate` and `edit`.** A variable set in
  the shell would make a file look broken, or hide that it is, and `edit` would refuse a valid file
  because of the environment of whoever runs it.
- **Editing the copy beside the file a link leads to.** Another account may be able to write to that
  directory and could put a directory of its own in the place of the copy's.
- **Editing the copy in the system's temporary directory.** `$TMPDIR` can name a directory of another
  account, as under `sudo -E`, with the same result.
- **Letting root edit in another account's tree and giving the file to that account.** Holding every
  directory of the path open from the first read to the write would be needed to be safe, for a command
  the account can run itself.
- **Running the editor under `context.WithoutCancel`.** A second Ctrl-C would still abandon the run and
  leave the editor on a terminal the shell has taken back.
- **Running the editor in a process group of its own.** Ctrl-Z would no longer suspend the tool with
  its editor.
- **A groups-only option.** Returning the group for the tool to add leaves the loading to every
  tool, and the hook order, the skip annotations and the context storage would be reimplemented in
  each `main`.

## Consequences

- **The tree has a reserved name.** Under `WithConfig` the root holds `config` after the added
  commands, so a tool's own `config` command makes the tree invalid, as `version` does.
- **`show` is text only without a standard output flag.** A tool that wants `show --json` takes
  `WithJSON` or `WithOutput`.
- **A broken file stops every command but the skipped ones.** The error exits 1 before the run
  function; `validate`, `edit`, `path` and `version` still run.
- **`edit` cannot see an overlay-only problem.** It validates the user file alone, so a value that
  is valid there and invalid beside the overlay passes `edit` and fails the next run; `validate`
  reports it. This is accepted over making `edit` depend on a file the user is not editing.
- **`cli/core` requires the config project.** It is a sibling dependency (ADR-0006); no other
  project imports the loader.
