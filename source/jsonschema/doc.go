// Package jsonschema generates the JSON Schema (draft 2020-12) of the JSON that encoding/json
// writes for a Go type. The bytes depend only on the type, so a consumer can commit the schema and
// fail its own tests when the file is stale; package [go.vipengele.org/jsonschema/schematest] does
// that check.
//
// [Generate] takes a [reflect.Type] and [For] a type parameter. A type the package does not
// understand fails with an [*Error] holding the type, its Go field path from the root (the root's
// type name, then ".Field", "[]" for an element and "{}" for a map value) and the reason.
// Generation stops at the first error, found in declaration order, and nothing is guessed.
//
// # Output form
//
// The document is indented by two spaces, ends in one newline and escapes no HTML. It holds
// $schema, then the root, then $defs sorted by name. Every defined type with a package path is a
// $def reached by $ref: structs, named strings, named scalars, named slices and maps. Predeclared
// types and unnamed composites are inlined. The root is a $ref to its def, a pointer root is
// dereferenced, a root with no def is inlined beside $schema, and a root is never nullable.
//
// A def is named by its bare type name. When two defs would share a name, each is prefixed with its
// package name (alpha.Thing), and generation fails when the package names collide too. A generic
// instantiation is named by its base name and its arguments' def names (Page[Item]); a "/" never
// appears in a def name.
//
// # Fields
//
// Field names, skipping and embedding follow encoding/json: the json tag names a field, "-" skips
// it, and an embedded struct is flattened by depth, the shallower field and then the tagged field
// winning and an unresolved tie dropping the name. Properties are written in the order
// encoding/json writes them. Only the json and description tags are read; the tag keys of other
// libraries are ignored. A json option other than omitempty and omitzero fails generation, since a typo in a tag
// is not checked at compile time, and so does ",string".
//
// A non-empty description tag is written as the description of the field's property, first among
// its members, whatever the field's type. On a field that refers to a definition it sits beside
// the "$ref", and on a nullable field on the outermost schema. A skipped or unexported field has no
// property, so its tag is ignored, and a promoted field keeps its own description. The tag is read
// for generation only and changes nothing about how the field is encoded.
//
// A field is required unless it is a pointer, carries omitempty or omitzero, or is promoted through
// an embedded pointer, which a nil pointer omits. omitempty does not make a struct, a non-empty
// array or a time.Time optional, since those are always written. omitzero makes any field optional.
//
// # Null
//
// A value encoding/json writes as null accepts null at every position, not only at a field: a
// pointer, slice, map or any, as a field, an element or a map value. A pointer without omitempty is
// optional and nullable; a slice or map without omitempty is required and nullable. omitempty and
// omitzero withhold null where they omit every nil. A pointer to a nil slice, map or pointer is not
// nil itself, so it is written as null and stays nullable, and so does a slice or map with its own
// IsZero under omitzero alone: encoding/json then asks IsZero in place of looking for a nil, and
// the schema allows for either answer, since it is not part of the type. An empty non-nil slice
// under omitzero alone is still written, as []. A nullable named type is an anyOf of its $ref and
// null, a nullable unnamed struct with a promoted JSONSchema an anyOf of that schema and null, and
// a nullable scalar is a type array.
//
// # Scalars and containers
//
// An integer carries the exact range of its type, every unsigned type has a minimum of 0, and int,
// uint and uintptr have no maximum. Floats are numbers. A byte slice, any slice of a uint8 kind
// whose element has no marshaler, is a base64 string; [N]byte is an array of integers. [N]T is an
// array with minItems and maxItems N. any is the empty schema, and a struct is an object with no
// additionalProperties, so it stays open.
//
// A map with dynamic keys is an object whose additionalProperties carry the value's schema. A
// defined string key type adds propertyNames with its $ref, and an integer key adds a propertyNames
// pattern for its decimal form. A map key that is not a string or integer kind fails.
//
// # Enum source
//
// A named string type declares its allowed values by a method, [Enum]: JSONSchemaEnum() []T on the
// value type, returning its own constants in the order the schema lists them. Its $def is
// {"type":"string","enum":[...]}, and every field, element and map key of the type inherits the
// values, so they are declared once. A map keyed by such a type has propertyNames with the type's
// $ref. The list must not be empty or repeat a value, the method must have a value receiver and the
// exact signature, and the type must be of string kind and have no marshaler; each fails
// generation. A required enum field is never valid at its zero value, since "" is not one of the
// values.
//
// # Known types
//
// Four standard-library types, matched by exact type, are inlined with a known schema: time.Time is
// a string with format date-time, time.Duration the int64 integer schema, json.RawMessage the empty
// schema and json.Number a number. A type defined over one of them is not in the table. A pointer to
// one is optional and nullable without omitempty, and time.Time stays required under omitempty.
//
// # Marshalers and Schemer
//
// A type with a json.Marshaler or encoding.TextMarshaler, on its value or its pointer, has a JSON
// form reflection cannot know. Outside the known table it implements [Schemer], JSONSchema()
// json.RawMessage on the type or its pointer, called on the zero value. The result must be a JSON
// object with no $ref or $defs key, except a property named $ref or $defs directly under
// properties. It is compacted and written in its own key order, so the output still depends only on
// the type, and the type stays a named $def holding it. A string-kind type with an Enum source and a
// marshaler still needs JSONSchema, since a marshaler can write something other than the enum's
// strings. A slice or map with a marshaler is not nullable, since its marshaler writes it when nil.
//
// A type whose marshaler has a pointer receiver is described as that marshaler writes it.
// encoding/json calls it only on an addressable value, so the schema does not describe such a type
// as a map value or in a struct marshaled by value.
//
// A type without a marshaler must not implement Schemer: its JSON form is the reflected shape, and
// a second description could only diverge from it. A string-kind map key type with a marshaler
// fails, since encoding/json writes the key as the raw string where the same type as a value goes
// through the marshaler.
//
// # Refusals
//
// Generation fails, naming the type and the field, for a marshaler type outside the known table that
// has no Schemer, for a Schemer on a type with no marshaler, for an Enum source that is refused
// above, for channels, functions, complex numbers, unsafe.Pointer and non-empty interfaces, and for
// an integer-kind map key with a TextMarshaler or a string-kind map key type with a marshaler.
package jsonschema
