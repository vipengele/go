// Package envelope writes the JSON output envelope of ADR-0014: one flat JSON object whose first
// key is "schema", an integer that versions the shape of the keys after it, followed by the
// writer's own keys in the same object.
//
// [Write] marshals a value, puts "schema" in front of its keys, indents the object by two spaces
// and ends it with a newline:
//
//	err := envelope.Write(os.Stdout, 1, struct {
//		Version string `json:"version"`
//	}{Version: "v1.0.0"})
//
// writes
//
//	{
//	  "schema": 1,
//	  "version": "v1.0.0"
//	}
//
// Adding a key is a compatible change and keeps the schema; renaming, removing or retyping a key
// increments it. A reader that ignores unknown keys survives every compatible change, and
// whitespace is not part of the contract. Write refuses a value that is not an object, a schema
// below 1, and a value that carries a "schema" key of its own, so a caller cannot omit the schema
// or set it twice.
package envelope
