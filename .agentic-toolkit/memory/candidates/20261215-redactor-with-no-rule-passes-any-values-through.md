---
about: "A redactor with no keys, prefixes or value patterns returns slog.Any values untouched, so errors keep their type for the downstream handler; once any rule exists, Any values reach it as rendered text"
saw:
  - source/commons/logging/redact.go
  - source/commons/logging/doc.go
---

`redactor.attr` (`source/commons/logging/redact.go`, over `redaction.Redactor`) renders `slog.KindAny` values into a string or
`json.RawMessage` so it can redact inside them, but only when the redactor has a rule
(`Redactor.HasRules`). `Wrap(h, HandlerOptions{})` and `Default()` therefore hand a typed error to the next
handler, and `errors.Is`/`errors.As` in a user handler keep working
(`TestWrapWithNoRuleKeepsTheTypeOfAnError`); with `HTTP()` or any other rule the same error
arrives as text (`TestWrapWithARuleDeliversAnErrorAsText`). Daemon and selfupdate tests that
assert on error types therefore build their logger over zero rules.

`Default()` picks the Any-value format at record time from the slog default's handler (JSON for
a `*slog.JSONHandler` or a redacting JSON handler, text otherwise), so a slice logged by a
library under the cli's JSON default stays a JSON array.
