---
about: "the versitygw posix backend cannot exercise keys such as a//b, so only s3test covers them"
saw:
  - "adding the test-s3 job"
---

`source/filestore/s3/testdata/compose.yaml` runs versitygw with its posix backend, which maps
object keys to file paths: `a//b`, `../up` and `trailing/` are not exercised against it. Only
`TestKeysRoundTrip` in `source/filestore/s3/store_test.go`, over `s3test`, covers them.
