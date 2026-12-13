package envelope

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
)

// schemaKey is the key of the envelope's schema version.
const schemaKey = "schema"

// Write writes v to w as one indented JSON object whose first key is "schema", set to schema,
// followed by the keys of v in the order v marshals them, and a trailing newline. A command
// passes its standard output as w.
//
// v must marshal to a JSON object that has no "schema" key of its own, and schema must be 1 or
// more; otherwise Write returns an error and writes nothing. The output is written in one call
// to w, after v is marshalled and checked, so a rejected value never leaves partial output.
func Write(w io.Writer, schema int, v any) error {
	if schema < 1 {
		return fmt.Errorf("envelope: JSON schema %d is not 1 or more", schema)
	}
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("envelope: marshal JSON value: %w", err)
	}
	if err := checkObject(data); err != nil {
		return err
	}

	// json.Marshal writes compact JSON, so data is "{}" or "{" followed by the first key.
	var spliced []byte
	spliced = append(spliced, `{"`+schemaKey+`":`...)
	spliced = strconv.AppendInt(spliced, int64(schema), 10)
	if len(data) > len("{}") {
		spliced = append(spliced, ',')
	}
	spliced = append(spliced, data[1:]...)

	// Indent fails only on invalid JSON or nesting past the depth limit, and checkObject has
	// already accepted every value of spliced at that depth.
	var out bytes.Buffer
	_ = json.Indent(&out, spliced, "", "  ")
	out.WriteByte('\n')
	if _, err := w.Write(out.Bytes()); err != nil {
		return fmt.Errorf("envelope: write JSON: %w", err)
	}
	return nil
}

// checkObject reports an error unless data is a JSON object without a "schema" key.
// Keys are compared after unescaping, so an escaped spelling of "schema" is a "schema" key.
func checkObject(data []byte) error {
	if data[0] != '{' {
		return fmt.Errorf("envelope: JSON value is %s, not an object", describeJSON(data))
	}
	// Each value is skipped into a throwaway RawMessage, one at a time, so no copy of the object
	// is kept. A value nested past encoding/json's depth limit marshals but does not decode, and
	// that is reported rather than passed over.
	dec := json.NewDecoder(bytes.NewReader(data))
	// data opens with '{', so the first token is that delimiter.
	_, _ = dec.Token()
	for dec.More() {
		// json.Marshal writes every key as a string, so the token is a string and reading it
		// cannot fail.
		tok, _ := dec.Token()
		key, _ := tok.(string)
		if key == schemaKey {
			return fmt.Errorf("envelope: JSON value already has a %q key", schemaKey)
		}
		var skipped json.RawMessage
		if err := dec.Decode(&skipped); err != nil {
			return fmt.Errorf("envelope: decode JSON value of %q: %w", key, err)
		}
	}
	return nil
}

// describeJSON names the kind of the JSON value data holds, for an error message.
func describeJSON(data []byte) string {
	switch data[0] {
	case '[':
		return "an array"
	case '"':
		return "a string"
	case 'n':
		return "null"
	case 't', 'f':
		return "a boolean"
	default:
		return "a number"
	}
}
