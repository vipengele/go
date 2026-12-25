---
about: "the location jsonschema gives a refused property name shares storage with later locations and is wrong"
saw:
  - source/httpserver/openapi/schema.go
---

Of a `kind.PropertyNames` error only the length of `InstanceLocation` can be trusted. Finding the object by
walking the body for the refused name lists valid objects that hold the same name. `nameRule` (schema.go)
replaces `propertyNames` with an extension whose `AddError` copies the location; a vocabulary, the documented way
to an extension, also changes the metaschema that schemas are judged by.
