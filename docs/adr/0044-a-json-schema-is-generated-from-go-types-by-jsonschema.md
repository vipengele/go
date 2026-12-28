# A JSON Schema is generated from Go types by the jsonschema project

Status: accepted. It relates to `docs/adr/0004-projects-nest-and-take-vanity-module-paths.md`, which
places a project by its purpose, and to `docs/adr/0042-resilience-is-its-own-project.md`, whose
standard-library-only rule it follows.
`0063-a-query-is-checked-by-its-provider-and-its-answer-against-its-schema.md` supersedes the statement
that the validator is kept in the project's tests. The code follows this record: `jsonschema` exports
no validator.

A consumer publishes the JSON its Go code writes as a versioned contract and generates TypeScript
types from it. The writer and the reader must not drift, so the schema is generated from the Go types
and the consumer's own tests fail when the committed file is stale. Which fields are required, what a
string enum allows and how a dynamic-key map is described are rules that no reflection library
decides from a Go struct, so this project writes them once and tests them.

## The rule

- **`source/jsonschema`** is a project of its own, with the module path
  `go.vipengele.org/jsonschema`. It depends only on the standard library, and its `depguard`
  configuration refuses any other import.
- **It writes its own emitter** and wraps no reflection library.
- **The output is a JSON Schema of draft 2020-12,** with `$schema` declared, named types as `$defs`
  reached by `$ref`, and bytes that depend only on the type: the same type always yields the same
  file, so a freshness check can compare them.
- **Field names and omission follow `encoding/json`:** the `json` tag names a field, `-` skips it,
  and an embedded struct is flattened the way `encoding/json` flattens it.
- **A field is required unless it is a pointer or carries `omitempty`.** A value `encoding/json` can
  write as `null` accepts `null`: a pointer without `omitempty` is optional and nullable, and a slice
  or map without `omitempty` is required and nullable. `omitempty` and `omitzero` withhold `null`
  where they omit every nil. A pointer whose element can itself be `null` still accepts it, since a
  pointer to a nil is written, and so does a slice or map with its own `IsZero` under `omitzero`
  alone: `encoding/json` then asks `IsZero` in place of looking for a nil, and the schema allows for
  either answer, since it is not part of the type. The rule holds at every position, not only at a
  field: an element or a map value of pointer, slice or map type accepts `null`. A field promoted
  through an embedded pointer is optional, since a nil pointer omits all of them.
- **A map with dynamic keys becomes `additionalProperties`** carrying its value's schema. A struct
  object is open: it carries no `additionalProperties`, so a writer that adds an optional field does
  not break a reader validating against the older schema.
- **A string enum declares its values by a method on its type.** A named string type implements
  `JSONSchemaEnum() []T`, returning its own constants in the order they are written out, and every
  field of that type inherits them. A field tag carries no enum values, since a second place to
  declare them is a place for them to differ. An Enum source does not describe a type that also has
  a marshaler, which can write something other than those strings.
- **A type whose JSON form reflection cannot know,** one with a `json.Marshaler` or
  `encoding.TextMarshaler` on its value or its pointer, takes a known schema for the
  standard-library cases (`time.Time`, `json.RawMessage`, `time.Duration`, and `json.Number`, which
  `encoding/json` writes as a number although its kind is string), or implements
  `JSONSchema() json.RawMessage`, returning a JSON object with no `$ref` or `$defs`. Generation
  fails, naming the type and the field, for any other. A schema is never guessed, and the schema
  method is refused on a type with no marshaler, whose reflected shape is already what
  `encoding/json` writes. A marshaler with a pointer receiver is described as if it always ran, while
  `encoding/json` calls it only on an addressable value, so not on a map value or in a struct
  marshaled by value.
- **Only the `json` tag is read.** The tag keys of other libraries (`yaml`, `config`, `doc`,
  `validate`) are ignored. A `json` option the project does not know, such as `omitemtpy`, fails
  generation, since a tag is not checked at compile time and a typo would otherwise be silent.
- **`omitempty` and `omitzero` make a field optional only where they can omit it.** A struct, an
  array or a `time.Time` is always written, so it stays required under `omitempty`. `omitzero`
  makes any field optional. The `,string` option is refused.
- **A type the project does not understand fails generation,** naming the type and the field: a
  channel, a function, a complex number, a map whose key is not a string or integer kind, and any
  type with a custom marshaler that is neither in the known table nor implements the schema
  interface. A struct never falls back to its reflected shape when it has a marshaler.
- **Output form is fixed:** indented by two spaces, ending in one newline, no HTML escaping, with
  `properties` in declaration order and `$defs` sorted by name. Every defined type outside the
  known table is a `$def` named by its type name, prefixed by its package name when two share a
  name; when the package names collide too, generation fails rather than name a def by its import
  path. A generic instantiation is named by its base name and its arguments' def names,
  `Page[Item]`. The root is a `$ref` to its def, and is never nullable: a pointer root is
  dereferenced, and a root with no def is inlined beside `$schema`. A byte slice is any slice of a
  `uint8` kind whose element has no marshaler, as in `encoding/json`. A nullable named type is `anyOf` of the `$ref` and
  `null`, a nullable unnamed struct with a promoted `JSONSchema()` `anyOf` of that schema and `null`,
  and a nullable scalar a `type` array. `[]byte` is a base64 string, `time.Duration` an integer. A sized integer carries its exact range, every unsigned integer a `minimum` of 0, and an
  `int`, `uint` or `uintptr` no maximum, since its width is the platform's. A map key of a defined
  string type is described by `propertyNames` with its `$ref`, an integer key by a pattern for its
  decimal form. An integer-kind key with a `TextMarshaler` fails, since `encoding/json` writes the
  marshaled text there.
- **A generated schema is checked against what `encoding/json` writes,** by a small validator for
  the subset the emitter produces, kept in the project's tests, since the dependency rule forbids a
  validator library there.
- **The project ships a library and a golden-file helper,** no command. One function turns a Go type
  into the schema bytes: `Generate(reflect.Type)`, with `For[T]()` calling it for a type named in
  code. A failure is an `*Error` naming the type, its field path from the root and the reason. A
  helper called from the consumer's `go test` compares those bytes with the
  committed file, fails with a difference when it is stale and rewrites the file on request, as
  `cli/spec/speccheck` does for JSON keys.

## Considered options

- **Wrapping a reflection library** (`invopop/jsonschema`, `google/jsonschema-go`). Each decides
  required and optional by its own rules, so the rules above would be overrides over most of its
  behaviour, and a new release of it can change the bytes a consumer committed. Every consumer would
  also take its dependencies. Rejected.
- **Tags that carry the enum values on each field.** The values belong to the type, and a copy on
  every field using it can drift from the type's constants. Go has tags on fields only, not on types.
  Rejected.
- **A `cmd/` generator for `go:generate`.** Reflection needs the consumer's types in the running
  process, so a generic command could only read them by loading and compiling the consumer's packages
  and would still need the consumer's own `main` for the enum methods. No project here ships a command
  through a library's release. Rejected.
- **Closed objects (`additionalProperties: false`).** Every field a writer adds would break each
  reader validating against the older schema. Rejected.
- **A configurable dialect.** It doubles the output shapes to keep byte-stable for a need nobody has
  stated. Rejected.

## Consequences

- **A consumer commits its schema and tests it with the helper,** so a stale schema fails the
  consumer's normal CI with no extra step.
- **A custom marshaler a consumer writes needs a schema method** before its type can be generated,
  which is a cost of never guessing a contract.
- **The project stays a leaf:** it requires no sibling, so a change to another project never selects
  it in CI.
