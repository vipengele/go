---
about: "The Payment card finder redacts the union of every valid 13-19 digit window in a digit run and must leave digits that hold no valid window once span edges count as group boundaries, or redacting its own output changes it"
saw:
  - source/commons/redaction/rules.go
  - source/commons/redaction/redactor.go
---

`findCards` (`source/commons/redaction/rules.go`) is called once per digit run, not once per regex
match: `matchValues` (`source/commons/redaction/redactor.go`, which `contentSpans` calls per pattern Rule) keeps the run end it returns and skips
later matches that start inside it, because calling it per match would make the work quadratic on a
long run of one-digit groups (`TestRedactionLongDigitRunTakesLinearTime` pins it).

Windows start at a group start, end at a group end, and hold at most 19 digits; a group of at most
19 digits also yields prefix and suffix windows. Valid windows (issuer prefix and Luhn) are merged
when they overlap, because a chance-valid window before a real card would otherwise hide the
card's own window and leave part of the number in clear
(`TestRedactionCardOverlappedByAValidWindow`).

A redacted span creates a new group boundary on the next pass, so `closeSpans` also tries the
windows that end or start at each span edge. Without it redacting the output a second time
redacts more (`TestRedactionRandomCardRunsAreIdempotentAndLeaveNoCard` is the property test that
pins it). Idempotence is a contract of the redactor, and every window rule has to keep it.
