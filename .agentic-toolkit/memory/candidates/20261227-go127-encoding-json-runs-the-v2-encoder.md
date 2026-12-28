---
about: "Go 1.27 builds encoding/json from its v2_*.go files, because the jsonv2 experiment is on by default, so encode.go is not the encoder jsonschema has to match"
saw:
  - source/jsonschema/fields.go
  - source/jsonschema/types.go
---

In GOROOT of Go 1.27.5, `encoding/json/encode.go` carries `//go:build !goexperiment.jsonv2` and
`v2_encode.go` carries `//go:build goexperiment.jsonv2`. `internal/buildcfg/exp.go` has `JSONv2: true` in the
baseline, and `go list -f '{{.GoFiles}}' encoding/json` prints only the `v2_*.go` files.

So `structFields` (`source/jsonschema/fields.go`) and `field.canBeNull` (`source/jsonschema/types.go`) describe
what `encoding/json/v2/fields.go` (field list, `IsZero` lookup) and `v2/arshal_default.go` (`isLegacyEmpty`) do
under the v1 options. The two encoders agree on both today: `IsZero` is looked up on the value, then on its
pointer, whether or not the value is addressable.
