# A policy takes a config struct and the policy set layers it by modifiers

Status: accepted. It relates to `docs/adr/0042-resilience-is-its-own-project.md` and
`docs/adr/0045-a-call-override-travels-in-the-context.md`.

A policy set resolves the settings of a named policy from four layers: built-in defaults, defaults
per kind, configuration per name, and an override given when the policy is first created. A layer
must be able to say `Burst: 0` over a lower layer's `Burst: 5`, so a real zero cannot mean "not set",
and the settings include functions (the retry predicate, the delay hook, the failure predicate, the
random source of a jitter).

## The rule

- **A policy takes one complete struct,** validated by its constructor: `RetryConfig`,
  `CircuitConfig`, `RateLimitConfig`, `BulkheadConfig`, each as the first argument after the name,
  and `NewTimeout(name, duration, opts...)` as it is. The shared `Option` still carries the clock and
  the listeners. A function-valued field that is nil takes the policy's documented default.
- **The policy set holds the built-in defaults as complete structs** and applies every later layer
  as a modifier, a `func(*C)` for the config type `C` of the kind. The layers apply in a fixed
  order, built-in defaults, kind, name, override; modifiers of one layer apply in the order they were
  given. A zero set by a modifier is a set value, and a nil modifier is a layer that changes nothing. A struct a modifier leaves invalid is a
  configuration error naming the policy.
- **A modifier is typed by its config struct,** so the kind of a layer is the type of its argument
  and a layer cannot name a kind that disagrees with its settings.
- **A call override is not a layer.** It travels in the context (ADR-0045), and its names are the
  context functions alone.

## Considered options

- **Functional options per kind.** A layer is a list of options, and zero is unambiguous, but every
  kind needs an option type beside the shared `Option`, the required settings of a retry and a timeout
  stop being checked by the signature, and a missing one surfaces only at run time. Rejected.
- **Structs of pointer or optional fields, merged field by field.** Zero and unset are told apart,
  but every setting is a pointer at every call site, a function-valued field needs its own rule for
  "unset", and the merge is written five times. Rejected.

## Consequences

- **A constructor stays all-required.** A policy built by hand and one built by the set are checked
  by the same code.
- **The config structs are public API.** A new setting is a new field whose zero value is the
  existing behaviour, so no field changes meaning after a release.
- **The set's built-in defaults are one table in the project,** returned by a function and not held
  in a package variable.
