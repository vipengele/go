---
about: "encoding/json returns the error of a field's own UnmarshalJSON or UnmarshalText unchanged, so an UnmarshalTypeError's Field can be relative to that field, or empty, and never proves which input field is at fault"
saw:
  - source/ai/conversational/core/tool.go
  - source/ai/conversational/core/tool_test.go
---

With Go 1.27.5, `json.Unmarshal` adds no path to an error a field's own decoder returns. A `time.Time` that
refuses its text gives a bare `*time.ParseError`, which names no field. A decoder that returns the error of
an inner `json.Unmarshal` gives a `*json.UnmarshalTypeError` whose `Field` starts at the inner value:
`{"span":{"from":1}}` reports `from`, and a decoder of a plain string reports an empty `Field`.

So `decodeError` (`source/ai/conversational/core/tool.go`) finds the field by decoding each top-level member
alone (`refusedMember`), takes the error of the first that fails, and uses its path and type only when the path starts at that member. `TestToolRunNamesTheFieldOfARefusedValue` (`source/ai/conversational/core/tool_test.go`) holds the cases.
Nested members are not decoded alone: a type that decodes itself may refuse a part only because the others are
missing.
