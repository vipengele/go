---
about: "filestore/s3 does not re-sign a followed redirect, so a real server refuses it"
saw:
  - "reviewing the S3 store"
---

`source/filestore/s3/store.go` (`signingFilter`) signs at `httpclient.OrderAttempt`, above the
redirect handling of `net/http`. A followed redirect carries the signature of the first URL, so a
307 to another path, such as a wrong-region answer, ends in `SignatureDoesNotMatch`.
