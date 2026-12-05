// Package jsonschema generates the JSON Schema (draft 2020-12) of the JSON that encoding/json
// writes for a Go type. The bytes depend only on the type, so a consumer can commit the schema and
// fail its own tests when the file is stale.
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
// encoding/json writes them. Only the json tag is read; the tag keys of other libraries are
// ignored. A json option other than omitempty and omitzero fails generation, since a typo in a tag
// is not checked at compile time, and so does ",string".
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
// omitzero withhold null, since a nil is then omitted; an empty non-nil slice under omitzero alone
// is still written, as []. A nullable named type is an anyOf of its $ref and null, and a nullable
// scalar is a type array.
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
// # Refusals
//
// Generation fails, naming the type and the field, for a type with a json.Marshaler or
// encoding.TextMarshaler on its value or its pointer, for time.Time, time.Duration,
// json.RawMessage and json.Number, for channels, functions, complex numbers, unsafe.Pointer and
// non-empty interfaces, and for an integer-kind map key with a TextMarshaler or a string-kind map
// key type with a marshaler.
package jsonschema
