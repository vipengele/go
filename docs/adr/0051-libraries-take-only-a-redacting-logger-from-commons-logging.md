# Libraries take only a redacting logger, and it lives in `commons/logging`

Status: accepted. It supersedes the placement of the redactor in
`0018-logging-is-an-opt-in-app-option.md`, whose flags, levels, redaction rules and hook order stand.
`0054-redaction-rules-live-in-commons-redaction-and-logging-is-an-adapter.md` supersedes the placement of
the redactor, its rules and the redacting writer decided here, which now live in `commons/redaction`; the
rule that libraries take only a Redacting logger stands.
It amends the logger option of `0084-the-http-server-kit-has-a-fixed-middleware-order-and-pluggable-auth.md` and of `0049-httpserver-is-a-project-of-its-own-and-owns-the-serve-lifecycle-and-health.md`
and supersedes the clause of `0048-httpclient-is-a-project-of-its-own.md` that `httpclient` reports
through no logging project.

ADR-0018 says a logger built by `cli.WithLogging()` always redacts, and no option skips it. That holds
for one constructor. `httpserver` and `daemon` accept any `*slog.Logger`, so a service that is not built
on `cli/core` hands them a logger that redacts nothing, and the redactor cannot be reached without
`cli/core` and its CLI framework. A guarantee that depends on the consumer choosing the right
constructor is a convention. Records also leave the machine now, for a telemetry exporter, which makes
the gap a disclosure and not only a noisy terminal.

## The rule

- **One home.** The Redacting logger moves from `cli/core/logging` to the package `commons/logging`; the
  redactor, its rules and the redacting writer live in `commons/redaction` (ADR-0054). `commons` is standard-library only and requires no sibling, and every
  project may require it. There is one implementation of redaction in the platform. `commons/logging`
  declares its own text and JSON format type and imports nothing from `cli/spec`; `cli/core` maps the
  `spec.Format` it resolves from `--log-format` onto it. The test recorder `logtest` moves with it.
- **A redacting logger type.** `commons/logging` builds a **Redacting logger** from a destination
  writer, a format, a level and a `redaction.Redaction`. It keeps both layers of ADR-0018, the redacting handler and the
  `redaction.Writer` beneath it. Raw and subprocess output goes through a `RedactingWriter` with the
  rules of the logger, one per stream. Its `*slog.Logger`
  is not exported: nothing returns the plain logger, so nothing that holds a Redacting logger can write
  unredacted.
- **A handler form has one layer.** A Redacting logger can also be built around an existing
  `slog.Handler`. It then has the handler layer only, because the writer beneath an arbitrary handler is
  not known, and the documentation says so.
- **A downstream handler.** A Redacting logger accepts extra handlers that receive each record after it
  has been redacted, given when it is built or added later, since a tool builds its logger before it
  has loaded the configuration that decides on telemetry. The telemetry log exporter is one. A handler
  added this way never sees an unredacted attribute, and redacting a record that is already redacted
  changes nothing, because the default logger may sit over a `slog` default that is redacting already.
- **Libraries take the type.** `cli/core`, `httpserver`, `daemon` with its `selfupdate` package, and
  `resilience`'s `SlogListener` take a Redacting logger and no longer a `*slog.Logger`. `httpclient` takes one too, and logs through it (ADR-0048's clause that it
  reports through no logging project no longer holds). A library given no logger uses
  `logging.Default()`, a Redacting logger with the zero `redaction.Redaction` over whatever `slog` default is
  installed when it logs, so the behaviour of a library that logged through `slog.Default()` is kept;
  `httpserver`, which discards without a logger, keeps discarding.
- **The application decides the rules, once.** What is redacted is the `Redaction` the application
  builds its logger with (ADR-0018: opt-in rule sets, no rule every `Redaction` carries). A library
  never adds or removes a rule. Its records are redacted by the rules of the logger it is given, or,
  given none, by those of the `slog` default: `logging.Default()` redacts nothing itself, and its
  records are redacted when the application has installed a redacting default. The process default
  that `cli/core/logging.Setup` installs is a plain `slog.Logger` over the redacting handler, so
  under `cli.WithLogging()` a library given no logger is redacted by the App's rules, from
  `HTTP().Identity()` up. A service that installs no redacting default and passes no logger gets
  its records unredacted.
- **Compatibility.** The change is breaking at `v0` for `cli/core`, `httpserver`, `daemon` and
  `resilience`, and adds a package to `commons`.

## Considered options

- **Leave the redactor in `cli/core`.** A service that is not a CLI tool has no redaction.
- **A project of its own.** A second module for a standard-library-only package, with a second version
  to track, when `commons` already holds that kind of package.
- **Wrap an existing `*slog.Logger`.** It cannot place a writer under a destination it does not own, so
  the backstop layer of ADR-0018 would be lost.
- **A baseline that `logging.Default()` always redacts.** It would decide for every application
  which keys are secrets, and a library's records would follow rules the application never chose.
  The guarantee is instead the type: a library writes only through a Redacting logger, whose rules
  the application sets.
- **A second set of rules in the telemetry project.** The two copies drift, and an attribute redacted
  on standard error could still reach the collector.
- **`telemetry/core` requiring `cli/core/logging`.** Every telemetry consumer would resolve the CLI
  framework to redact a record.

## Consequences

- Request and body logging of the HTTP client and server (their own Features) log through this type.
- `cli/core`'s `LoggerFrom` returns the Redacting logger. Raw output uses its `Logger.RedactingWriter`
  over `env.Stderr`, one per stream, closed by its owner.
- Redaction of bodies is a separate library (the redaction Feature) that the request logging calls.
