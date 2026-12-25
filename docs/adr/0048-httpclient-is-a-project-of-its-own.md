# `httpclient` is a project of its own

Status: accepted. It applies ADR-0001 (a project is released alone) and ADR-0004 (a project is a
directory with its own `go.mod` and a vanity module path) to the HTTP client, and leaves
`0041-httpclient-engine-and-transport-seam.md` as it stands: that record decides the Engine and the
Transport seam, this one decides where the code lives.
`0093-httpclient-builds-its-resilience-filters-on-resilience.md` supersedes the rule that `httpclient`
requires no sibling, and `0053-projects-are-released-by-toleo.md` the directory `replace` between
siblings.

`httpclient` is a fluent HTTP client that sends a request through a chain of Filters to an Engine.
It is the project `source/httpclient`, with the module path `go.vipengele.org/httpclient` and the
tag `source/httpclient/vX.Y.Z`. It is not a package of `commons`, `resilience` or any other
project.

## Why a project

A project is the unit that is versioned, released and required (ADR-0001). Code belongs in an
existing project when it shares that project's dependencies, its consumers and its reasons to
release. `httpclient` shares none of the three with a sibling:

- **Dependencies.** `httpclient` requires nothing outside the standard library, and its default
  Engine is `net/http`'s `Transport` (ADR-0041). It reports through no logging or telemetry
  project. A consumer who requires it receives no other module. Placing it in a project that
  requires a sibling would make every consumer of the client resolve that sibling.
- **Consumers.** Whoever needs to send an HTTP request is a consumer of `httpclient`: a tool, a
  service, or another project. A consumer of `resilience` wraps a call of any kind in a policy,
  whatever the call is, and takes no HTTP client with it.
- **Release cadence.** The client changes with HTTP: its Filters, its redirect policy and its
  Engine seam. A release of it carries no change to a sibling, and a release of a sibling
  carries none to it. In one project, a fix in either would be a release of both, and a consumer
  would take a version bump with nothing in it for them.

## The rules

- **`httpclient` is one project at `source/httpclient`.** Its public packages are subdirectories,
  `httpclienttest` among them; everything not meant for consumers is under `internal/`.
- **The project requires no sibling and adds no module dependency** (superseded by ADR-0093 for
  `resilience` and `commons`). A dependency inside it reaches
  every consumer of the client, so a dependency that only some consumers want belongs in a project
  of its own.
- **An Engine other than the default is not part of `httpclient`.** It is an adapter in a project
  of its own at `source/httpengine/<name>`, with the module path
  `go.vipengele.org/httpengine/<name>` (ADR-0041). The adapter requires `httpclient` for the
  Transport it implements; `httpclient` never requires an adapter.

## Considered options

- **A package of `resilience`.** A retry Filter is the HTTP client's closest tie to `resilience`,
  but the tie runs one way: a Filter may use a policy, while a policy knows nothing of HTTP.
  `resilience` requires `commons` for its clock; an HTTP client placed in it would be released
  with every policy change, and its consumers would resolve a project of policies to send a
  request. The two are developed and released separately and may be composed by the caller.
- **A package of `commons`.** `commons` holds what projects share, and a client with its own
  Filters, redirect policy and Engine seam is not that. Projects that require `commons`, such as
  `resilience`, would carry the client with it, and a release of the client would be a release of
  the project they depend on.
- **Bundling the Engine adapters in `httpclient`.** One project would be easier to find and to
  release together, but a dependency of an adapter would reach every consumer of the client,
  including those who use the default Engine. ADR-0041 gives the same reason. The adapters are
  separate projects so that a consumer takes only the Engine they choose.
- **A project for HTTP in general.** No such project exists, and a grouping of the
  client with other HTTP code would give it a reason to release that the client does not have. The
  Engine adapters already have the grouping directory `source/httpengine` for what is built on the
  client.

## Consequences

- A change that spans `httpclient` and a sibling is one pull request, with the sibling required
  at a tag and developed through `go.work` (`0053-projects-are-released-by-toleo.md`).
- A new project needs the entries every project needs: a component in `.lydite/components.yml`, a
  `gomod` entry in `.gt-repo.yaml`, a `use` line in `go.work`, and an entry in vipengele/go-vanity's
  registry before its first release (ADR-0047).
- A consumer of an Engine adapter requires both `go.vipengele.org/httpclient` and
  `go.vipengele.org/httpengine/<name>`, each at its own version.
