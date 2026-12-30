# Architecture

Read this before moving a project or package boundary, adding a dependency between projects or adding a
project. Terms in bold are defined in [CONTEXT.md](../CONTEXT.md), and the reasons are in [adr/](adr/).

## Overview

This repository holds the Go libraries of the vipengele platform, for building services and command-line
tools. Each **Project** is a Go module of its own, released alone, so an application takes only the
dependencies it needs. The projects join in the application: a library does not know which others it is
used with, and the application passes it the logger, the clock and the HTTP client it should use.

## Code map

Everything is under `source/`, and a project's path there is its module path under `go.vipengele.org/`.
An arrow is a direct dependency; `commons`, which most projects require, is left out.

```mermaid
flowchart LR
  core[cli/core] --> spec[cli/spec]
  core --> state[cli/state]
  core --> config
  core --> host
  update --> spec
  update --> state
  update --> filelock
  daemon --> update
  daemon --> httpserver
  daemon --> host
  daemon --> spec
  daemon --> state
  daemon --> filelock
  httpserver --> host
  openapi[httpserver/openapi] --> httpserver
  host --> config
  httpclient --> resilience
  github --> httpclient
  github --> resilience
  oauth --> httpclient
  s3[filestore/s3] --> filestore
  s3 --> httpclient
  anthropic[ai/anthropic] --> conv[ai/conversational/core]
  anthropic --> httpclient
  anthropic --> ai[ai/core]
  conv --> ai
  conv --> jsonschema
```

| Project | Purpose | Requires, of its siblings |
|---|---|---|
| `commons` | what any project may use: clock, execution and security contexts, redaction, logging, the JSON envelope | none |
| `cli/spec` | commands, flags and output as plain data; platform paths | `commons` |
| `cli/core` | the **App** that runs those commands, alone or as a task of a `host` | `cli/spec`, `cli/state`, `config`, `host`, `commons` |
| `cli/state`, `filelock`, `config`, `jsonschema` | atomic state files, file locks, layered configuration, schemas from Go types | none |
| `update` | self-update: find, verify, extract and install a release; render the install script | `cli/spec`, `cli/state`, `filelock`, `commons` |
| `daemon` | what a daemon adds to a `host`, service managers, and a daemon's own self-update | `update`, `httpserver`, `host`, `cli/spec`, `cli/state`, `filelock`, `commons` |
| `host` | one lifecycle for the services and tasks of a program | `commons`, `config` |
| `httpserver` | the server kit, with health; runs alone or as a service of a `host` | `host`, `commons` |
| `httpserver/openapi` | the operations of OpenAPI 3.1 documents, served through `httpserver` | `httpserver`, `commons` |
| `httpclient` | the client as a chain of **Filter**s | `resilience`, `commons` |
| `resilience` | retry, circuit breaker, rate limiter, bulkhead, timeout | `commons` |
| `github` | a client for GitHub's API, as a read client and a write client | `httpclient`, `resilience`, `commons` |
| `oauth` | sign a person in to a native app through their browser, and renew the tokens | `httpclient`, `commons` |
| `keychain` | small secrets in the macOS Keychain | none |
| `postgres` | pools for the pooled and direct endpoints, and forward migrations | none |
| `filestore`, `filestore/s3` | named files kept current, and their S3 store | `commons`; the store also `filestore`, `httpclient` |
| `jobs/core` | model, store and waker seams of the jobs group | `commons` |
| `ai/core` | the types every `ai` seam shares: content, prompt, message and its stored form, usage, error, model settings | none |
| `ai/conversational/core`, `ai/anthropic` | the provider-neutral conversation, and its first provider | `ai/core`, `jsonschema`; the provider also `httpclient` |
| `ai/agent/core` | the store contract of a durable agent session | none |
| `telemetry/core` and each `<project>/telemetry` | OpenTelemetry, and the adapter of one project to it | the core `commons`; an adapter also its project and the core, and `daemon`'s also `host` and `httpserver` |
| `examples/greet` | the tool the [consumer guide](guide/consumer.md) quotes; never released | released versions only |

Outside `source/`, `.github/workflows/release-tool.yml` belongs to `update`: tools release through it, and
it is released with that project (ADR-0089).

## Invariants

"Lint" is the `depguard`, `forbidigo` or `gochecknoglobals` rule in the project's `.golangci.yml`.

- **Invariant:** dependencies between projects form no cycle, and no project requires `daemon` except its
  own nested adapter. Code two projects need moves to the lower one. (ADRs 0003 and 0060)
