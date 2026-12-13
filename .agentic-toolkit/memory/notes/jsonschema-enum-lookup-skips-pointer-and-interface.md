---
name: jsonschema-enum-lookup-skips-pointer-and-interface
kind: gotcha
description: jsonschema looks up JSONSchemaEnum on the value type only and returns early for pointer and interface kinds, because MethodByName on *T also finds T's value methods.
anchors:
  - path: source/jsonschema/enum.go
    blob: cd6cf38b4c87
  - path: source/jsonschema/types.go
    blob: e7ac9802aa70
confidence: verified
---

`enumSchema` (`source/jsonschema/enum.go:27-30`) returns early for `reflect.Pointer` and `reflect.Interface`:
a pointer's method set includes `T`'s methods, so without the guard a pointer to an enum would be refused
as "not of string kind" (`:40`). A pointer-receiver declaration is found via `reflect.PointerTo(t)`
(`:34`) and refused with a reason, never ignored.

`canBeNull` (`source/jsonschema/types.go:38`) is false for a slice or map that has a marshaler, since
`encoding/json` calls the marshaler on a nil one and only a nil pointer is written as `null`.
