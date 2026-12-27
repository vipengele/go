package conversational

import (
	"bytes"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"go.vipengele.org/ai/core"
	"go.vipengele.org/jsonschema"
)

// ToolSpec describes a tool to the model: its name, a description and the JSON Schema of its input.
// Uncached marks a tool that may vary between requests, so it follows the cacheable ones; the zero value is
// cacheable.
type ToolSpec struct {
	Name        string
	Description string
	Uncached    bool
	schema      json.RawMessage
}

// Schema returns a copy of the JSON Schema document of the tool's input.
func (s ToolSpec) Schema() json.RawMessage { return bytes.Clone(s.schema) }

// Result is what a tool hands back to the model: Text and Image content only. ToolSet.Execute turns a
// Result holding any other content into an error result, and drops the cacheable mark of every block, since
// the mark belongs to the ToolResult.
type Result struct {
	Content []ai.Content
}

// Tool is a ToolSpec and the handler that runs it. Build one with NewTool; a Tool is immutable.
type Tool struct {
	spec ToolSpec
	run  func(ctx context.Context, input json.RawMessage) ([]ai.Content, bool)
}

// NewTool returns the tool name, whose input is the JSON of In. The schema is generated once, here, from
// In, with its top level "type": "object" as providers require; NewTool fails when it cannot be generated,
// when In is not a JSON object, when fn is nil, or when name does not match ^[a-zA-Z0-9_-]{1,64}$.
//
// The input must be a JSON object, an empty input counting as {}; required fields and other schema
// constraints are checked by the handler. The tool decodes the input into In before calling fn. Input that
// is not an object or does not decode is answered with an error result naming the field at fault when one
// can be told, never quoting a value of the input. An error from fn is answered with an error result
// holding the error's text, so that text is the handler's own output to the model.
func NewTool[In any](name, description string, fn func(ctx context.Context, in In) (Result, error)) (Tool, error) {
	if !validToolName(name) {
		return Tool{}, fmt.Errorf("conversational: tool name %q does not match ^[a-zA-Z0-9_-]{1,64}$", name)
	}
	if fn == nil {
		return Tool{}, fmt.Errorf("conversational: tool %q has no handler", name)
	}
	schema, err := jsonschema.For[In]()
	if err != nil {
		return Tool{}, fmt.Errorf("conversational: tool %q: %w", name, err)
	}
	schema, ok := objectSchema(schema)
	if !ok {
		return Tool{}, fmt.Errorf("conversational: tool %q: the input schema is not an object", name)
	}
	run := func(ctx context.Context, input json.RawMessage) ([]ai.Content, bool) {
		var in In
		if len(input) == 0 {
			input = json.RawMessage(`{}`)
		}
		if trimmed := bytes.TrimLeft(input, " \t\r\n"); len(trimmed) == 0 || trimmed[0] != '{' {
			return []ai.Content{ai.Text{Text: "invalid input: expected an object"}}, true
		}
		if err := json.Unmarshal(input, &in); err != nil {
			return []ai.Content{ai.Text{Text: decodeError[In](input, err)}}, true
		}
		res, err := fn(ctx, in)
		if err != nil {
			return []ai.Content{ai.Text{Text: err.Error()}}, true
		}
		return resultContent(res)
	}
	return Tool{spec: ToolSpec{Name: name, Description: description, schema: schema}, run: run}, nil
}

// Spec returns the tool's description to the model.
func (t Tool) Spec() ToolSpec { return t.spec }

// Uncached returns a copy of the tool marked uncached.
func (t Tool) Uncached() Tool {
	t.spec.Uncached = true
	return t
}

