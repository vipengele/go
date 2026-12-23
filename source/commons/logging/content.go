package logging

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// hidden is the value written for a header whose value cannot be redacted reliably.
const hidden = "******"

// Content returns an attribute that a [Logger] writes as body, content of the media type mediaType,
// redacted by the Logger's own rules with [redaction.Redactor.Content], so a path Rule is matched
// from the root of the body: $.password names the member "password" of a JSON body. The redacted
// body is then an attribute like any other, so a Rule that claims key replaces it whole and a path
// Rule also reaches it from the root of the record. It is written as a JSON value by a JSON handler and as
// its JSON text by a text handler.
//
// Content the rules refuse, such as a type that is not JSON or a document cut short, is left out,
// and the attribute <key>_size holds its length in bytes instead. So is, in [FormatText], a body
// that holds text such as "Cookie: a" under a Rule for that name: a line of text gives such a value
// no end but its own, so the attributes after the body would be redacted with it.
//
// A Logger with no rules writes body as given, whatever its type. body is copied, so the caller may
// reuse it. The attribute is for a Logger or a [slog.Logger] over [Logger.Handler]; no other handler
// redacts it.
func Content(key, mediaType string, body []byte) slog.Attr {
	return slog.Any(key, content{mediaType: mediaType, body: bytes.Clone(body)})
}

// Headers returns an attribute that a [Logger] writes as a group named key holding one attribute for
// each header of h, in the order of their names, redacted by the Logger's own rules: a Rule for a
// name claims the header of that name, and a path Rule reads the header as the member of the group. A
// header with one value is a string and any other a list.
//
// A header whose value cannot be redacted reliably is written with "******" as its value: one that is
// not valid UTF-8, and, in [FormatText], one a line of text cannot hold without the rules reading
// the attributes after it as part of it, such as "Cookie: a" or "Bearer".
//
// A Logger with no rules writes every header as given. h is copied. The attribute is for a Logger
// or a [slog.Logger] over [Logger.Handler]; no other handler redacts it.
func Headers(key string, h http.Header) slog.Attr {
	return slog.Any(key, headerSet(h.Clone()))
}

// exchange is a value of [Content] or [Headers], which a redactor recognises by its type.
type exchange interface {
	// given returns the value unredacted.
	given() slog.Value
}

// content is the value of [Content].
type content struct {
	mediaType string
	body      []byte
}

func (c content) given() slog.Value {
	if json.Valid(c.body) {
		return slog.AnyValue(json.RawMessage(c.body))
	}
	return slog.StringValue(string(c.body))
}

// headerSet is the value of [Headers].
type headerSet http.Header

func (h headerSet) given() slog.Value {
	as := make([]slog.Attr, 0, len(h))
	for _, name := range slices.Sorted(maps.Keys(h)) {
		if vs := h[name]; len(vs) == 1 {
			as = append(as, slog.String(name, vs[0]))
		} else {
			as = append(as, slog.Any(name, vs))
		}
	}
	return slog.GroupValue(as...)
}

// asGiven is what a redactor with no rule hands on for an [exchange]. Any handler resolves it to the
// value as given, and the redactor of a Logger beneath, such as the [slog] default under [Default],
// finds the exchange in it and applies its own rules.
type asGiven struct{ exchange }

// LogValue returns the exchange unredacted.
func (g asGiven) LogValue() slog.Value { return g.given() }

// exchangeAttr returns a, whose value is x, in the groups path names, redacted for a handler of
// format.
func (r *redactor) exchangeAttr(path []string, a slog.Attr, x exchange, format Format) slog.Attr {
	if !r.HasRules() && !r.HasPathRules() {
		a.Value = slog.AnyValue(asGiven{x})
		return a
	}
	if c, ok := x.(content); ok {
		return r.content(path, a.Key, c, format)
	}
	return r.headers(path, a.Key, x.(headerSet), format)
}

// content returns the attribute of c under key, or that of its size when c is refused.
func (r *redactor) content(path []string, key string, c content, format Format) slog.Attr {
	if clean, _, err := r.Content(c.mediaType, c.body); err == nil {
		out := r.attr(path, slog.Any(key, json.RawMessage(clean)), format)
		if format == FormatJSON || r.standsAlone(out.Value) {
			return out
		}
	}
	return r.attr(path, slog.Int(key+"_size", len(c.body)), format)
}

// headers returns the group of h under key.
func (r *redactor) headers(path []string, key string, h headerSet, format Format) slog.Attr {
	as := h.given().Group()
	for i, a := range as {
		if slices.ContainsFunc(h[a.Key], func(v string) bool { return !utf8.ValidString(v) }) {
			as[i].Value = slog.StringValue(hidden)
		}
	}
	out := r.attr(path, slog.Attr{Key: key, Value: slog.GroupValue(as...)}, format)
	if format == FormatJSON || out.Value.Kind() != slog.KindGroup {
		return out
	}
	for i, a := range out.Value.Group() {
		if !r.standsAlone(a.Value) {
			out.Value.Group()[i].Value = slog.StringValue(hidden)
		}
	}
	return out
}

// standsAlone reports whether v, a redacted value, passes as it is through the writer beneath a text
// handler, and so does an attribute after it. The writer reads a line of text as a whole: the value
// of a name it finds as "Name:" runs to the end of the line, and a prefix such as "Bearer " at the
// end of v takes the attribute after it for its token.
func (r *redactor) standsAlone(v slog.Value) bool {
	s := v.String()
	if b, ok := byteSlice(v.Any()); ok {
		s = string(b)
	}
	if strings.ContainsAny(s, " =\"") { // what a text handler quotes
		s = strconv.Quote(s)
	}
	line := "value=" + s + " next=1"
	return r.Text(line) == line
}
