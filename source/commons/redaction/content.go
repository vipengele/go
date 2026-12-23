package redaction

import (
	"fmt"
	"mime"
	"strings"
	"unicode/utf8"
)

// Content returns b, content of the media type mediaType, with every secret the Rules of r find
// replaced, and reports whether anything was replaced. mediaType is the value of a Content-Type
// header, its parameters included. When nothing is replaced, b itself is returned.
//
// b is redacted when mediaType is application/json or has the suffix +json, with a charset of UTF-8
// or none: as one JSON document, by [Redactor.JSONBytes], under every Rule. A type without a charset
// is read as UTF-8.
//
// Any other type, a mediaType that does not parse, any other charset and b that is not valid UTF-8
// return a nil output and an error that wraps [ErrCannotRedact], as JSON that JSONBytes refuses does.
// Every text type is refused, text/plain included: text declares neither a key syntax nor a
// structure. A [Name] Rule finds a value in text only as "Name: value", so it misses the password in
// "password=hunter2" and in "<password>hunter2</password>", and a [Path] Rule finds nothing, even
// where the text is JSON. A caller that knows how its text is written redacts it with
// [Redactor.String].
//
// b is a buffer the caller captured and capped, never a live stream. A cap that cuts the JSON
// document leaves content that is refused.
//
// Redacting the output again under the same mediaType changes nothing and reports nothing replaced.
func (r *Redactor) Content(mediaType string, b []byte) ([]byte, bool, error) {
	mt, params, err := mime.ParseMediaType(mediaType)
	if err != nil {
		return nil, false, fmt.Errorf("%w: invalid media type", ErrCannotRedact)
	}
	if mt != "application/json" && !strings.HasSuffix(mt, "+json") {
		return nil, false, fmt.Errorf("%w: unsupported media type %q", ErrCannotRedact, mt)
	}
	if charset, ok := params["charset"]; ok && !strings.EqualFold(charset, "utf-8") {
		return nil, false, fmt.Errorf("%w: unsupported charset %q", ErrCannotRedact, charset)
	}
	if !utf8.Valid(b) {
		return nil, false, fmt.Errorf("%w: content is not valid UTF-8", ErrCannotRedact)
	}
	return r.JSONBytes(b)
}

// String returns s redacted as [Redactor.Text] redacts it, under the name, prefix and pattern Rules,
// and reports whether anything was replaced. A [Path] Rule finds nothing in it.
func (r *Redactor) String(s string) Result[string] {
	out := r.Text(s)
	return Result[string]{Value: out, Redacted: out != s}
}

// Strings returns a copy of list with each element redacted on its own as [Redactor.String] redacts
// it, and reports whether anything in any of them was replaced. A secret split across elements is not
// found. A nil list comes back nil.
func (r *Redactor) Strings(list []string) Result[[]string] {
	if list == nil {
		return Result[[]string]{}
	}
	res := Result[[]string]{Value: make([]string, len(list))}
	for i, s := range list {
		e := r.String(s)
		res.Value[i] = e.Value
		res.Redacted = res.Redacted || e.Redacted
	}
	return res
}
