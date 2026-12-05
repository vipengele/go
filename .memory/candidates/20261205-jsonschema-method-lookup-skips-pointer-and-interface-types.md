---
about: "jsonschema looks up JSONSchemaEnum on the value type only and skips pointer and interface kinds, because reflect's MethodByName on *T finds T's value methods"
saw:
  - source/jsonschema/enum.go
  - source/jsonschema/types.go
  - source/jsonschema/schemer.go
---

`enumSchema` in `source/jsonschema/enum.go` returns early for `reflect.Pointer` and `reflect.Interface`
types: `MethodByName` on `*T` reports the methods of `T` as well, so without the guard a pointer to
an enum would be refused as "not of string kind". A pointer-receiver `JSONSchemaEnum` is found by
looking in `reflect.PointerTo(t)` and is refused with a reason, never ignored.

`canBeNull` in `source/jsonschema/types.go` is false for a slice or map that has a marshaler, since
`encoding/json` calls the marshaler on a nil one and only a nil pointer is written as `null`.
`source/jsonschema/schemer.go` calls `JSONSchema` on `reflect.New(t)` so a value or pointer receiver
both work, and turns a panic on the zero value into an `*Error`.
