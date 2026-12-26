# Logging is an opt-in App option

Status: accepted. It builds on `0073-pre-run-hooks-return-the-context.md` and on
`0013-stdout-carries-data-stderr-carries-messages.md`, whose quiet it follows.
`0065-a-host-runs-hosted-services-and-tasks-and-a-daemon-is-a-group-of-them.md`
amends it for a program under a Host, whose logging step configures logging. What follows is an
`App` run by `Execute` or `ExecuteArgs`.

A tool built on `cli.App` passes `cli.WithLogging()` and gets the process-wide `slog` logger
configured from the command line by two inherited flags, `--log-level` and `--log-format`. Without
the option the App declares neither flag and installs no logger. The logger itself is built by the
public package `go.vipengele.org/cli/core/logging`.

## Decisions

- **Flags.** `--log-level` takes debug, info, warn or error in any letter case. `--log-format` takes
  `text` or `json`, the spellings of `--output`, and is `text` when not given. Both are inherited by
  every command, after the standard flags.
- **Required options.** `WithLogging` needs `WithVerbose` and `WithQuiet`, because the level follows
  them. Without either, the command tree is invalid and every execution fails before a run function.
- **Level.** The default is info. `-v` is debug and `-q` is error: `slog` has no level above error
  that writes nothing, and error matches quiet in ADR-0013, where quiet leaves errors and data.
- **One source of the level.** `--log-level` together with `-v` or `-q` is a usage error that exits
  2. The conflict is found by whether a flag was set, not by its value, so `--log-level=info -v`
  conflicts. An unknown level or format is a usage error too.
- **Usage errors.** They are the internal usage error type of `internal/cobra`, not
  `spec.UsageError`: that type is for a run function that needs a prompt, and its text reads
  "requires interactive input".
- **Setup.** `logging.Setup(opts)` returns a `Result` and an error: it builds the logger, calls
  `slog.SetDefault` and returns the logger with the redacting writer beneath it. The hook stores
  both in the context (ADR-0073), where `cli.LoggerFrom(ctx)` and `cli.LogWriterFrom(ctx)` read
  them.
- **Two redaction layers, one redactor.** Logging always installs a redacting `slog.Handler` and a
  redacting `io.Writer` beneath it, built from one shared redactor. No option or constructor skips
  either: the writer is the backstop for text that reaches the destination without passing the
  handler.
- **Rules are opt-in rule sets.** A `commons/redaction.Redaction` is an immutable value built from
  `redaction.NewRedaction()`, whose zero value redacts nothing, by the rule sets `HTTP` (the keys
  Authorization, Proxy-Authorization, Cookie and Set-Cookie, and the values `Bearer <token>` and
  `Basic <token>`, the scheme in any letter case), `Identity`, `Health` and `Payment`, and the rules
  a tool names with `Keys`, `Prefixes` and `Pattern`. `Redaction.With` merges two. There is no rule
  that every Redaction carries; `logging.New`, `logging.Wrap` and `logging.Default()` redact only
  what they are given.
- **The App's default.** The logger of `WithLogging()` starts from
  `redaction.NewRedaction().HTTP().Identity()`: HTTP credentials and personal identity data, the
  secrets a command-line tool most often meets. `WithLogging()` alone is valid.
- **Additions.** A tool adds with `cli.WithRedaction(r)`, which merges `r` into the default and
  cannot remove from it. The option may be given more than once, and the rules of every call apply.
  `WithRedaction` without `WithLogging` is an invalid command tree.
- **Markers.** A rule of a rule set or of `Pattern` writes a typed marker, `[REDACTED:<tag>]`, such
  as `[REDACTED:credential]` for the HTTP rules or `[REDACTED:ssn]`, so a reader sees what kind of
  secret was there; a rule of `Keys` or `Prefixes` writes `[REDACTED]`. `[REDACTED]` below stands
  for either.
