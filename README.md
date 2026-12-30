# vipengele/go

The Go libraries of the vipengele platform: reusable modules for building Go services and
command-line tools. The repo holds **projects**, each a self-contained Go module under
`source/<project>/`, at any depth. A project is released alone, by its own tag
`source/<project>/vX.Y.Z`
([ADR-0001](docs/adr/0001-each-project-is-a-go-module-released-by-its-own-prefixed-tag.md)),
which [toleo](https://github.com/pedromvgomes/toleo) creates when the release pull request
`toleo release` opens merges
([ADR-0053](docs/adr/0053-projects-are-released-by-toleo.md)).

| Project | Module path |
|---------|-------------|
| [`source/cli/core`](source/cli/core) | `go.vipengele.org/cli/core` |
| [`source/cli/spec`](source/cli/spec) | `go.vipengele.org/cli/spec` |
| [`source/update`](source/update) | `go.vipengele.org/update` |
| [`source/daemon`](source/daemon) | `go.vipengele.org/daemon` |
| [`source/daemon/telemetry`](source/daemon/telemetry) | `go.vipengele.org/daemon/telemetry` |
| [`source/commons`](source/commons) | `go.vipengele.org/commons` |
| [`source/config`](source/config) | `go.vipengele.org/config` |
| [`source/cli/state`](source/cli/state) | `go.vipengele.org/cli/state` |
| [`source/filelock`](source/filelock) | `go.vipengele.org/filelock` |
| [`source/filestore`](source/filestore) | `go.vipengele.org/filestore` |
| [`source/filestore/s3`](source/filestore/s3) | `go.vipengele.org/filestore/s3` |
| [`source/jsonschema`](source/jsonschema) | `go.vipengele.org/jsonschema` |
| [`source/keychain`](source/keychain) | `go.vipengele.org/keychain` |
| [`source/oauth`](source/oauth) | `go.vipengele.org/oauth` |
| [`source/httpclient`](source/httpclient) | `go.vipengele.org/httpclient` |
| [`source/httpclient/telemetry`](source/httpclient/telemetry) | `go.vipengele.org/httpclient/telemetry` |
| [`source/github`](source/github) | `go.vipengele.org/github` |
| [`source/httpserver`](source/httpserver) | `go.vipengele.org/httpserver` |
| [`source/httpserver/telemetry`](source/httpserver/telemetry) | `go.vipengele.org/httpserver/telemetry` |
| [`source/httpserver/openapi`](source/httpserver/openapi) | `go.vipengele.org/httpserver/openapi` |
| [`source/postgres`](source/postgres) | `go.vipengele.org/postgres` |
| [`source/postgres/telemetry`](source/postgres/telemetry) | `go.vipengele.org/postgres/telemetry` |
| [`source/resilience`](source/resilience) | `go.vipengele.org/resilience` |
| [`source/telemetry/core`](source/telemetry/core) | `go.vipengele.org/telemetry/core` |
| [`source/jobs/core`](source/jobs/core) | `go.vipengele.org/jobs/core` |
| [`source/ai/core`](source/ai/core) | `go.vipengele.org/ai/core` |
| [`source/ai/agent/core`](source/ai/agent/core) | `go.vipengele.org/ai/agent/core` |
| [`source/ai/conversational/core`](source/ai/conversational/core) | `go.vipengele.org/ai/conversational/core` |
| [`source/ai/anthropic`](source/ai/anthropic) | `go.vipengele.org/ai/anthropic` |
| [`source/host`](source/host) | `go.vipengele.org/host` |
| [`source/examples/greet`](source/examples/greet) | `go.vipengele.org/examples/greet`, an example tool the [consumer guide](docs/guide/consumer.md) quotes; never tagged, not for `go get` |

A project's module path is `go.vipengele.org/<project>`, which needs the Go release its `go`
directive names, a patch release of Go 1.27, or a later one. An older Go works only when the go command
may download that toolchain:

```sh
go get go.vipengele.org/<project>@latest
```

To build a command-line tool on `cli/core`, `cli/spec`, `config` and `update`, from its first
command to its signed releases, follow the [consumer guide](docs/guide/consumer.md).

## Develop

Work happens inside a project's directory:

```sh
cd source/<project>
go build ./...
go test -race ./...
golangci-lint run
```

A project requires a sibling at one of the sibling's tags and never replaces it; the root `go.work`
lists every project, so a change to a project and a sibling it requires builds together, in one
pull request, locally and in CI. A sibling with no tag yet is required at `v0.0.0`, a tag pushed by
hand on `main` first. `toleo release` opens the release pull request, which moves each dependent's
`require` to the sibling's planned version; merging it releases them, a sibling before its
dependents ([ADR-0053](docs/adr/0053-projects-are-released-by-toleo.md)).

## Add a project

1. `mkdir source/<project> && cd source/<project> && go mod init go.vipengele.org/<project>`
2. Add a component to [`.lydite/components.yml`](.lydite/components.yml), a `gomod` entry to
   [`.gt-repo.yaml`](.gt-repo.yaml), a module to [`.toleo.yaml`](.toleo.yaml), a `use` line to
   `go.work` and a row to the table at the top of this file.
3. Run `gt repo sync` and `toleo repo sync`.
4. Merge the new `go.mod`, then add the project to `go.vipengele.org`: a pull request to
   [vipengele/go-vanity](https://github.com/vipengele/go-vanity) adds its entry to
   `configuration/registry.yaml`, and merging it deploys the change. Release the project only after
   that; a release's announce waits for `go.vipengele.org` to answer and stops without the entry
   ([ADR-0047](docs/adr/0047-go-vipengele-org-is-served-by-go-vanity.md)). Before another project
   requires it, push the tag `source/<project>/v0.0.0` on `main`.

## Licence

[MIT](LICENSE)
