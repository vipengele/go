---
about: "a Logger with no redaction rules still walks slog groups, for logging.Content and logging.Headers"
saw: ["source/commons/logging/redact.go redactor.attr"]
---

`redactor.attr` (`source/commons/logging/redact.go`) recurses into group members even when the
redactor has no rules. Returning early there writes a `logging.Content` or `logging.Headers` value
nested in a group as `{}` or a raw byte dump, because only the redactor turns them into the values
they carry (`source/commons/logging/content.go`).
