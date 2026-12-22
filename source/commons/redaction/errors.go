package redaction

import "errors"

// ErrCannotRedact is the refusal of content a [Redactor] cannot judge, such as bytes that are not
// valid JSON or a media type it does not read. A redactor that refuses returns no content, not even
// in part, and the caller drops the content rather than pass it on unredacted. Every refusal wraps
// it, so errors.Is reports it.
var ErrCannotRedact = errors.New("redaction: cannot redact")
