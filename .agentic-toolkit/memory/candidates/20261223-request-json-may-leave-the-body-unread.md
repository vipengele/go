---
about: "httpclient logs only response.body_size for a Request.JSON response whose end it never read"
saw: ["source/httpclient/terminals.go and source/httpclient/logbody.go"]
---

A logged body is whole only when io.EOF was seen or the bytes read equal Content-Length
(`source/httpclient/logbody.go`, `loggedBody.attrs`). `Request.JSON`
(`source/httpclient/terminals.go`) stops at the end of the value it decodes, so a chunked or HTTP/2
response without a Content-Length can be logged as its size alone.
