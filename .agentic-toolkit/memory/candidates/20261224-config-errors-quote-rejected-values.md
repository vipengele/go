---
about: "config.Load error text quotes the rejected value, which may be a secret"
saw: ["source/config/validate.go FieldError.Error, source/config/bind.go conversionError, source/host/configuration.go"]
---

`FieldError.Error()` (`source/config/validate.go`) appends the bound value, and conversion errors
(`source/config/bind.go`) format it into plain text. `config` marks no key as sensitive. The Host's
failure record (`source/host/configuration.go`) therefore carries only key and origin, never the error
text; the error `Run` returns still holds the value, so a caller must not log its text.
