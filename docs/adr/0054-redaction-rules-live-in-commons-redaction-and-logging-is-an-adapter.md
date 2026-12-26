# Redaction rules live in `commons/redaction`, and logging is an adapter over it

Status: accepted. It supersedes the placement of the redactor, its rules and the redacting writer in
`0051-libraries-take-only-a-redacting-logger-from-commons-logging.md`, whose rule that libraries take
only a Redacting logger stands.

A Redacting logger scans log lines, but a body, a header map or a decoded value is redacted by the same
rules, and an application decides those rules once. Keeping them in `commons/logging` makes every
other consumer import a logger for data it does not use, or copy the rules; two copies drift. The rules
describe what is sensitive and have nothing to do with `slog`, so they move to the package
`commons/redaction`, inside the `commons` module, and `commons/logging` becomes an adapter over it.

## The rule

- **One home.** `commons/redaction` holds `Redaction`, its **Policy**s (HTTP, identity, health, payment),
  single **Rule**s, **Finder**s, **Strategy**s, markers, key normalisation, the value validators (Luhn
  card, IBAN, SSN, email), the **Redactor** and the redacting `io.Writer` with its piece and
  continuation logic for lines over the buffer cap. Nothing else in the platform decides what is sensitive.
- **A Rule is a Finder and a Strategy.** The first Rule that claims a node wins; overlapping matches
  inside one string resolve to the earlier Rule. The Finders are a JSONPath, a field by its normalised
  name at any depth, a prefix and a pattern with a validator. Only the last three read plain text.
  The Finder contract is sealed: idempotence, never matching a marker and failing closed cannot be
  trusted to an arbitrary implementation. `Pattern` with a validator is the extension point.
- **Two drivers, one rule core.** JSON bytes are rewritten token by token, so key order, whitespace and
  number formatting survive and a duplicated key is redacted at each occurrence. Decoded values
  (`map[string]any`, `[]any`, `map[string]string`, `map[string][]string`) are walked. The JSONPath
  dialect is `$`, exact case-sensitive names, `['a.b']` for a key holding a dot, and `*` for zero or
  more keys at any depth. An array adds no segment: a path sees object keys only, and an array is
  traversed through, so `$.patients.name` is the name of every element of `patients`. There are no
  filters and no indices, so a path decides on what has been read. A Rule that claims a key holding an
  array applies its Strategy to each element; an object it claims takes the typed marker whole.
- **Partial keeps by rune.** A value of n runes keeps `floor(0.3n)` characters, all from the front
  when that is 2 or fewer and otherwise `ceil` at the front and `floor` at the end, and the rest
  become `*`. A value of 3 runes or fewer is fully masked. Where a text writer cuts a value across
  its pieces, `partial` falls back to the typed marker.
- **URL credentials in error text are a rule of the HTTP Policy that reads the chain.** The text of an
  error can print a URL whose userinfo, query or fragment is a credential, and no key, prefix or pattern
  tells where such a URL ends. `redaction.Error` renders the chain one error at a time: a `*url.Error`
  keeps its URL up to the query, and any other message that may hold a URL credential, or that quotes
  what a server sent, is withheld whole as `[redacted]`, its causes still shown. The result wraps the
  error, and a second pass changes nothing. It is no Finder and Strategy, since a Finder reads one text
  and has no chain. `commons/logging` applies it to every attribute value that is an error when the
  `Redaction` holds the HTTP Policy, before every other Rule, so the application still decides (ADR-0051)
  and an error a tool logs itself is covered like one a library logs. Code whose error text leaves by
  another way than such a logger, such as `daemon`'s `/status`, rollback reason and spans, calls
  `redaction.Error`, or `redaction.ErrorText` for a string, itself.
- **A path Rule applies wherever the Redaction goes.** `commons/logging` applies it to slog
  attributes, with groups and attribute names as the path, and to each complete JSON line. A line too
  long for the writer's buffer falls back to the name, prefix and pattern Finders, and the
  documentation says so. A Redaction means the same thing in a logger and in content redaction.
- **Media types.** JSON and `+json` are redacted. Every other type, text included, and any charset that
  is not UTF-8 return a refusal, and the caller drops the content. Text declares no key syntax or
  structure: the name Finder reads only `Name: value` in it, so `password=hunter2` or
  `<password>hunter2</password>` would pass with its secret in it, and a path finds nothing in JSON
  sent as text. A caller that knows its text redacts it as a string. Supporting another type is an
  additive change. A
  redactor reports the redacted value and whether anything was replaced, and never hands back content
  it could not judge.
- **Logging is an adapter.** `commons/logging` keeps the `Logger`, `New`, `Wrap`, `Default`, `Discard`,
  the fan-out, downstream handlers, the `slog.Handler` that walks attributes and `logtest`. The
  `Redaction` type is `redaction.Redaction`, with no alias in `logging`.

## Considered options

- Keep the rules in `commons/logging` and export a matching API from it. Rejected: it ties the rules
  to a logger package and invites a copy in the next consumer.
- A project of its own outside `commons`. Rejected: `commons` would require a sibling, and the rules
  would still have to be exported from `commons`.
- Parse JSON into a tree and marshal it back. Rejected: it reorders keys, reformats numbers, and drops
  a duplicated key.
- Redact structured values by reflection over a Go struct. Rejected: unexported fields and custom
  marshalers make a second engine with its own leaks. A caller marshals a struct first.

## Consequences

`logging.Redaction` and the rule builders become `redaction.*`, a breaking change at v0 for every
consumer of the logging package.

`httpclient`'s own cleaning of a URL and of an error's text stays where it is, beside `redaction.Error`.
`httpclient` cleans the error of a request it sent itself: it knows the request's URL and the wording
of net/http, so it cuts only what holds a credential, and does so for every caller, with a logger or
without. `redaction.Error` is given an error of unknown origin, knows neither, and withholds each
message that may hold a URL credential.

An error that prints an `@`, `?` or `#` in a message with a URL or a path loses that message in a log
under the HTTP Policy, credential or not. The cost is accepted because each attempt to cut only the
credential out of a text misses a form of URL.
