# An adapter lives with the project it adapts, as a nested module

Status: accepted. It supersedes these parts of `0004-projects-nest-and-take-vanity-module-paths.md`:
the sentence "A project directory contains no other `go.mod`, so a project never encloses another".
It supersedes these parts of
`0052-telemetry-is-a-group-of-projects-a-core-and-one-adapter-per-sibling.md`: the rule "A grouping
directory", the naming of the adapters as `telemetry/httpserver`, `telemetry/httpclient`,
`telemetry/postgres` and `telemetry/daemon` in its rules and consequences, and the premise that
`source/telemetry` holds an adapter per sibling. The rest of both stands.

A project that wants telemetry needs code that knows both the project's API and the OpenTelemetry
SDK. That code depends on the project, not the other way round, so it lives with the project: the
daemon's adapter is `source/daemon/telemetry`, the module `go.vipengele.org/daemon/telemetry`. The
`telemetry` group holds what every project's adapter shares, `telemetry/core`, and knows no project.

## The rules

- **A project may contain nested projects.** A nested project is a project like any other: a
  directory holding its own `go.mod`, with the module path `go.vipengele.org/<path>` and the tag
  `source/<path>/vX.Y.Z`, where `<path>` is its directory relative to `source/` (`daemon/telemetry`,
  tagged `source/daemon/telemetry/vX.Y.Z`). The enclosing project keeps its own module path and
  tags. The Go command leaves the nested directory out of the enclosing module: out of its `./...`,
  its module zip and the history of its tags. A project directory still contains no `go.mod` that
  is not a project of the repository, so every `go.mod` under `source/` has its `go.work` line,
  `.gt-repo.yaml` entry, `.lydite` component and registry entry. A changed file belongs to the
  project with the longest matching directory, so a change inside `source/daemon/telemetry` selects
  `daemon/telemetry` and its dependents, not `daemon`.
- **The adapter wiring project X to telemetry is `X/telemetry`.** `source/telemetry` is a grouping
  directory holding only `telemetry/core`. A project that gains telemetry adds its own
  `<project>/telemetry` and changes nothing in `telemetry`. The adapter's package is named
  `telemetry`, the last element of its path; it imports `telemetry/core` under the same name, and a
  tool importing both aliases one.
- **The dependency points from the adapter.** `X/telemetry` requires `X`, `telemetry/core` and the
  OpenTelemetry SDK, each at a tag and built against the sibling directories through `go.work`
  (ADR-0053). Neither `X` nor `telemetry/core` requires `X/telemetry`, so `X` stays free of the SDK
  and a tool that never turns telemetry on resolves none of it.

## What stays from ADR-0052

The core and everything it decides stand as written: `telemetry/core` builds a Telemetry from a
plain `Config`; disabled does nothing; no process globals by default, with `SetGlobal` the opt-in
the daemon adapter takes; a collector that is down never fails the service; `Shutdown` flushes
traces, metrics and logs in that order; the `Span` and `Go` helpers; logs reach the exporter only
through the Redacting logger; the adapters use the OpenTelemetry instrumentation and write none of
their own. The daemon decision stands too, under its new name: `daemon` holds the
standard-library-only `WithObserver`, and `daemon/telemetry` exports the `Settings` section and
returns the Runner and the observer when telemetry is enabled.

This decision leaves the provider adapters of `0055-ai-is-a-group-of-projects-a-conversational-core-and-one-adapter-per-provider.md`
where they are: `ai/<provider>` adapts an external provider to the `ai` core and belongs to that
group, the way `telemetry/core` belongs to `telemetry`.

## Considered options

- **Keep `telemetry/<project>`, as ADR-0052 placed it.** `telemetry` would have to know every project
  that wants telemetry, and each project's owner would change another project, its directory and
  its registry namespace, to wire their own code. A project named tomorrow would get a directory in
  `telemetry` it has nothing to do with.
- **The SDK adapter in the project's own module.** `daemon` holding the adapter as a package would
  make every tool built on it resolve the SDK, grpc and protobuf with telemetry off, which ADR-0052
  rejects as "`daemon` requiring `telemetry/core`".
- **`daemon` as a grouping directory, `daemon/core` beside `daemon/telemetry`.** Keeps the rule that
  no project encloses another, but renames every import path and the tag series of `daemon` and of
  each project it would be repeated for, for a layout the Go command already supports.

## Consequences

- **The open adapter work moves.** The HTTP server, HTTP client and Postgres adapters are
  `httpserver/telemetry`, `httpclient/telemetry` and `postgres/telemetry`, not
  `telemetry/httpserver`, `telemetry/httpclient` and `telemetry/postgres`. Issues #401 to #406, which
  wire and release them, and #400, which releases the daemon adapter, name the old placement and need
  their bodies re-detailed.
- **Each nested project is a new project.** It needs the root entries ADR-0047 and ADR-0053 list (its
  `go.work` line, `.gt-repo.yaml` entry, `.lydite` component and `.toleo.yaml` module) and, once its
  `go.mod` is on `main`, its go-vanity registry entry keyed `<path>/telemetry` with
  `dir: source/<path>/telemetry`. go-vanity accepts a key nested under another module's key.
- **The enclosing project's directory is no longer only its own.** A `find` under it reaches the
  nested project's files, so a check that walks a project directory (the Windows-file detection of
  ADR-0030) can select the enclosing project for the nested one's file: an extra run, never a missed
  one. lydite's `--affected` also runs the enclosing component's suite for a change inside the nested
  directory, since it matches by directory.
- **A tag never spans both.** `source/daemon/vX.Y.Z` releases `daemon` without
  `daemon/telemetry`, and `daemon/telemetry` releases on its own tag. Once it is a module of
  `.toleo.yaml`, `defaults.bump_on: all` patches it whenever `daemon` releases.