// objectSchema returns the schema document with the definition its top-level $ref names copied into the
// top level, and reports whether that top level is "type": "object". jsonschema refers a named type to its
// entry in $defs, and a provider reads the type of the input from the top level alone. $defs stays whole,
// so a recursive type's references to its own entry still resolve.
func objectSchema(schema []byte) (json.RawMessage, bool) {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(schema, &doc); err != nil {
		return nil, false
	}
	if raw, ok := doc["$ref"]; ok {
		var ref string
		var defs map[string]json.RawMessage
		var root map[string]json.RawMessage
		if json.Unmarshal(raw, &ref) != nil || json.Unmarshal(doc["$defs"], &defs) != nil {
			return nil, false
		}
		name, ok := strings.CutPrefix(ref, "#/$defs/")
		if !ok || json.Unmarshal(defs[name], &root) != nil {
			return nil, false
		}
		delete(doc, "$ref")
		maps.Copy(doc, root)
	}
	var typ string
	if json.Unmarshal(doc["type"], &typ) != nil || typ != "object" {
		return nil, false
	}
	out, err := json.Marshal(doc)
	return out, err == nil
}

// validToolName reports whether name matches ^[a-zA-Z0-9_-]{1,64}$.
func validToolName(name string) bool {
	if len(name) == 0 || len(name) > 64 {
		return false
	}
	for _, c := range []byte(name) {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '_', c == '-':
		default:
			return false
		}
	}
	return true
}

// decodeError describes why input did not decode into In by the field at fault and, when known, the type it
// expects. It never holds a value of the input or the text of err, which may quote one.
//
// A field is named only when decoding it alone fails, since a wrong name misleads the model and a general
// answer does not. A type error's Field is a path from where its decoder began, which is not the top of input
// when a field decodes itself, so it is believed only when it starts at such a member; a path from inside a
// member that starts with the member's own name is believed too.
func decodeError[In any](input json.RawMessage, err error) string {
	if !json.Valid(input) {
		return "invalid input: not a valid JSON document"
	}
	refused := refusedMembers[In](input)
	var typ *json.UnmarshalTypeError
	if errors.As(err, &typ) {
		starts := func(name string) bool { return typ.Field == name || strings.HasPrefix(typ.Field, name+".") }
		if slices.ContainsFunc(refused, starts) {
			return fmt.Sprintf("invalid input: field %q: expected %s", typ.Field, typ.Type)
		}
	}
	if len(refused) > 0 {
		return fmt.Sprintf("invalid input: field %q: the value has the wrong format", refused[0])
	}
	return "invalid input: a value has the wrong format"
}

// refusedMembers returns the names of the top-level members of input that do not decode into an In by
// themselves, sorted. A type that decodes itself may refuse a member only because the others are missing, so
// an In that does has none, and a nested object is decoded whole.
func refusedMembers[In any](input json.RawMessage) []string {
	var in In
	if decodesItself(in) || decodesItself(&in) {
		return nil
	}
	var members map[string]json.RawMessage
	_ = json.Unmarshal(input, &members) // input is a valid object, so it always decodes
	var refused []string
	for _, name := range slices.Sorted(maps.Keys(members)) {
		key, _ := json.Marshal(name) // a string always encodes
		if json.Unmarshal(fmt.Appendf(nil, "{%s:%s}", key, members[name]), new(In)) != nil {
			refused = append(refused, name)
		}
	}
	return refused
}

// decodesItself reports whether encoding/json hands v its JSON to decode.
func decodesItself(v any) bool {
	switch v.(type) {
	case json.Unmarshaler, jsonv2.UnmarshalerFrom:
		return true
	}
	return false
}

// resultContent copies a handler's content without cacheable marks, or reports an error result when it
// holds anything but Text and Image.
func resultContent(res Result) ([]ai.Content, bool) {
	out := make([]ai.Content, 0, len(res.Content))
	for _, c := range res.Content {
		switch v := c.(type) {
		case ai.Text:
			out = append(out, ai.Text{Text: v.Text})
		case ai.Image:
			out = append(out, ai.Image{MediaType: v.MediaType, Data: v.Data})
		default:
			return []ai.Content{ai.Text{Text: "the tool returned content other than text and images"}}, true
		}
	}
	return out, false
}