- **Matching.** A prefix followed by a run of `[A-Za-z0-9_+/=.~-]` becomes the prefix followed by
  its marker; a bare prefix is left alone. A key matches normalised, in any letter case and ignoring
  `_`, `-`, `'`, spaces and camelCase boundaries, so `date_of_birth` and `dateOfBirth` are one key,
  by attribute key at any group depth, or as `Name: value` in text, the name whole: after the start
  of the line, a quote or a byte that is neither a word character nor `-`, or inside a JSON string
  the escape `\n`, `\r` or `\t`, so `X-Authorization: v` is not the key Authorization. The
  `Identity` keys that are ordinary words (`address`, `zip`, `phone`, `mobile`, `telephone`) match
  as `Name: value` in text only after the start of the line, a line break, a JSON escape or a byte that is
  neither a word character, `-` nor white space, with any white space between, so
  `IP address: 10.0.0.1` keeps its value; as attribute keys and JSON object keys they match as
  every key does. A qualified compound (`shipping address`, `home phone`, `zip code`) matches as
  every key does, so `Shipping address: 1 Main St` is redacted; the qualifier list is closed, so
  `Recipient address:` and `Emergency phone:` after a word keep their values, and IP, MAC, listen,
  bind, remote and server addresses are deliberately not keys. A value pattern, such as a US social security number or a card number with a
  valid Luhn digit, is redacted in messages, string values and the lines of the writer. The email
  pattern skips a match `://` precedes, and a match a colon follows when its local part is exactly
  `git` or the text after the colon starts an scp path (a `/` within 256 bytes with only letters, digits
  and `._~-` before it): the SSH remote `git@github.com:`, the scp remotes `deploy@host.example.com:/srv/app` and
  `deploy@host.example.com:org/repo.git`, and the URL user. Any other address before a colon, as in
  `alice@corp.com: password reset` or `alice@corp.com:primary;path=/inbox`, is redacted. Residuals: a
  non-git SSH refusal such as `alice@server.example.com: Permission denied` loses its user@host; an
  address whose local part is `git` is never redacted before a colon; `alice@corp.com:pass/word` and
  `alice@corp.com:notes/2024` are kept, read as a path; an scp target with no slash
  (`deploy@host.example.com:file.txt`) is redacted, as is a first path segment 256 bytes or longer, or holding
  `+`, `%`, `@` or a non-ASCII byte. Under the JSON
  format, a string in an encoded `slog.Any` value that is the base64 form of bytes, as
  `encoding/json` writes a byte slice at any depth, is replaced by those bytes, redacted, when they
  hold a secret, and a byte array, which `encoding/json` writes as a JSON array of its decimal
  byte values unless a `MarshalJSON` or `MarshalText` of its type or element type writes it, is
  checked as its bytes, and when they hold a secret that array is replaced by those bytes,
  redacted, as a JSON string. Under the text format, a byte slice or byte array inside a `slog.Any` value, which
  `%+v` writes as its decimal byte values, is checked as its bytes, and when they hold a secret its
  decimal form is replaced by those bytes, redacted, as a quoted string. Each line is read by its own shape, whatever the
  log format: a whole line that is valid JSON (it starts with `{` or `[`) is read as JSON, where a
  key value ends at the closing unescaped quote, and the value of a key that is an array,
  an object, a number, a boolean or null becomes the string `"[REDACTED]"`, so the line stays valid
  JSON; any other line is
  read as text, where the value runs to end of line and the quoted form `"Name": value` also
  matches. A line written in pieces, past the 64 KiB cap or by a flush, takes its shape from the
  bytes held when its first piece is written: JSON when they are a whole JSON line or start with
  `{` and are the start of a JSON document, every token well formed; text otherwise, so a line
  that only starts with `{`, such as a Go `%+v` dump, never has a key value end at a quote.
- **Shape, not format, selects the pattern.** The writer also carries raw and subprocess output,
  which is not in the format the logger was given.
- **Writer scope.** Only the log writer is redacted, plus that same writer exposed by
  `cli.LogWriterFrom(ctx)` for raw or subprocess output. `Env.Stderr`, error rendering, `inv.Info`
  and the other message helpers, and the cobra error stream are untouched: wrapping `Env.Stderr`
  would hide the `*os.File` the editor launcher needs (ADR-0017) and change the golden-pinned error
  output and ADR-0013's streams.
- **Buffering.** The writer is line-buffered with a 64 KiB cap and a 256-byte trailing window kept
  on overflow. A final line without a newline is held until `Flush` or `Close`, or until the run ends, when the
  App flushes it on the run's own goroutine. A run abandoned on a second interrupt flushes when
  that run ends, never earlier, so the flush cannot race a write. In a run hosted by a `host.Host`
  each call of `cli.LogWriterFrom(ctx)` returns a redacting writer of its own over the stderr of the
  command, for one stream. Its caller closes it, because only the caller knows when the stream ends.
- **One default per process.** The default is process-wide, so executions that overlap in one
  process, of one App or of two, share the logger installed last, and a record written through the
  default may go to the stderr of another execution. Code that needs the logger of its own
  execution reads it with `cli.LoggerFrom`. A per-execution default is not possible: `slog` holds a
  single one.
- **Writer.** The records go to the stderr of the App's resolved `Env`, not to `os.Stderr`, so a
  test that substitutes the `Env` reads them.
- **Format.** `logging.Options.Format` is `spec.Format`, the type `--output` resolves to, so there is
  one notion of text and JSON.
- **Hook order.** The hook is chained after the `WithConfig` hook and before every `WithPreRun`
  hook. Loading the configuration therefore cannot log, and a configuration file cannot set the
  level, which only the command line does.

## Considered options

- **A counter flag, `-vv` for debug.** `-v` is a boolean of `WithVerbose` that the output mode also
  reads, and a counter would change its type for every tool that takes the option.
- **`-q` as warn.** Quiet means errors and data (ADR-0013), and warn would let records through that
  quiet suppresses everywhere else.
- **A return-only `Setup`, with no `SetDefault`.** Libraries a tool imports log through the `slog`
  default, and a logger only the hook's context carries would never reach them.
- **Letting `-q --log-level debug` through, by last flag wins or by a precedence.** Command line
  order is not visible after parsing and a precedence would have to be learnt, so setting a level
  twice is refused.
- **`WithLogging(opts...)` carrying the redaction.** Redaction is a separate `WithRedaction`, so
  `WithLogging()` stays argument-free and valid alone.
- **A tool-only rule set with no default in `cli/core`.** A tool that forgot to list
  `Authorization` or `Bearer` would log tokens, so `WithLogging()` starts from `HTTP().Identity()`.
- **An always-on baseline in every `Redaction`.** A fixed set of header names in every Redaction,
  `commons/logging`'s included, decides for every service which keys are secrets, gives a caller no
  way to build a logger that redacts nothing or something else, and writes one untyped marker for
  every kind of secret. The rules are opt-in rule sets instead, and the App supplies its default.
- **Wrapping `Env.Stderr`.** It would break the editor launcher, which needs the raw `*os.File`
  (ADR-0017), and change the golden-pinned error output and the streams of ADR-0013.
