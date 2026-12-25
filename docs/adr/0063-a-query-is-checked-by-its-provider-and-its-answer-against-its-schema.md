# A query is checked by its provider, and its answer against its schema

Status: accepted. It refines ADR-0057
(`0057-every-ai-capability-is-a-group-with-a-core-and-query-is-the-typed-one-shot-layer.md`) and
supersedes one statement of ADR-0044: that the validator of the emitter's subset is kept in the
tests of `jsonschema`.

A **Query** promises a value of a declared Go type or a typed error. A provider's structured output enforces
less than the schema says, and accepts fewer schemas than `jsonschema` can generate.

## The rule

- **The seam takes a **Prompt** and a schema.** It has no messages and no roles: what a provider needs around
  the prompt is its adapter's.
- **Each adapter says which schemas it takes,** by a check method on its query model. The query runs the same
  check before it sends, so a caller who never asks still gets the error. An adapter first normalises the
  schema into what its provider accepts, dropping only constraints that the answer is validated against
  afterwards, and refuses, naming the position, what it cannot express. No schema subset is shared between
  providers.
- **The answer is validated against the schema generated from the type,** not the normalised one. `jsonschema`
  exports the validator of what it emits.
- **Only a difference with one possible meaning is repaired:** an enum value in the wrong case becomes the
  declared value, and a member the type does not have is ignored. A missing required member, a wrong type, an
  out-of-range number and a value no enum declares fail. Nothing is coerced or filled in.
- **The error kinds are those of `ai/core`.** A refusal is `Refused`; an answer cut off by the output limit or
  one that does not validate is `Other` with an exported cause of `query/core`, carrying no answer text.

## Considered options

- **One portable schema subset for every provider.** It limits each to the narrowest. Rejected.
- **Trusting the provider and only decoding.** A missing member becomes a zero value and an unknown enum value
  reaches the caller as the declared type. Rejected.
- **A strict decode with no repair.** Anthropic does not guarantee the case of enum values, so a right answer
  would fail. Rejected.
- **New error kinds for truncation and invalid output.** Only a query has them, and `errors.Is` distinguishes
  them. Rejected.
