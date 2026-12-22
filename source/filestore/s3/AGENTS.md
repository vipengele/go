# filestore/s3

Module `go.vipengele.org/filestore/s3`, directory `source/filestore/s3`, tag
`source/filestore/s3/vX.Y.Z`: a project nested inside `filestore` (ADR-0060), whose module leaves
this directory out. It adapts an S3-compatible object store, Cloudflare R2 included, to
`filestore.Store` (ADR-0061). Read `doc.go` first.

It requires `go.vipengele.org/filestore`, `go.vipengele.org/httpclient` and
`go.vipengele.org/commons` at their tags, built against their directories through `go.work`;
`filestore` never requires it.

## Commands (run from `source/filestore/s3`)

```bash
go build ./...
go vet ./...
go test -race -shuffle=on ./...
gofmt -l .
golangci-lint run
go mod tidy
```

## Gotchas

- Requests are signed by this module's own Signature Version 4 code: no cloud SDK and no other
  third-party module (ADR-0061). `depguard` in `.golangci.yml` allows the standard library,
  `filestore`, `httpclient` and `commons`, nothing else.
- `s3test` is an in-process S3-compatible server that verifies signatures; the tests run the store
  against it.
- The `TestServer*` tests run the store against a real server and skip unless the four
  `S3_TEST_*` variables are set; the header of `testdata/compose.yaml` has the commands. The
  `test-s3` job of `ci-test.yml` names each of them.
- The server image digest is written in both `testdata/compose.yaml` and the `test-s3` job of
  `ci-test.yml`; no updater reads either, so change them together by hand. The `filestore-s3`
  component of `.lydite/components.yml` starts the same compose service.
- Credentials are options, never part of the `Config` and never in a log record.
- An error from an S3 response carries its status and error code, never the rest of the body: a
  signature refusal quotes the access key ID and the request.
- `List` fails on a 200 that is not a `ListBucketResult`: read as empty, it would make a `Cache`
  revoke every file under the prefix. `Read` does not report `NoSuchBucket` as
  `filestore.ErrNotFound`, so a missing bucket names itself in the error.
- The signer covers only headers that nothing changes after signing (`isSigned` in
  `internal/sigv4`). The signing Filter sits at `httpclient.OrderAttempt`, so each retry is signed
  anew, on a clone of the request.
