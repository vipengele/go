# commons

`go.vipengele.org/commons`: generic building blocks every library of the platform may require. It
requires no sibling project and nothing beyond the standard library. Read `doc.go` first, then the
`doc.go` of each package (`clock`, `envelope`, `envvar`, `execctx`, `logging`, `redaction`, `securityctx`, `validate`).

## Commands (run from `source/commons`)

```bash
go build ./...
go vet ./...
go test -race -shuffle=on ./...
golangci-lint run
```

## Clock

Code that sleeps or defers a call takes a `clock.Clock` and never calls `time.Sleep` or
`time.AfterFunc` itself, so a test can pass `clocktest.New` and advance time by hand (ADR-0040).
Production code passes `clock.System()`. A test driving a sleep in another goroutine polls
`Pending()` for the sleep to register before calling `Advance`.

## Envelope

JSON written for a program to read goes through `envelope.Write`, which puts `schema` first, indents
by two spaces and ends with a newline (ADR-0014). It is the one implementation of the envelope, and
`envelope_test.go` pins its bytes; a change to them is a change to every consumer's wire contract.

## Execution context

`execctx` keeps the execution context of a unit of work in the `context.Context` it is handed, as a
node in a hierarchy (ADR-0056, ADR-0064). `Start` creates the static root of the process once, runs
the caller's initialiser and freezes the root's properties; `ExecuteRoot` runs a function under a
child of it. `Child` starts a child of the node the context holds, or a node with no parent when it
holds none, and keeps its Correlation ID; `NewUnitOfWork` does the same with a new Correlation ID;
`ContinueFrom` starts a unit of work under a Remote parent from the two IDs another service sent;
`Execute` and `ExecuteUnitOfWork` run a function under a node and close it. `done` closes a node,
and a `Set` on it afterwards is dropped. A property is a typed `Key[T]`: `Set` writes on the node
the context holds, `Get` walks up to the nearest ancestor, live. `Attrs` flattens a node into the
group `execution_context` (`id`, `chain`, `entry_point`), then `correlation_id` when the node has
one, then one attribute per property, nearest value winning, sorted by name. The Correlation ID,
the node's ID and the service name cross a service boundary, in `CorrelationIDHeader`
(`X-Correlation-Id`), `UpstreamIDHeader` (`X-Upstream-Id`) and `UpstreamServiceHeader`
(`X-Upstream-Service`), checked by `ValidID` and `ValidServiceName`; nothing else does.
`WithServiceName` names a node and those beneath it, read through `ServiceName`. A key is returned
by a function, not held in a package-level variable, because `gochecknoglobals` forbids a global in
a consumer. A test that needs the static root starts it with `execctxtest.Start`, which resets it,
or calls `execctxtest.Reset` when the code under test starts it, and does not run in parallel with
another that does either.

## Security context

`securityctx` keeps the principal a unit of work runs as in the `context.Context` it is handed. A
`Principal` is an interface naming a user or a service (`Kind`, `ID`) and answering `HasClaim(ctx,
Claim)`, where an error means it cannot tell, not a refusal. `User` and `System` return one with no
claims; an application may implement its own, and `Validate` refuses a nil or invalid one
(`docs/adr/0066-a-principal-answers-for-its-claims.md`). `Establish` returns a context holding a new
security context running as a principal, `From` reads it back, and `RunAs` switches principal only
from a system principal. A context holding none grants nothing, and nothing but `Establish` builds
one: only this package builds a security context, through `Establish` and `RunAs`. `RunAs` is the
only guarded switch and refuses unless the current principal is a system principal. `Establish` is
unrestricted: it establishes any principal over any security context, and belongs only where work is
authenticated, not at the start of a process
(`docs/adr/0095-a-security-context-names-who-work-runs-as-and-the-code-that-authenticated-it-establishes-one.md`),
so its caller is a trust boundary. `Attrs` writes the group `security_context` (`id`,
`principal_kind`, `principal_id`) for a log record.

## Redaction

