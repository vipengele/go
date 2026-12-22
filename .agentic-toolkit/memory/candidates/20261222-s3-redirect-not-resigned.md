---
about: "filestore/s3 does not re-sign a followed redirect, so a real server refuses it"
saw:
  - "reviewing the S3 store"
---

`source/filestore/s3/store.go` (`signingFilter`) signs at `httpclient.OrderAttempt`, above the
redirect handling of `net/http`, so a followed redirect is not signed again. Only a redirect that
keeps the same authority and changes the path carries the first URL's signature and ends in
`SignatureDoesNotMatch`. A redirect to another host, such as a wrong-region answer naming another
endpoint, is refused with `*httpclient.RedirectHostError` under the default `RedirectPolicy`, or
arrives without `Authorization` under `AllowOtherHosts`. Another port or scheme on the same host is
another authority too, so the followed redirect arrives without `Authorization`.
