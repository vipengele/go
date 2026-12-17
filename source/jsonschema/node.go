package jsonschema

import (
	"bytes"
	"encoding/json"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

const schemaURI = "https://json-schema.org/draft/2020-12/schema"

// bound is an integer limit held exactly: a float64 cannot represent every
// 64-bit integer, so a signed limit is an int64 and an unsigned one a uint64.
type bound struct {
	unsigned bool
	i        int64
	u        uint64
}

func signedBound(v int64) *bound { return &bound{i: v} }

func unsignedBound(v uint64) *bound { return &bound{unsigned: true, u: v} }

func (b *bound) literal() string {
	if b.unsigned {
		return strconv.FormatUint(b.u, 10)
	}
	return strconv.FormatInt(b.i, 10)
}

// property is one named entry of a schema's properties, kept in the order the
// struct writes it.
type property struct {
	name   string
	schema *schema
}

// def is a named entry of the document's $defs.
type def struct {
	name string
	typ  reflect.Type
	// path is the Go field path at which the type was first met.
	path string
	body *schema
}

// schema is one JSON Schema object. Its fields are the keywords the emitter
// writes, and members writes them in a fixed order.
type schema struct {
	// description is the annotation a field's description tag gives its
	// property. It is the first member, ahead of the keywords that shape the
	// value, and on a $ref it sits beside the reference.
	description          string
	types                []string
	format               string
	enum                 []string
	contentEncoding      string
	pattern              string
	minimum              *bound
	maximum              *bound
	items                *schema
	minItems             *int
	maxItems             *int
	properties           []property
	required             []string
	propertyNames        *schema
	additionalProperties *schema
	anyOf                []*schema
	ref                  *def
	// raw is a compact JSON object a Schemer returned. It stands for the whole
	// schema, and its members are written in the order it holds them.
	raw json.RawMessage
}

// document is a complete schema: the dialect, the root and the $defs.
type document struct {
	root *schema
	defs []*def
}

type member struct {
	key string
	val any
}

// object is a JSON object whose members keep the order they are listed in.
type object []member

type array []any

func quote(s string) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	// A string always encodes.
	_ = enc.Encode(s)
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
}

func writeValue(buf *bytes.Buffer, v any) {
	switch v := v.(type) {
	case string:
		buf.Write(quote(v))
	case int:
		buf.WriteString(strconv.Itoa(v))
	case literal:
		buf.WriteString(string(v))
	case []string:
		a := make(array, len(v))
		for i, s := range v {
			a[i] = s
		}
		writeValue(buf, a)
	case array:
		buf.WriteByte('[')
		for i, e := range v {
			if i > 0 {
				buf.WriteByte(',')
			}
			writeValue(buf, e)
		}
		buf.WriteByte(']')
	case object:
		buf.Write(v.compact())
	}
}

// literal is a number written exactly as given.
type literal string

func (o object) compact() []byte {
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, m := range o {
		if i > 0 {
			buf.WriteByte(',')
		}
		buf.Write(quote(m.key))
		buf.WriteByte(':')
		writeValue(&buf, m.val)
	}
	buf.WriteByte('}')
	return buf.Bytes()
}

// MarshalJSON lets json.Encoder indent the object without reordering it.
func (o object) MarshalJSON() ([]byte, error) { return o.compact(), nil }

func (s *schema) members() object {
	if s.raw != nil {
		m := rawMembers(s.raw)
		if s.description == "" {
			return m
		}
		// The field's description replaces one the raw schema holds.
		out := object{{"description", s.description}}
		for _, rm := range m {
			if rm.key != "description" {
				out = append(out, rm)
			}
		}
		return out
	}
	var m object
	if s.description != "" {
		m = append(m, member{"description", s.description})
	}
	switch len(s.types) {
	case 0:
	case 1:
		m = append(m, member{"type", s.types[0]})
	default:
		m = append(m, member{"type", s.types})
	}
	if len(s.enum) > 0 {
		m = append(m, member{"enum", s.enum})
	}
	if s.format != "" {
		m = append(m, member{"format", s.format})
	}
	if s.contentEncoding != "" {
		m = append(m, member{"contentEncoding", s.contentEncoding})
	}
	if s.pattern != "" {
		m = append(m, member{"pattern", s.pattern})
	}
	if s.minimum != nil {
		m = append(m, member{"minimum", literal(s.minimum.literal())})
	}
	if s.maximum != nil {
		m = append(m, member{"maximum", literal(s.maximum.literal())})
	}
	if s.items != nil {
		m = append(m, member{"items", s.items.members()})
	}
	if s.minItems != nil {
		m = append(m, member{"minItems", *s.minItems})
	}
	if s.maxItems != nil {
		m = append(m, member{"maxItems", *s.maxItems})
	}
	if len(s.properties) > 0 {
		props := make(object, len(s.properties))
		for i, p := range s.properties {
			props[i] = member{p.name, p.schema.members()}
		}
		m = append(m, member{"properties", props})
	}
	if len(s.required) > 0 {
		m = append(m, member{"required", s.required})
	}
	if s.propertyNames != nil {
		m = append(m, member{"propertyNames", s.propertyNames.members()})
	}
	if s.additionalProperties != nil {
		m = append(m, member{"additionalProperties", s.additionalProperties.members()})
	}
	if len(s.anyOf) > 0 {
		alts := make(array, len(s.anyOf))
		for i, a := range s.anyOf {
			alts[i] = a.members()
		}
		m = append(m, member{"anyOf", alts})
	}
	if s.ref != nil {
		m = append(m, member{"$ref", "#/$defs/" + s.ref.name})
	}
	return m
}

// encode writes the document indented by two spaces, with one trailing
// newline and no HTML escaping. $defs are sorted by name, and no map is
// iterated, so the bytes depend on the document alone.
func (d document) encode() ([]byte, error) {
	doc := object{{"$schema", schemaURI}}
	doc = append(doc, d.root.members()...)
	if len(d.defs) > 0 {
		sorted := append([]*def(nil), d.defs...)
		slices.SortFunc(sorted, func(a, b *def) int { return strings.Compare(a.name, b.name) })
		defs := make(object, len(sorted))
		for i, df := range sorted {
			defs[i] = member{df.name, df.body.members()}
		}
		doc = append(doc, member{"$defs", defs})
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(doc); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
