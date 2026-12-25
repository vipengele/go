# `filestore` reads named files through a seam, and its S3 adapter signs its own requests

Status: accepted. It applies ADR-0060
(`0060-an-adapter-lives-with-the-project-it-adapts-as-a-nested-module.md`) (an adapter is a nested
project of the project it adapts), ADR-0040 (time is injected), ADR-0051
(`0051-libraries-take-only-a-redacting-logger-from-commons-logging.md`) (a library that logs takes a
Redacting logger) and ADR-0052 (a plain `Config` with `config` and `doc` tags, credentials never in
it).

A service reads named files, such as a document that says which services may call it, from a store and
keeps them current without a restart. `go.vipengele.org/filestore`, the project `source/filestore`, holds the
`Store` seam, a polling `Cache` over any store, an in-memory store and the conformance suite every store
runs. `go.vipengele.org/filestore/s3`, the nested project `source/filestore/s3`, is the first store, for any
S3-compatible object store, which includes Cloudflare R2.

## The rules

- **A seam that knows no content.** A **Store** reads a named file and returns its bytes and a version (an
  ETag), reads conditionally against a version, and lists the names under a prefix. A name the store does not
  hold is `ErrNotFound`.
- **The cache is driven by its caller.** `Load(ctx)` reads every registered file once and returns the error
  that says which file has no good copy; `Run(ctx)` blocks, refreshing on the interval until `ctx` ends. The
  library starts no context and no goroutine, and requires no `daemon`; a consumer wraps `Run` in a
  Runner when it has one. The wait is `clock.Sleep` of an injected **Clock**.
- **The store is authoritative, and a copy a hook rejected is never served.** At `Load` the store's content
  passes the hook and is served. When the store cannot be read, the copy on local disk takes its place, passes
  the hook and is served with a WARN; with neither, `Load` fails.
- **A rejection at `Load` falls back too.** A version the hook refuses at `Load` is logged at ERROR and the
  disk copy takes its place, as it does for an unreadable store.
- **A rejected version is remembered.** The cache keeps the version it last saw apart from the version it
  serves, and reads conditionally against the first, so a version the hook refused costs one request per
  interval, runs the hook once and logs once.
- **A missing file registered by name keeps its last good copy.** Not found is a failed refresh like any
  other, so deleting a file a service names never empties what it runs on.
- **A file under a prefix that the listing omits is revoked.** A name tracked through a prefix, and not
  registered by name, that a successful listing of every registered prefix covering it omits stops being
  served and its disk copy is deleted, at `Load` and in every round of `Run`. A revoked document is then
  never served again from disk after a restart during a store outage, and the directory holds only what
  the store still lists. A listing that fails revokes nothing under its prefix; a listing that comes back
  empty, from a wrong or emptied bucket, revokes everything under it. Revocation is visible through `Get`
  alone, which reports the file absent, and no hook runs: a `Hook` validates versions, and a consumer
  reads state through `Get`.
- **The disk copy is the cache's own.** A temp file in the target directory, synced and renamed over it, in a
  directory the caller names, one file per name, named by the hex SHA-256 of the name with the name stored
  in the file, so a name from a bucket cannot name a path and any name length fits a path component. A missing or corrupt file is skipped.
- **The S3 adapter signs its own requests.** It sends GET and ListObjectsV2 through an
  `*httpclient.Client`, signed with Signature Version 4, and requires nothing outside `filestore`,
  `httpclient`, `commons` and the standard library. Endpoint, region, bucket and addressing style are a `Config`;
  credentials are options and are never in it or in a record.

## Considered options

- **A core project and an adapter beside it** (`filestore/core`, `filestore/s3`, the shape of ADR-0055). One
  more project that exists only to hold the name; ADR-0060's nesting gives the seam the short path.
- **`aws-sdk-go-v2` or `minio-go`.** Each brings a large dependency graph, its own credential and
  environment lookup and its own HTTP stack and retries, which have to be switched off to apply ADR-0055's
  rules, for three read-only calls.
- **The cache as a daemon Runner.** Every user would resolve `daemon`, with `update` and `httpserver`.
- **The disk copy through `cli/state`.** It would bring a YAML library into every consumer.
- **Serving the disk copy before the store.** A restart could serve a revoked document for up to one interval.
- **Keeping the last copy of every missing file, prefix or not.** A deleted file under a prefix would keep its
  disk copy forever, be served again after a restart during a store outage, and the directory would grow
  without bound.
- **A removal callback or a tombstone `Hook` call on revocation.** A `Hook` stays a validator of versions,
  and a consumer reads state through `Get`.

## Consequences

- **Two new projects** need the entries ADR-0047 and ADR-0053 list, and `filestore` is tagged `v0.0.0` by hand
  before `filestore/s3` requires it.
- **We own SigV4.** The signer is checked against AWS's published test vectors, and a CI job runs the
  conformance suite and the cache against a self-hosted S3-compatible server in a container, the only check
  that a real server accepts what is signed, keys with a space or non-ASCII characters included.
- **A second store** (another object store, a directory) is one more nested project that runs the same suite.
