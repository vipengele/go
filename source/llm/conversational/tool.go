package conversational

import (
	"bytes"
	"context"
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"unicode"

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
	Content []Content
}

// Tool is a ToolSpec and the handler that runs it. Build one with NewTool; a Tool is immutable.
type Tool struct {
	spec ToolSpec
	run  func(ctx context.Context, input json.RawMessage) ([]Content, bool)
}

// NewTool returns the tool name, whose input is the JSON of In. The schema is generated once, here, from
// In, with its top level "type": "object" as providers require; NewTool fails when it cannot be generated,
// when In is not a JSON object, when fn is nil, or when name does not match ^[a-zA-Z0-9_-]{1,64}$.
//
// The input must be a JSON object, an empty input counting as {}. The tool answers an input that is not a
// valid JSON document, that gives a top-level field of the schema under a spelling differing only in case,
// or that lacks a field the schema lists under its top-level "required" with an error result; a field
// present as null counts as present, and of a key given twice the last value counts. Other schema
// constraints (types of nested fields, ranges, patterns) are checked by the handler. The tool decodes the
// input into In before calling fn. Input that is not an object or does not decode is answered with an
// error result naming the field at fault, never quoting the input. An error from
// fn is answered with an error result holding the error's text, so that text is the handler's own output
// to the model.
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
	var top struct {
		Required   []string                   `json:"required"`
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(schema, &top); err != nil {
		return Tool{}, fmt.Errorf("conversational: tool %q: %w", name, err)
	}
	names := slices.Collect(maps.Keys(top.Properties))
	for _, name := range top.Required {
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	exact := make(map[string]bool, len(names))
	folded := make(map[string]string, len(names))
	for _, name := range names {
		exact[name] = true
		if _, ok := folded[foldKey(name)]; !ok {
			folded[foldKey(name)] = name
		}
	}
	decoded := plainStruct(reflect.TypeFor[In]())
	run := func(ctx context.Context, input json.RawMessage) ([]Content, bool) {
		var in In
		if len(input) == 0 {
			input = json.RawMessage(`{}`)
		}
		if trimmed := bytes.TrimLeft(input, " \t\r\n"); len(trimmed) == 0 || trimmed[0] != '{' {
			return []Content{Text{Text: "invalid input: expected an object"}}, true
		}
		if !json.Valid(input) {
			return []Content{Text{Text: "invalid input: not a valid JSON document"}}, true
		}
		last, spelling, err := scanFields(input, exact, folded)
		if err != nil {
			return []Content{Text{Text: decodeError(err)}}, true
		}
		if msg := checkFields(spelling, top.Required, last); msg != "" {
			return []Content{Text{Text: msg}}, true
		}
		if decoded {
			if input, err = json.Marshal(last); err != nil {
				return []Content{Text{Text: decodeError(err)}}, true
			}
		}
		if err := json.Unmarshal(input, &in); err != nil {
			return []Content{Text{Text: decodeError(err)}}, true
		}
		res, err := fn(ctx, in)
		if err != nil {
			return []Content{Text{Text: err.Error()}}, true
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

// decodeError describes why the input did not decode by the field at fault and the type it expects, never
// by the input itself, which the model wrote and may quote anything.
func decodeError(err error) string {
	var typ *json.UnmarshalTypeError
	if errors.As(err, &typ) {
		if typ.Field == "" {
			return fmt.Sprintf("invalid input: expected %s", typ.Type)
		}
		return fmt.Sprintf("invalid input: field %q: expected %s", typ.Field, typ.Type)
	}
	return "invalid input: not a valid JSON document"
}

// scanFields reads the top-level keys of the input object, a valid JSON document, and returns the last value
// of each key named in exact, the schema's property and required names, and the lowest schema name that a
// key matches only case-insensitively through folded, the same names by their foldKey, or "". The values of
// other keys are read into one reused buffer and not kept, so the result is bounded by the schema's names.
// The names come from the schema, never from the input.
func scanFields(input []byte, exact map[string]bool, folded map[string]string) (map[string]json.RawMessage, string, error) {
	dec := json.NewDecoder(bytes.NewReader(input))
	if _, err := dec.Token(); err != nil {
		return nil, "", err
	}
	last := make(map[string]json.RawMessage)
	spelling := ""
	var skip json.RawMessage
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, "", err
		}
		key, _ := tok.(string)
		if exact[key] {
			var value json.RawMessage
			if err := dec.Decode(&value); err != nil {
				return nil, "", err
			}
			last[key] = value
			continue
		}
		if name, ok := folded[foldKey(key)]; ok && (spelling == "" || name < spelling) {
			spelling = name
		}
		if err := dec.Decode(&skip); err != nil {
			return nil, "", err
		}
	}
	return last, spelling, nil
}

// checkFields returns the error text for the first problem scanFields found, or "" when there is none. A
// key that matches a schema name only case-insensitively, reported as spelling, is an error, since
// encoding/json would match the key to the field case-insensitively while the presence check reads exact
// keys. Otherwise it names the required fields absent from last, in the order of required.
func checkFields(spelling string, required []string, last map[string]json.RawMessage) string {
	if spelling != "" {
		return "invalid input: field " + strconv.Quote(spelling) + " is given under another spelling"
	}
	var missing []string
	for _, name := range required {
		if _, ok := last[name]; !ok {
			missing = append(missing, "missing field "+strconv.Quote(name))
		}
	}
	if len(missing) == 0 {
		return ""
	}
	return "invalid input: " + strings.Join(missing, ", ")
}

// plainStruct reports whether t, behind any pointers, is a struct that encoding/json decodes field by
// field, with no json.Unmarshaler or encoding.TextUnmarshaler of its own. Such a type reads only the keys
// of its schema, so it is decoded from the last value of each schema field alone; any other type, a map
// or a type that decodes itself, is decoded from the whole input.
func plainStruct(t reflect.Type) bool {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	unmarshaler := reflect.TypeFor[json.Unmarshaler]()
	text := reflect.TypeFor[encoding.TextUnmarshaler]()
	p := reflect.PointerTo(t)
	return t.Kind() == reflect.Struct && !p.Implements(unmarshaler) && !p.Implements(text)
}

// foldKey maps each rune of s to the smallest rune of its unicode.SimpleFold orbit, so two strings have the
// same key exactly when strings.EqualFold reports them equal.
func foldKey(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		low := r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			low = min(low, f)
		}
		b.WriteRune(low)
	}
	return b.String()
}

// resultContent copies a handler's content without cacheable marks, or reports an error result when it
// holds anything but Text and Image.
func resultContent(res Result) ([]Content, bool) {
	out := make([]Content, 0, len(res.Content))
	for _, c := range res.Content {
		switch v := c.(type) {
		case Text:
			out = append(out, Text{Text: v.Text})
		case Image:
			out = append(out, Image{MediaType: v.MediaType, Data: v.Data})
		default:
			return []Content{Text{Text: "the tool returned content other than text and images"}}, true
		}
	}
	return out, false
}
