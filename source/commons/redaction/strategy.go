package redaction

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// strategyKind is what a [Strategy] puts in place of what a [Finder] found.
type strategyKind uint8

const (
	// strategyMarker replaces the text with the Strategy's marker.
	strategyMarker strategyKind = iota
	// strategyMask replaces every rune of the text with "*".
	strategyMask
	// strategyPartial keeps some runes of the text and replaces the rest with "*".
	strategyPartial
)

// Strategy is the part of a [Rule] that says what replaces what its [Finder] found: a marker
// ([Marker]), the text with every rune masked ([Mask]) or the text with some runes kept
// ([Partial]). Every Strategy carries a tag and its typed marker, "[REDACTED:<tag>]": a mask or
// partial Strategy writes the marker in place of a claimed JSON object, boolean or null, and
// wherever only part of the text is at hand, so it fails closed. Applying a Strategy to its own
// output changes nothing: no Finder matches a marker, and a mask or partial Strategy keeps the
// rune length of the text, so it keeps the same positions of its own output, which are already
// what it kept. The zero Strategy is the marker "[REDACTED]".
type Strategy struct {
	kind strategyKind
	tag  string
}

// Marker returns the Strategy that replaces what a Finder found with the marker
// "[REDACTED:<tag>]", or "[REDACTED]" when tag is empty. Marker panics when tag is neither empty
// nor a lower-case letter or digit followed by lower-case letters, digits, ".", "_" or "-".
func Marker(tag string) Strategy { return newStrategy(strategyMarker, tag) }

// Mask returns the Strategy that replaces every rune of what a Finder found with "*", so the
// text keeps its length in runes. Its marker is that of [Marker] with tag, and Mask panics on the
// tags Marker panics on.
func Mask(tag string) Strategy { return newStrategy(strategyMask, tag) }

// Partial returns the Strategy that keeps floor(0.3n) of the n runes of what a Finder found and
// replaces the rest with "*", so at least 70% of the text is replaced. When it keeps 2 runes or
// fewer they are the first ones; otherwise it keeps ceil(k/2) runes at the front and floor(k/2) at
// the end, for k kept runes. A text of 3 runes or fewer keeps none. Its marker is that of [Marker]
// with tag, and Partial panics on the tags Marker panics on.
func Partial(tag string) Strategy { return newStrategy(strategyPartial, tag) }

// newStrategy returns the Strategy of kind with tag, and panics on a tag [Marker] refuses.
func newStrategy(kind strategyKind, tag string) Strategy {
	if tag != "" && !tagPattern.MatchString(tag) {
		panic(fmt.Sprintf("redaction: invalid marker tag %q", tag))
	}
	return Strategy{kind: kind, tag: tag}
}

// marker returns the typed marker of s, "[REDACTED:<tag>]" or "[REDACTED]" for the empty tag.
func (s Strategy) marker() string { return marker(s.tag) }

// rewritesText reports whether s writes the text it replaces with runes masked, as a mask or a
// partial Strategy does, rather than its marker. Such a Strategy needs the whole text: where a
// writer holds only part of a value, it writes [Strategy.marker] instead.
func (s Strategy) rewritesText() bool { return s.kind != strategyMarker }

// apply returns what s puts in place of the whole text v and reports whether that differs from
// v, so applying s to its own output reports nothing replaced. A mask or partial Strategy leaves
// its own marker as it is, as it writes the marker in place of a value it cannot rewrite.
func (s Strategy) apply(v string) (string, bool) {
	var out string
	switch {
	case v == s.marker():
		out = v
	case s.kind == strategyMask:
		out = strings.Repeat("*", len([]rune(v)))
	case s.kind == strategyPartial:
		out = partial(v)
	default:
		out = s.marker()
	}
	return out, out != v
}

// partial returns v with the runes [Partial] keeps in place and every other rune "*".
func partial(v string) string {
	rs := []rune(v)
	n := len(rs)
	k := 3 * n / 10
	front, end := k, 0
	if k > 2 {
		front, end = (k+1)/2, k/2
	}
	for i := front; i < n-end; i++ {
		rs[i] = '*'
	}
	return string(rs)
}

// applyJSON returns the JSON text s puts in place of the JSON value raw that a Rule claims. A
// marker Strategy writes its marker as a JSON string. A mask or partial Strategy applies to the
// text of a string or a number and writes the result as a JSON string, applies to each element of
// an array, and writes its marker as a JSON string in place of an object, a boolean, null or raw
// that is not one JSON value.
func (s Strategy) applyJSON(raw string) string {
	if !s.rewritesText() {
		return quoteJSON(s.marker())
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil || dec.More() {
		return quoteJSON(s.marker())
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	// v holds only strings and slices of them, which encode.
	_ = enc.Encode(s.jsonValue(v))
	return strings.TrimSuffix(b.String(), "\n")
}

// jsonValue returns what a mask or partial s puts in place of the decoded JSON value v.
func (s Strategy) jsonValue(v any) any {
	switch v := v.(type) {
	case string:
		out, _ := s.apply(v)
		return out
	case json.Number:
		out, _ := s.apply(v.String())
		return out
	case []any:
		out := make([]any, len(v))
		for i, e := range v {
			out[i] = s.jsonValue(e)
		}
		return out
	default:
		return s.marker()
	}
}

// marker returns the marker of a rule with tag, "[REDACTED]" for the empty tag.
func marker(tag string) string {
	if tag == "" {
		return redacted
	}
	return "[REDACTED:" + tag + "]"
}
