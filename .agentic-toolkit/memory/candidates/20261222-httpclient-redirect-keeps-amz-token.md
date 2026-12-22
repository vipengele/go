---
about: "httpclient strips Authorization on a cross-authority redirect but not X-Amz-Security-Token"
saw: "implementing the S3 store"
---

The redirect policy in `source/httpclient` removes `Authorization` when a redirect changes
authority and leaves other credential headers. `source/filestore/s3/store.go` sends
`X-Amz-Security-Token` for temporary credentials, so with `AllowOtherHosts` the token reaches the
other host. A followed redirect also carries the old signature, which a real server refuses.
