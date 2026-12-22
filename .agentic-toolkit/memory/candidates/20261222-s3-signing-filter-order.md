---
about: "filestore/s3 signs at httpclient.OrderAttempt on a clone, and signs only headers nothing changes afterwards"
saw:
  - "implementing the S3 store"
---

`source/filestore/s3/store.go` (`signingFilter`) runs at `httpclient.OrderAttempt`, not `OrderAuth`:
`OrderAuth` sits outside the retry Filter, so a retried request would reuse an ageing `X-Amz-Date`.
It signs a clone, because `sigv4.Sign` rewrites the URL and headers in place.
`source/filestore/s3/internal/sigv4/sigv4.go` (`isSigned`) lists only headers that net/http and
httpclient leave alone after signing; `If-None-Match` is sent unsigned.