`redaction` is the one definition of the platform's redaction rules (ADR-0054): `Redaction` (the
immutable rule set), the redactor that applies it to keys and values, and `Writer`, an `io.Writer`
that redacts what is written through it. It imports no logging package, so a consumer that is not
`slog` (`cli/core`) takes its rules from here, and `logging` adapts it.

A `Path` Finder (a JSONPath of `$`, `.name`, `['name']` and `.*`, matched on the whole key path; `Path`
panics on any other syntax) names a node by structure, so it finds nothing in text.
`Redactor.JSONBytes` (byte-exact token rewriter, nesting bounded at 10000 levels, strings redacted on
their decoded text), `Redactor.Value` (walker over a decoded value, returning `Result[any]`) and
`Redactor.Content` apply it; all three refuse input they cannot judge with an error wrapping
`ErrCannotRedact`. `Value` bounds nesting at 10000 levels too, so a map or slice that holds itself is
refused. `Content(mediaType, b)` is the entry point for captured content: `application/json` and
`+json` go to `JSONBytes`, and any other type (every `text/*` included, `text/plain` too, as text
declares no key syntax or structure for the Finders to read), a charset other than UTF-8 and invalid
UTF-8 are refused. `Redactor.String` and `Strings` redact a string, or each element
of a list on its own, as text. `Writer` applies path Rules to
each complete line that is a JSON object or array, but not to other lines or to a line it writes in
pieces (over 64 KiB held before its newline, or flushed part way). `Redactor.Text` and
`Redactor.JSON` do not apply them, nor do `String` and `Strings`. `logging`'s handler applies them to the message (path `$.msg`) and
the attributes, reading a record as the JSON object `slog.JSONHandler` writes (`logging/paths.go`,
through `Redactor.HasPathRules` and `PathMarker`; `logging/doc.go` lists what they miss).
`HasRules` does not count path Rules.
`Error(err)` (`errortext.go`) is the one rule for URL credentials in the text of an error. It renders the chain one error
at a time and keeps each error's own message whole or replaces it whole by `[redacted]`, so nothing
depends on where a URL starts or ends in a text; `suspect` only answers whether a message may hold a URL
credential, and only a `*url.Error`, whose URL is a field, is shown in part. A message that quotes what a
server sent goes too, by the error's place in the chain or its type, not by its wording. The result wraps
`err`, and a second pass changes nothing. A wrap with `%v` loses the chain, so its whole text is withheld;
`ErrorText` is the same rule on a string. Both apply whatever the `Redaction`; `Redactor.Error` applies
`Error` only when the `Redaction` holds the HTTP Policy.

## Logging

