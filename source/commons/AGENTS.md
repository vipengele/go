# commons

`go.vipengele.org/commons`: generic building blocks every library of the platform may require. It
requires no sibling project and nothing beyond the standard library. Read `doc.go` first, then the
`doc.go` of each package (`clock`, `envelope`, `envvar`, `logging`, `validate`).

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

## Logging

`logging` is the one implementation of log redaction in the platform, and its `*logging.Logger` is
the logger every library takes (ADR-0051, ADR-0018). A `Logger` keeps its `*slog.Logger` unexported;
no method returns it, so nothing holding a `Logger` writes unredacted. `New(Options)` builds one over
a writer with both layers, the redacting handler and the `RedactingWriter` beneath it (`Writer()`);
`Wrap(handler, HandlerOptions)` has the handler layer only and a nil `Writer()`. `Default()` writes
through whatever `slog.Default()` is when a record is written, with the zero `Redaction`;
`Discard()` writes nothing. A `Redaction` is an immutable value built fluently from
`NewRedaction()`: every method (`HTTP`, `Identity`, `Health`, `Payment`, `Keys`, `Prefixes`,
`Pattern`) returns a new value, and the zero value redacts nothing, so every rule is opt-in.
`a.With(b)` merges two Redactions: additive, order-independent and idempotent. Keys
match normalised (letter case, `_`, `-`, `'`, spaces and camelCase ignored) and whole; a rule-set
or `Pattern` rule writes the typed marker `[REDACTED:<tag>]`, a `Keys` or `Prefixes` rule
`[REDACTED]`. Rule definitions and validators (Luhn, mod-97, SSN) are in `rules.go`.
Downstream handlers (`Options.Downstream`, `AddDownstream`, safe while logging, shared by every
`With`/`WithGroup` logger of one built `Logger`) receive each record after redaction and decide their
own level. Redacting a redacted record changes nothing. `redact_test.go` and
`redact_writer_test.go` pin the redaction rules; `logtest` is the non-redacting test recorder. A test
that sets `slog.Default` does not run in parallel and restores it in `t.Cleanup`.
