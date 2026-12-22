---
about: "Under Go 1.27 encoding/json also writes a value by MarshalJSONTo and AppendText, so a reflection walk that skips self-marshaling types must list all four interfaces"
saw:
  - source/commons/logging/redact.go
---

`marshals` in `source/commons/logging/redact.go` checks `jsonv2.MarshalerTo`, `json.Marshaler`,
`encoding.TextAppender` and `encoding.TextMarshaler`. Checking only `MarshalJSON` and `MarshalText`
makes the walk read the fields of a value the encoder writes by its method.