`logging` adapts `commons/redaction` (the rules, the redactor and the writer: ADR-0054) to `slog`, and its
`*logging.Logger` is the logger every library takes (ADR-0051, ADR-0018). A `Logger` keeps its `*slog.Logger` unexported;
no method returns it, so nothing holding a `Logger` writes unredacted. `New(Options)` builds one over
a writer with both layers, the redacting handler and the `redaction.Writer` beneath it (`Writer()`);
`Wrap(handler, HandlerOptions)` has the handler layer only and a nil `Writer()`. `Logger.RedactingWriter(dst)` returns a line-buffered
writer over any `dst` with the rules of the Logger, and of a Logger it wraps, for output that must not
enter the handler, such as that of the `log` package. `Default()` writes
through whatever `slog.Default()` is when a record is written, with the zero `redaction.Redaction`; `Logger.FollowsDefault` tells such a Logger, those derived from it and one
wrapping slog's initial handler, which must not be made that default;
`Discard()` writes nothing. An attribute value that is an error goes through `Redactor.Error` before
every other rule (`withoutURLCredentials` in `logging/redact.go`), so under the HTTP Policy an error a
tool logs itself holds no URL credential in the line or downstream; a string, the message and an error
inside a struct, map or slice are not read by it. `Content(key, mediaType, body)` and `Headers(key, h)` (`content.go`)
return attributes that carry a body and headers unredacted until a `Logger`'s redactor meets them,
so only a `Logger` or a `slog.Logger` over `Logger.Handler` redacts them. With rules, content that
`Redactor.Content` refuses becomes `<key>_size`, and a header that cannot be redacted reliably
`******`; with no rules both are written as given. A `redaction.Redaction` is an immutable value built fluently from
`redaction.NewRedaction()`: every method (`HTTP`, `Identity`, `Health`, `Payment`, `Keys`, `Prefixes`,
`Pattern`, `Add`) returns a new value, and the zero value redacts nothing, so every rule is opt-in.
A Redaction is an ordered list of Rules (a `Finder` from `Name`, `Prefix` or `Pattern` and a
`Strategy` from `Marker`, `Mask` or `Partial`, joined by `NewRule`), and the first Rule that claims a value wins, so a
key held by a Policy and by `Keys` takes the marker of the one added first. `a.With(b)` appends
`b`'s Rules after `a`'s; adding a Policy a Redaction already holds adds nothing, so a repeated
`HTTP()`, directly or through `With`, is idempotent. Keys
match normalised (letter case, `_`, `-`, `'`, spaces and camelCase ignored) and whole; a rule-set
or `Pattern` rule writes the typed marker `[REDACTED:<tag>]`, a `Keys` or `Prefixes` rule
`[REDACTED]`. The Policies' Rules and the validators (Luhn, mod-97, SSN) are in
`redaction/rules.go`; `Finder`, `Strategy` and `Rule` in `finder.go`, `strategy.go` and `rule.go`.
`Mask` replaces every rune of a match with `*`; `Partial` keeps floor(0.3n) of the n runes (first ones
when 2 or fewer, else split front and end) and masks the rest. Both are stable on a second pass and fail
closed to the typed marker where only part of the text is at hand or the result cannot be trusted: a cut
value, a header value running past its secret, overlapping rules, a content-rule hit on a kept rune, a match
inside a JSON property name (the line stays valid JSON and a name never collides with a rewritten name,
though two distinct names one Rule claims, and a name already written as the marker, share it, as under
`Marker`), a JSON object,
boolean or null. `Redactor.Name` redacts an attribute or group name the same way, and `logging`'s handler
applies it to every attribute key, at any group depth, and to every `WithGroup` name. `Redactor.KeyText` and `KeyJSON` rewrite the value of a key under its Strategy;
`logging`'s handler uses them (`keyValue` in `logging/redact.go`) and writes the marker for a group,
boolean, time, duration or structured value it cannot rewrite.
Under a `WithGroup` whose name, as written, is a key of the redactor, every member value, of `With` and
of the record, takes that key's marker (likewise, with its Rule's marker, under a group a path Rule
claims), and an inline group's members are scoped in its place. Member keys
are redacted as names by `Redactor.Name`, not replaced: an attribute key is never a credential carrier, so
a key no Rule recognises is kept as written, while a `slog.Group` attribute under the same key is replaced
whole.
Downstream handlers (`Options.Downstream`, `AddDownstream`, safe while logging, shared by every
`With`/`WithGroup` logger of one built `Logger`; `Logger.HasDownstream` tells whether there is any) receive each record after redaction and decide their
own level. Once the `Logger` is slog's default, no handler that writes through `log` may be added,
such as slog's initial handler, one built over it, or one that writes to `log.Writer()`: `log` may
then write back to the `Logger`, and the next record deadlocks. A `Logger` has only context-taking methods (`DebugContext`, `InfoContext`, `WarnContext`,
`ErrorContext`, `Log`, `LogAttrs`); an outermost handler (`execctx.go`) adds `execctx.Attrs(ctx)`
(id, chain, entry point, Correlation ID, properties) and then `securityctx.Attrs(ctx)` to each record before
redaction, so they are redacted like the record's own attributes, and a context mark keeps nested Loggers from adding them twice. Redacting a
redacted record changes nothing. `redaction`'s tests pin the redaction rules and `logging`'s `redact_test.go` the
handler; `logtest` is the non-redacting test recorder. A test
that sets `slog.Default` does not run in parallel and restores it in `t.Cleanup`.