- **Invariant:** `commons` uses the standard library only and requires no sibling. (ADRs 0040 and 0051)
- **Invariant:** cobra is imported only in `cli/core/internal/cobra`. (ADR-0005, lint)
- **Invariant:** `update` and `daemon` do not import `cli/core`; they contribute commands as `cli/spec`
  data. (ADRs 0005 and 0008, lint)
- **Invariant:** the root package of `cli/spec` does no I/O. (`source/cli/spec/doc_test.go`)
- **Invariant:** the adapter to telemetry is the nested project `<project>/telemetry`. It requires the
  project; the project never requires it, so the OpenTelemetry SDK reaches only who asks for it.
  (ADR-0060)
- **Invariant:** an `ai` core imports no provider SDK, and an adapter sends every request through the
  `httpclient` it is given. (ADR-0055, lint for the imports)
- **Invariant:** `postgres` requires pgx and no sibling, and `filestore/s3` no cloud SDK. (ADRs 0050 and
  0061, lint)
- **Invariant:** `keychain` uses the standard library only and requires no sibling, and the one program
  it runs is `/usr/bin/security`, without cgo. (ADR-0102, lint for the imports)
- **Invariant:** `oauth` imports the standard library, `httpclient` and `commons/clock` only, and knows no
  provider. (lint for the imports)
- **Invariant:** `host` requires `commons` and `config` only, never the projects that run under it.
  (ADR-0065, lint)
- **Invariant:** a library that logs takes the **Redacting logger** of `commons/logging`, never a
  `*slog.Logger`; `postgres`, which requires no sibling, is the exception. (ADRs 0050 and 0051)
- **Invariant:** what is sensitive is decided in `commons/redaction` and nowhere else. (ADR-0054)
- **Invariant:** a library starts no context of its own; it takes one from its caller. Entry points and
  test kits are the exceptions, each marked. (`forbidigo` lint)
- **Invariant:** a library keeps no package-level variable. The process's one root context in
  `commons/execctx` and the linker-set build info of `cli/core` are the exceptions, each marked.
  (`gochecknoglobals` lint)
- **Invariant:** a project requires a sibling at a tag, with no `replace`; `go.work` joins them in the
  checkout. (ADR-0053, checked by toleo at release)
- **Invariant:** toleo is the only thing that tags a release. The one tag made by hand is a new project's
  `v0.0.0`. (ADR-0053)
- **Invariant:** a Go library has no mirror repository. Its source repository serves it, through
  `vipengele/go-vanity`.

## Boundaries

| Outside | Where |
|---|---|
| GitHub: its releases and its API | `update`, `github` |
| The operating system's service manager | `daemon/service`, `daemon/systemd` |
| HTTP, in and out | `httpserver`, `httpclient` |
| An OAuth provider, and the person's browser on a loopback port | `oauth` |
| The macOS Keychain | `keychain` |
| Postgres, S3-compatible stores | `postgres`, `filestore/s3` |
| Model providers | `ai/anthropic` |
| An OpenTelemetry collector | `telemetry/core` |

What crosses each, and who is trusted, is in the [threat model](THREAT_MODEL.md).
`go.vipengele.org`, which makes the module paths resolve, is served by another repository,
[vipengele/go-vanity](https://github.com/vipengele/go-vanity) (ADR-0047).

## Cross-cutting concerns

- **Time** is a `clock.Clock` where code sleeps or defers a call, so tests advance it by hand (ADR-0040).
- **Contexts**: every request, command or job run is a unit of work with a **Correlation ID**
  (`commons/execctx`, ADR-0064); who it runs as is `commons/securityctx` (ADR-0095).
- **Output**: a command writes data to standard output and messages to standard error (ADR-0013); JSON
  goes through `commons/envelope` (ADR-0014). Exit codes are part of the interface (ADR-0010).
- **Configuration**: a library takes a plain struct with `config` and `doc` tags; only an application, or
  `cli/core` and `host` for it, loads it with `config`.
- **Testing**: a seam ships its own test kit beside it, such as `storetest`, `daemontest`, `updatetest`
  and `clocktest`; every implementation of a store runs the seam's conformance suite.
- **CI** builds only the projects a change affects, dependents included
  (`.github/actions/changed-projects`).

## What this is not

- Not a place for deployed services or tools in other languages; those have repositories of their own.
  (ADR-0047)
- Not an ORM or a query layer: `postgres` hands back the pgx pool. (ADR-0050)
