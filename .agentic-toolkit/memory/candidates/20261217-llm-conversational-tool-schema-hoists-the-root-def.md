---
about: "jsonschema.For puts a named type behind a top-level $ref with no type, so llm/conversational NewTool hoists the root definition's members to the top level and keeps $defs whole, because a provider reads the input's type from the top level alone"
saw:
  - source/llm/conversational/tool.go
---

`jsonschema.For[In]()` emits `{"$ref": "#/$defs/<Name>", "$defs": {...}}` for any named struct, so the
document has no top-level `"type": "object"`. `NewTool` (`source/llm/conversational/tool.go`) copies
the referenced definition's members into the top level and leaves `$defs` in place, so a recursive
type's own `$ref`s still resolve, and then requires `"type": "object"` of the result. The stored
schema is re-marshalled through a map, so it is compact with sorted keys, not byte-identical to
jsonschema's output.
