---
name: update-signature-is-verified-before-checksums-are-parsed
kind: invariant
description: update verifies a minisign signature over the buffered checksums file before parsing it or requesting the archive; update tests must use the test server's own key.
anchors:
  - path: source/update/download.go
    blob: b309173176dd
  - path: source/update/updatetest/server.go
    blob: a4df1f3aa377
  - path: source/update/installscript/script_test.go
    blob: cae0ac88f5d7
  - path: docs/adr/0026-a-release-is-refused-unsigned-unless-the-consumer-opts-out.md
    blob: 594253749d66
confidence: verified
---

`Config.Download` (`source/update/download.go:107-123`) reads the checksums file in full (`fetchBounded`), calls `verifySignature` (`:159`, signature capped at `maxSignatureBytes`, 4 KiB) when keys are set, and only then `parseChecksum` and `fetchArchive`. A hand-built `Selection` with a zero Signature and keys set fails closed with `errNoURL` (`:103`) rather than skipping verification. `Config.Validate` requires exactly one of `TrustedKeys` and `AllowUnsigned` (ADR-0026), so `update.Config{}` fails every operation.

Test seam: every `updatetest.Server` signs with a fresh random key (`signChecksums`, `source/update/updatetest/server.go:260`), so a Config must use `srv.PublicKey()` (`:302`). The installscript harness renders its script before the server exists, so keyed tests use `newSignedHarness` (`installscript/script_test.go:23`), which re-renders with the server's key; plain `newHarness` fails verification.
