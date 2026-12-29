---
about: "httpclient refuses a relative request path holding a . or .. segment"
saw:
  - source/httpclient/request.go
---
resolveURL (source/httpclient/request.go) rejects any decoded `.` or `..` segment of a relative
request before it is sent, so a caller building a path from an escaped value needs no dot check of
its own; an empty segment is not covered (see pathSegment in source/github/labels_write.go).
