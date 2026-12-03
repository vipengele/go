# cli/core

Module `go.vipengele.org/cli/core`, tag `source/cli/core/vX.Y.Z`. The base of the vipengele CLI
library. The `version --json` output is a contract owned by the `cli` project (ADR-0007).

## Packages

- `cli` (the root package) — `New(identity, opts...)` builds an `App`; `Add(cmd)` adds a command
  tree; `Execute()` / `ExecuteArgs(env, args)` run it, each execution building a fresh root named by
  `identity.Name`. Options: `WithVerbose`, `WithQuiet`, `WithNoColor`, `WithJSON`, `WithOutput` opt
  into the standard flags, declared as inherited flags on the root (`flags.go`); `WithPreRun` / `WithPostRun`
  add `PreRunHook` / `PostRunHook`s (`hooks.go`), which receive the `Invocation` and a
  `spec.CommandInfo` (path and `Annotations`); a `PreRunHook` returns the context later pre-run
  hooks, the run function and post-run hooks receive (nil keeps the one it got; ADR-0016);
  `WithConfig[T](defaults)` (`config.go`) is opt-in: it mounts the `command/config` group after the
  added commands and before `version`, and adds the hook that loads defaults < `config.yaml` in
  `Dirs.Config()` of the identity < env (`inv.Env.LookupEnv`, `Identity.EnvPrefix`) and stores the
  `Result[T]` in the context; `ConfigFrom[T](ctx)` reads it (false without `WithConfig` or on a
  `spec.SkipConfig` command). The hook runs ahead of every `WithPreRun` hook whatever the option
  order, a load failure is a hook error (exit 1), and a missing file is valid.
  `WithConfigOverlay(resolve, allow...)` (`config.go`, ADR-0017) adds one overlay file layer,
  loading defaults < `config.yaml` < overlay < env; the last call wins and without `WithConfig` the
  tree is invalid. `resolve(lookup)` runs every execution with the env lookup; an empty path or
  missing file adds no layer, a resolver error or other stat/read error fails the run. `allow` is
  `File(path).Allow(allow...)`: a key outside it is an error "not settable in <file>", never
  dropped. A directory that cannot be resolved makes the hook and every group run function return
  that error. `version` carries `SkipConfig` (set in `App.version`); annotations are per command,
  never inherited. No `--config` flag, no per-key flags, no seeded file;
  `WithCompletion()` (`app.go`) is opt-in: it sets `cobra.Config.Completion`, which gives the
  root cobra's own `completion` command (`completion <shell>` writes the bash, zsh, fish or
  powershell script to stdout, exit 0; `completion <shell> --help` says how to load it; root
  `--help` lists it). Without it `completion` is an unknown command (exit 2), and the
  package-level `Execute` / `ExecuteArgs` never have it. It is cobra's command, not a
  `spec.Command`, so no hook runs around it (a broken `config.yaml` cannot stop it) and it needs no
  `SkipConfig` / `SkipUpdateCheck`; a tool's own `completion` command is kept instead. The option
  gates only that command: cobra's hidden `__complete`, which a script calls, is live in every App
  and in the package-level entry points, and runs no hook and no `Output` resolver, so nothing a
  hook writes reaches the shell. A `spec.CompleteFunc` therefore finds no config or logger in its
  context and must close over what it needs;
  `WithLogging()` (`logging.go`, ADR-0018) is opt-in and needs `WithVerbose` and `WithQuiet` (else
  every execution is an `invalid command tree`, exit 1): it declares inherited `--log-level`
  (no default, so unset is told from set by `IsSet`) and `--log-format` (`text`|`json`, default
  `text`), and adds a pre-run hook, after the config hook and ahead of every `WithPreRun` hook,
  that installs the logger with `logging.Setup` on `inv.Env.Stderr` as the process-wide
  `slog.Default` (overlapping executions share the last one installed) and stores it in the
  context for `LoggerFrom(ctx)`, with its redacting writer for `LogWriterFrom(ctx)` (raw or
  subprocess output; the App flushes it on the run's own goroutine when the run ends). Redaction is always on:
  the baseline (headers Authorization, Proxy-Authorization, Cookie, Set-Cookie; `Bearer `/`Basic `
  values, the scheme in any letter case; a tool's prefix matches as given) applies to `WithLogging()` alone, `WithRedaction(logging.Redaction{Prefixes, Headers})`
  adds a tool's and cannot remove from it, and needs `WithLogging` (else `invalid command tree`).
  `Env.Stderr`, error rendering and `inv.Info` and friends are not redacted. Level: info, debug
  under `-v`, error under `-q`, or `--log-level`;
  `--log-level` beside `-v`/`-q` or an unknown level or format is a usage error (exit 2);
  `WithBuildInfo` fixes what `version` prints (tests),
  otherwise `buildinfo.Read()`. A run function reads the standard flags and colour (per stream,
  `Output.Color(stream)`) from `inv.Output` (`spec.Output`, resolved in `output.go`), never from a
  handle. `Output.Format()` is resolved by `outputResolver.format`: `WithJSON`'s `--json` or
  `WithOutput`'s `--output text|json`, never both (`New` panics, whatever the option order). Under
  `--output`, not set is text (told from an explicit `text` by `FlagOf.IsSet`, the adapter's
  `pflag` `Changed`), and the running command's own `--json` must agree: `--output text` with a
  true `--json`, `--output json` with an explicit `--json=false`, and an unknown value are usage
  errors (exit 2). A command with a local `--json` reads it OR'd with `Output.Format()`. The App
  owns `version`
  (ADR-0009): every root holds `version.New(...)` after the added commands, with a local `--json`
  unless `WithJSON` is given, then `version.WithOutputJSON()`, so `version --json` writes JSON
  under every option set, and `version --output json` too under `WithOutput`; a tool's own `version` is a
  duplicate name. `cli/core` never imports `update`: the tool's `main` wires the update check as a
  hook, and `spec.SkipUpdateCheck` is the opt-out annotation.
  The package-level `Execute(root)` runs a `*spec.Command` tree for a tool's `main` against
  the process (`os.Args[1:]`, standard streams, working directory, environment) and returns the exit
  code; `ExecuteArgs(env, root, args)` is the same against a given `*spec.Env`, for tests. Both
  validate the tree on every call. Exit codes: 0 success and `--help`, 1 a run error or an invalid
  tree, 2 a command line the tree does not accept or a `spec.UsageError` a run function returns
  (ADR-0015), 130 interrupted (the run's context, derived from
  the `executeArgsCtx` context, done and `context.Canceled`, nothing printed; also a second
  interrupt); 3-125 are registrable. Order, first match wins: 130,
  `spec.Coded` (1 or 3-125), `WithExitCode(code, sentinel)` / `WithExitCodeAs(fn)` in option order,
  2 for a `*cobra.UsageError` or a `spec.UsageError` found by `errors.As`, else 1. 2 is not
  registrable, and `spec.Coded(2)` is ignored except on a command annotated `spec.ExitsTwo`, where
  the first `*spec.CodedError` `errors.As` finds in what its run function or a pre-run hook returns
  exits 2 when its code is 2 (ADR-0043); a post-run hook error stays 1. `spec.ErrAborted` exits 1. The registry is per-`App`, read-only after `New` (a bad code panics there); the
  package-level `Execute` / `ExecuteArgs` have none. Every error is written to stderr as a tree
  (`internal/errrender`, ADR-0011) unless it carries `spec.Reported` (the code is still chosen as
  above; the `invalid command tree` tree, `fmt.Errorf("invalid command tree: %w", err)` with a row per
  defect, is never suppressed). A post-run hook error after a successful run is an opaque
  `*HookError` (exit 1, printed); a pre-run hook error maps like a run error (ADR-0010).
  `WithErrorRenderer[E error](fn func(E) string)` renders an error of type `E` itself: each node of
  the tree is tried by a direct type assertion to `E` (not `errors.As`), the first registered match
  wins and its output replaces the node's whole subtree (first line the row, further lines detail
  rows indented beneath it). An empty string falls back to the default for that node and a nil `fn`
  is ignored. The renderers are per-`App`, read-only after `New`; the package-level `Execute` /
  `ExecuteArgs` have none. Three sites write to stderr: the run error and the invalid-tree error
  (both with the App's renderers), and a failed `os.Getwd` in `Execute` before any run (default
  rendering only). Errors are always written on the calling goroutine.
  `spec.Env.Interrupts` drives interruption (`execute.go`): the first value only cancels the run's
  context, which every hook and run function receives, and the error the run then returns is mapped
  by the order above (rule 1 reads the run's context, so a run returning `context.Canceled` exits
  130 silently; any other error keeps its code and is printed). The second returns 130 at once and
  abandons the run, which may still run its PostRun hooks and write to the Env's streams. Nil runs `cobra.Run` inline with
  no goroutine; otherwise one watcher goroutine and one run goroutine, both joined on every path
  but the abandoning one. `ExecuteArgs` registers no OS signal handler; `Execute` and
  `App.Execute` register SIGINT and SIGTERM once, in `executeProcess`, forward them as `Interrupts`
  values and unregister on return. A test injects its own `chan struct{}`.
- `internal/errrender` — `Render(w, tool, err, renderers)` prints the tree. The summary line is
  `<tool>: <outermost layer's own text>` (no prefix for an empty tool); each inner `%w` layer is a
  `→` row and each error of an `errors.Join` a `•` row, indented two spaces per depth; always UTF-8,
  no colour. A layer's own text is its message with `": "+child.Error()` cut off the end. Transparent
  (message equals the child's, e.g. `spec.CodedError`): skipped. Opaque (child's text is not a
  suffix, or a nil child): the whole message is one row and the walk stops. Empty own text: dropped.
  A multi-child node is a join only when its message is the newline-join of the children's;
  otherwise (a `fmt.Errorf` with several `%w`) it is opaque. A bare join has the summary `N errors`
  and a join of one renders as that child. `*cobra.UsageError` is a flat leaf, so a usage error stays
  `tool: greet: unknown flag: --bogus`.
- `internal/cobra` — the only code that imports cobra. `Run(ctx, env, root, args, Config)` builds a
  fresh cobra tree per execution from a validated `*spec.Command`, so one tree may run any number of
  times, concurrently. `Config` carries the per-run `Output` resolver, the `PreRun` / `PostRun`
  hooks as plain funcs and the `Completion` switch for cobra's `completion` command; each invocation names the flags `pflag` reports `Changed` with
  `spec.ExplicitFlags`; a post-run error after a successful run is a `*HookError`, never a
  `*UsageError`.
- `WithPathsLayout(paths.Layout)` makes every directory the App resolves (the `WithConfig`
  directory) follow one layout on every OS (ADR-0039); an invalid layout is an invalid command tree.
  `PathsLayoutFrom(ctx)` returns it to run functions and hooks, `LayoutDefault` outside an App.
  The adapter dispatches `spec.Command.Aliases` through cobra's aliases and enforces
  `spec.Command.FlagGroups` after parsing as `*cobra.UsageError` (exit 2), counting a flag as set
  only when pflag reports it `Changed`.
- `buildinfo` — `Read()` returns an `Info` (version, commit, date, Go version, OS, arch). `Info.IsDev`
  delegates to `cli/spec/version`. `Info.String()` is the one-line text form; `Info.MarshalJSON()` is the
  JSON object without `schema`; `command/version` writes it with `spec.WriteJSON(inv.Env.Stdout, 1, info)`,
  which adds `schema` first and indents. The keys are pinned by
  `buildinfo/testdata/version-json.golden` (`speccheck.AssertJSONKeys`, `SPECCHECK_UPDATE=1`
  rewrites it). Adding a key keeps `schema`; renaming, removing or retyping a key increments it.
- `command/version` — `New(info, opts...)` returns the `*spec.Command` for `version`, annotated
  `spec.SkipUpdateCheck`. By default it has a local (not inherited) `--json` flag, OR'd with
  `inv.Output.Format() == spec.FormatJSON`;
  `WithOutputJSON()` declares none and reads `inv.Output.JSON()`, for a root with an inherited
  `--json` (a descendant flag of the same name makes the tree invalid).

- `command/config` — `New(Options[T])` returns the `config` group (ADR-0017); a leaf package that
  never imports `cli` or a CLI framework. `ctx.go` holds `With` / `From`, the context accessors
  keyed per `T`. `path` prints the path (JSON `{path, exists}`), `validate` merges defaults < file <
  overlay without env, reports problems at file:line, names both files in the error when an overlay
  is present and lists each file it covered on stderr on success, `show` prints a header naming each
  layer (defaults, file, overlay, env) and key / value / origin of the full stack from the context
  (`ErrNotLoaded` without one; JSON keeps `path` and adds `layers [{name, path}]`), `edit` edits a
  copy in a `.edit-*` directory beside the file and replaces the file at 0600 only when the copy
  validates (user file only, so it cannot see a problem that appears only once the overlay is
  merged; `path` is the user file too), with a `re-edit? [Y/n]` prompt; editor `$VISUAL` then
  `$EDITOR`, via `Options.Editor` in tests, else the default launcher, which needs `*os.File` stdio.
  `path`, `validate` and `edit` carry `SkipConfig`; `show` does not. JSON follows
  `inv.Output.Format()` (no flag of its own), so `show --json` needs `WithJSON` or `WithOutput`.
  Errors are plain (exit 1), including the non-terminal refusal of `edit`: the usage-error type is
  in `internal/cobra`.
- `logging` — `Setup(Options) (Result, error)` builds the `slog` logger (text or JSON handler,
  level, writer) and installs it as `slog.Default`; `Result` holds the `Logger` and the
  `*RedactingWriter` beneath it. One redactor, from `Options.Redaction` (`Redaction{Prefixes,
  Headers}`, added to the baseline), serves a handler wrapper (message and attributes, any group
  depth) and `RedactingWriter` (line-buffered, 64 KiB cap with a 256-byte trailing window, a final
  line without newline held until `Flush`/`Close`; each line is read by its shape, not the log format: a line that is valid JSON
  (first non-space byte `{` or `[`) ends a header value at the closing unescaped quote and replaces
  a non-string value of a header key, at any depth, with `"[REDACTED]"`, any other
  line runs it to end of line and also matches `"Name": value`; a header name matches whole, so
  `X-Cookie` is not `Cookie`, and under JSON a base64 string in an encoded `slog.Any` value, a byte
  slice at any depth, is checked as its bytes, as is a byte array the encoder writes as decimal
  bytes (not one a `MarshalJSON`/`MarshalText` of its type or element type writes), which becomes
  the redacted bytes as a JSON string, and under text is a byte slice or array nested in a
  `slog.Any` value, which `%+v` writes as decimal bytes and which becomes the redacted bytes quoted). `ParseLevel(s)` reads `debug|info|warn|error` in any letter case.
  A leaf package that never imports `cli`; `cli.WithLogging` drives it from the flags.
- `logging/logtest` (`go.vipengele.org/cli/core/logging/logtest`) — a non-redacting capture handler
  and assertions for tests. `logtest.New()` returns a `*Recorder` (an `slog.Handler`) whose
  `Records()` return flattened `Record{Level, Message, Attrs}` (group keys dot-joined, e.g.
  `http.status`); `RequireRecord(t, level, message, attrs)` and `RequireNone(t, level)` assert on
  them. It is never the installed logger: redaction is asserted through `Setup`'s writer
  (`Options.Writer`), not through the recorder.
- `edit` replaces the file with `Replace` from `go.vipengele.org/cli/state`, which chmods, syncs and
  renames the validated copy and syncs the directory.

## Gotchas

- Link-time values: `buildinfo.version`, `commit` and `date` are set with `-X` and must stay
  uninitialised package-level `string` variables that `Read` references. The linker ignores any
  other `-X` silently. `buildinfo/ldflags_test.go` builds a real binary
  (`buildinfo/testdata/ldflagsmain`) to prove it, so that test needs the `go` command.
- Cobra lives only in `internal/cobra`, imported under the alias `spf`; the depguard rule in
  `.golangci.yml` fails any import of `github.com/spf13/cobra` elsewhere. `cli/spec` is cobra-free.
  The same file confines `golang.org/x/term` to `cli/spec/terminal`.
- Commands are `cli/spec` data. Flags are read through typed handles (`asJSON.Get(inv)`) built inside
  the command's constructor: `gochecknoglobals` is on, so there are no package-level handles, and a
  package-level variable needs a justified `//nolint`.
- Sibling edges: `go.mod` requires `go.vipengele.org/cli/spec`, `go.vipengele.org/config` and
  `go.vipengele.org/commons` (indirect, because spec imports it), each with a version-less
  directory `replace` (`../spec`, `../../config`, `../../commons`) while they are developed together (ADR-0006). The main module ignores a
  dependency's `replace`, which is why commons is listed here.
- Error output is pinned by golden files under `testdata/render/*.golden` (`render_golden_test.go`).
  Regenerate with `go test -update`; the `-update` flag is registered in `TestMain`
  (`execute_test.go`), so a test binary without that `TestMain` does not know it.
- A command writes its result with `inv.Data` (stdout) and everything about the run with the
  `inv.Info`/`Success`/`Warning`/`Error`/`Detail` helpers (stderr), so `--json` stdout stays a clean
  document; `message_test.go` pins it (ADR-0013).
- An `ExecuteArgs` test passes a fake `Env` (buffers, a fake `LookupEnv`, a `t.TempDir` `WorkDir`).
  A real environment variable set with `t.Setenv` is invisible to `Run`, which reads only
  `Env.LookupEnv`.
- `ExecuteArgs` fills a nil `Env.Terminal` on its own copy with `terminal.Detect` over the `Env`
  streams; a supplied `Terminal` is kept and the caller's `Env` is not mutated. A real file is
  probed and buffers are not terminals, so a test that needs a terminal sets `Env.Terminal`.
  Colour is decided per stream, stdout and stderr each by `spec.ColorAllowed` (`output.go`); the
  first rule that applies wins: `--no-color` off; `NO_COLOR` or `<EnvPrefix>_NO_COLOR` non-empty
  off; `FORCE_COLOR` non-empty and not `"0"` on; `TERM=dumb` off; otherwise on exactly when
  `env.IsTerminal` of that stream is true. Package-level `Execute` / `ExecuteArgs` have no flag and
  no identity, so they read no prefixed variable.
