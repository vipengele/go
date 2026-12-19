package logging

import (
	"bytes"
	"context"
	"encoding"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// redacted is the marker of a rule with no tag.
const redacted = "[REDACTED]"

// suffixChars is the character class of the run that follows a prefix.
const suffixChars = `[A-Za-z0-9_+/=.~-]`

// noMatch is a pattern that matches nothing, the alternation of no literals.
const noMatch = `[^\x00-\x{10FFFF}]`

// lineShape selects how [redactor.lineAs] reads a line.
type lineShape int

const (
	// shapeText reads a line as plain text: the value of "Name: value", and of the quoted key form
	// `"Name": value` a fragment of JSON carries, runs to the end of the line.
	shapeText lineShape = iota
	// shapeJSON reads a line as JSON: the value of "Name: value" inside a string, and the string
	// value of the key "Name", end at the closing unescaped quote, and a value of the key "Name"
	// of any other type becomes the marker of the key as a JSON string whole, so the line stays
	// valid JSON.
	shapeJSON
)

// shapeOf returns the shape of the whole line s: [shapeJSON] when s, without its surrounding
// white space, starts with "{" or "[" and is valid JSON, and [shapeText] otherwise.
func shapeOf(s []byte) lineShape {
	s = bytes.TrimSpace(s)
	if len(s) > 0 && (s[0] == '{' || s[0] == '[') && json.Valid(s) {
		return shapeJSON
	}
	return shapeText
}

// shapeOfStart returns the shape of a line known only by its start s: [shapeJSON] when s is a
// whole JSON line by [shapeOf], or when s, without its leading white space, starts with "{" and is
// the start of a JSON document, every token in it well formed and only the rest of the document
// missing; [shapeText] otherwise, including when s is all white space. A line that merely starts
// with "{", such as a Go %+v dump or "{Cookie: ...", is text: read as JSON, a header value in it
// would end at its first quote and the rest of the secret would be written. An unfinished "[" is
// text too, as "[" starts many plain log lines, such as "[INFO] ...".
func shapeOfStart(s []byte) lineShape {
	if shapeOf(s) == shapeJSON {
		return shapeJSON
	}
	s = bytes.TrimLeft(s, " \t\r")
	if len(s) == 0 || s[0] != '{' {
		return shapeText
	}
	dec := json.NewDecoder(bytes.NewReader(s))
	for {
		if _, err := dec.Token(); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return shapeJSON
			}
			return shapeText
		}
	}
}

// redactor redacts the secrets of a [Redaction] from text and from [slog] attributes. It is
// immutable after [newRedactor] and safe for concurrent use.
type redactor struct {
	// keys holds the tag of every key, by its [normaliseKey] form; the tag of a key of
	// [Redaction.Keys] alone is empty.
	keys map[string]string
	// foldPrefixes holds the prefixes of [Redaction.HTTP] when r holds it, which match in any
	// letter case and carry [credentialTag]; every other prefix carries no tag.
	foldPrefixes []string
	// prefix matches a prefix, in group 1, followed by its token: a prefix of foldPrefixes in any
	// letter case, so group 1 keeps the scheme as it is written, and any other prefix as given.
	prefix *regexp.Regexp
	// textHeader and jsonHeader match a key, its separator and the value the shape delimits after
	// them: a key that is not a word after what [nameStart] admits, and a word key of a rule set
	// after what [wordStart] admits. [headerSpan] reads the key and the value from a match.
	textHeader *regexp.Regexp
	jsonHeader *regexp.Regexp
	// jsonKey matches a key written as a JSON object key, the quoted name and the colon and white
	// space after it, in group 1, and the name alone, in group 2. The opening quote follows the
	// start of the text or a byte other than a backslash and then an even run of backslashes, so it
	// is not an escaped quote inside a string. The quote before the name is one of the starts
	// [nameStart] admits, so the key is the whole name, as for textHeader and jsonHeader.
	jsonKey *regexp.Regexp
	// base64String matches a JSON string whose content, in group 1, is a run of the standard
	// base64 alphabet and its padding, the form a [json.Encoder] gives a byte slice. The opening
	// quote follows what jsonKey's does, so it opens a string, and the content holds no backslash,
	// so the closing quote ends that string.
	base64String *regexp.Regexp
	// values are the value patterns.
	values []valueRule
	// rules is set when r holds any key, prefix or value pattern. A redactor with no rule changes
	// nothing, so [redactor.attr] hands every value on as it is.
	rules bool
}

// nameStart matches what precedes a key in textHeader and jsonHeader, so a key matches only
// whole: the start of the text, a byte that cannot be part of a key, neither a word character nor
// "-", or the JSON escape "\n", "\r" or "\t" of a line break or a tab inside a string, its letter
// in lower case as JSON writes it. A longer name that ends in a key, such as X-Authorization or
// my_cookie, is not that key.
const nameStart = `(?:^|[^\w-]|\\(?-i:[nrt]))`

// wordStart matches what precedes a word key, a key such as address or phone that is also an
// ordinary word, in textHeader and jsonHeader: the start of the text, a raw line break, a JSON
// escape as in [nameStart], or a byte that is neither a word character, "-" nor white space, each
// followed by any white space. "Address: x" at the start of a line, "details\naddress: x" after a
// line break and ", phone: x" after a delimiter match; "listen address: x" and "IP address: x",
// where the word follows another word, do not.
const wordStart = `(?:^|[^\w\s-]|[\r\n]|\\(?-i:[nrt]))\s*`

// headerSpan returns, for a match m of textHeader or jsonHeader, where its key starts and ends and
// where its value starts. Groups 1 to 3 hold what precedes a key that is not a word, the key and
// its separator, and the key alone; groups 4 to 6 hold the same for a word key.
func headerSpan(m []int) (key, keyEnd, value int) {
	if m[4] >= 0 {
		return m[6], m[7], m[5]
	}
	return m[12], m[13], m[11]
}

// newRedactor returns a redactor for the rules of red.
func newRedactor(red Redaction) *redactor {
	r := &redactor{keys: map[string]string{}}
	words := map[string]bool{}
	for _, name := range red.keys {
		if k := normaliseKey(name); k != "" {
			r.keys[k] = ""
		}
	}
	for _, set := range builtins() {
		if red.sets&set.set == 0 {
			continue
		}
		for _, rule := range set.keys {
			for _, name := range rule.names {
				r.keys[normaliseKey(name)] = rule.tag
			}
		}
		for _, name := range set.words {
			words[normaliseKey(name)] = true
		}
		r.values = append(r.values, set.values...)
	}
	r.values = append(r.values, red.patterns...)
	prefixes := red.prefixes
	if red.sets&setHTTP != 0 {
		r.foldPrefixes = httpPrefixes()
		prefixes = slices.Concat(r.foldPrefixes, prefixes)
	}

	// The alternations try the longest literal first, so a prefix or key that extends another
	// matches whole: Proxy-Authorization ahead of Authorization.
	prefixAlt := alternation(nonEmpty(prefixes), r.prefixPattern)
	names := slices.Sorted(maps.Keys(r.keys))
	var keyNames, wordNames []string
	for _, k := range names {
		if words[k] {
			wordNames = append(wordNames, k)
		} else {
			keyNames = append(keyNames, k)
		}
	}
	nameAlt := alternation(names, keyPattern)
	keyAlt, wordAlt := alternation(keyNames, keyPattern), alternation(wordNames, keyPattern)
	r.rules = len(r.keys) > 0 || len(r.values) > 0 || len(nonEmpty(prefixes)) > 0
	r.prefix = regexp.MustCompile(`(` + prefixAlt + `)` + suffixChars + `+`)
	header := func(sep, value string) *regexp.Regexp {
		return regexp.MustCompile(`(?i)(?:(` + nameStart + `)((` + keyAlt + `)` + sep + `)|(` +
			wordStart + `)((` + wordAlt + `)` + sep + `))` + value)
	}
	r.textHeader = header(`"?\s*:\s*`, `[^\r\n]*`)
	r.jsonHeader = header(`(?:"\s*:\s*"|\s*:\s*)`, `(?:[^"\\]|\\.)*`)
	r.jsonKey = regexp.MustCompile(`(?i)(?:^|[^\\])(?:\\\\)*("(` + nameAlt + `)"\s*:\s*)`)
	r.base64String = regexp.MustCompile(`(?:^|[^\\])(?:\\\\)*"([A-Za-z0-9+/]+=*)"`)
	return r
}

// nonEmpty returns the distinct non-empty strings of ss.
func nonEmpty(ss []string) []string {
	out := slices.DeleteFunc(slices.Clone(ss), func(s string) bool { return s == "" })
	slices.Sort(out)
	return slices.Compact(out)
}

// alternation returns a regular expression alternation of the literals ss, longest literal first,
// each written as pattern returns it, and [noMatch] when ss is empty.
func alternation(ss []string, pattern func(string) string) string {
	if len(ss) == 0 {
		return noMatch
	}
	sorted := slices.Clone(ss)
	slices.SortStableFunc(sorted, func(a, b string) int { return len(b) - len(a) })
	patterns := make([]string, len(sorted))
	for i, s := range sorted {
		patterns[i] = pattern(s)
	}
	return strings.Join(patterns, "|")
}

// prefixPattern returns the pattern of the prefix s: a prefix of foldPrefixes in any letter case,
// and any other prefix as written.
func (r *redactor) prefixPattern(s string) string {
	if slices.Contains(r.foldPrefixes, s) {
		return `(?i:` + regexp.QuoteMeta(s) + `)`
	}
	return regexp.QuoteMeta(s)
}

// prefixMarker returns the marker of the prefix p as it is written in the text.
func (r *redactor) prefixMarker(p string) string {
	for _, f := range r.foldPrefixes {
		if strings.EqualFold(p, f) {
			return marker(credentialTag)
		}
	}
	return redacted
}

// keyMarker returns the marker of key and reports whether key is a key the redactor redacts,
// matched normalised.
func (r *redactor) keyMarker(key string) (string, bool) {
	tag, ok := r.keys[normaliseKey(key)]
	return marker(tag), ok
}

// line returns the whole line s with every secret replaced, reading s by its [shapeOf].
func (r *redactor) line(s string) string { return r.lineAs(s, shapeOf([]byte(s))) }

// lineAs returns s with every secret replaced, reading s as shape: key values first, then prefixed
// tokens, then value patterns. Redacting its own output again changes nothing, as a marker is
// neither a token nor a key, and a value pattern match inside a marker is left alone.
func (r *redactor) lineAs(s string, shape lineShape) string {
	return r.lineFrom(s, shape, jsonString{})
}

// lineFrom returns s redacted as [redactor.lineAs] does, with s the rest of a line whose earlier
// bytes leave a JSON line in the string state at: a value pattern match in s is inside a string as
// the whole line has it, not as s alone would.
func (r *redactor) lineFrom(s string, shape lineShape, at jsonString) string {
	header := r.textHeader
	if shape == shapeJSON {
		header = r.jsonHeader
		s = r.jsonValues(s)
	}
	s = r.replaceKeys(header, s)
	s = r.replacePrefixes(s)
	return r.replaceValues(s, shape, at)
}

// replaceKeys returns s with the value of every match of header, textHeader or jsonHeader,
// replaced by the marker of its key.
func (r *redactor) replaceKeys(header *regexp.Regexp, s string) string {
	ms := header.FindAllStringSubmatchIndex(s, -1)
	if ms == nil {
		return s
	}
	var b strings.Builder
	last := 0
	for _, m := range ms {
		key, keyEnd, value := headerSpan(m)
		b.WriteString(s[last:value])
		mk, _ := r.keyMarker(s[key:keyEnd])
		b.WriteString(mk)
		last = m[1]
	}
	b.WriteString(s[last:])
	return b.String()
}

// replacePrefixes returns s with the token after every prefix replaced by the prefix's marker.
func (r *redactor) replacePrefixes(s string) string {
	ms := r.prefix.FindAllStringSubmatchIndex(s, -1)
	if ms == nil {
		return s
	}
	var b strings.Builder
	last := 0
	for _, m := range ms {
		b.WriteString(s[last:m[3]])
		b.WriteString(r.prefixMarker(s[m[2]:m[3]]))
		last = m[1]
	}
	b.WriteString(s[last:])
	return b.String()
}

// valueMatch is a match of a value pattern that is redacted: s[start:end] becomes repl. found
// reports a span a rule's finder returned, which may lie inside a longer number.
type valueMatch struct {
	start, end int
	repl       string
	found      bool
}

// valueMatches returns, in order and not overlapping, the matches of the value patterns in s, read
// as shape, that are redacted: those a pattern's validator accepts, or the spans its finder
// returns for a match, that overlap no marker and, in
// a JSON line, that hold no quote or backslash and are inside a string or a whole number outside
// one. A whole number outside a string is replaced by the marker as a JSON string. In a JSON line
// a match that starts inside an escape, such as the "n" of "\nname@example.com", is matched again
// from the end of that escape. Of two overlapping matches the one that starts first is kept, and
// of two that start together the longer. at is the string state at the start of s, the zero
// [jsonString] when s starts a line.
func (r *redactor) valueMatches(s string, shape lineShape, at jsonString) []valueMatch {
	if len(r.values) == 0 {
		return nil
	}
	markers := markerPattern.FindAllStringIndex(s, -1)
	var out []valueMatch
	for _, v := range r.values {
		covered := 0
		for _, m := range v.re.FindAllStringIndex(s, -1) {
			start, end := m[0], m[1]
			if shape == shapeJSON {
				if esc, ok := escapeEnd(s, start, at); ok {
					again := v.re.FindStringIndex(s[esc:end])
					if again == nil || again[0] != 0 {
						continue
					}
					start, end = esc, esc+again[1]
				}
				if strings.ContainsAny(s[start:end], `"\`) {
					continue
				}
			}
			if end == start || overlaps(markers, start, end) {
				continue
			}
			if v.find != nil {
				// The finder has read the whole run of this match; running it again per match
				// would make the work quadratic in the length of the run.
				if start < covered {
					continue
				}
				spans, runEnd := v.find(s, start, end)
				covered = runEnd
				for _, sp := range spans {
					if !overlaps(markers, sp[0], sp[1]) {
						out = append(out, valueMatch{start: sp[0], end: sp[1], repl: marker(v.tag), found: true})
					}
				}
				continue
			}
			if v.validate != nil && !v.validate(s[start:end]) {
				continue
			}
			out = append(out, valueMatch{start: start, end: end, repl: marker(v.tag)})
		}
	}
	slices.SortFunc(out, func(a, b valueMatch) int {
		if a.start != b.start {
			return a.start - b.start
		}
		return b.end - a.end
	})
	kept := out[:0]
	for _, m := range out {
		if len(kept) == 0 || m.start >= kept[len(kept)-1].end {
			kept = append(kept, m)
		}
	}
	if shape == shapeJSON {
		kept = outsideStrings(s, kept, at)
	}
	return kept
}

// outsideStrings returns ms, the matches of value patterns in the JSON text s, without those
// outside a string that are not a whole number, and with the replacement of a whole number outside
// a string quoted. A span a finder returned inside a whole number outside a string is widened to
// that number, so a card number found among the digits of a longer number replaces the number
// whole and the line stays valid JSON. Whether a match is inside a string is read from the state at
// at the start of s.
func outsideStrings(s string, ms []valueMatch, at jsonString) []valueMatch {
	pos := 0
	out := ms[:0]
	for _, m := range ms {
		at = at.advance(s[pos:m.start])
		pos = m.start
		if len(out) > 0 && m.start < out[len(out)-1].end {
			continue
		}
		if at.in {
			out = append(out, m)
			continue
		}
		start, end := m.start, m.end
		for m.found && start > 0 && isDigit(s[start-1]) {
			start--
		}
		for m.found && end < len(s) && isDigit(s[end]) {
			end++
		}
		if wholeNumber(s, start, end) {
			m.start, m.end, m.repl = start, end, `"`+m.repl+`"`
			out = append(out, m)
		}
	}
	return out
}

// jsonString is where a byte of a JSON line stands among its strings: in reports that it is inside
// a string, escaped that it is the byte a backslash inside a string escapes, and hex how many of the
// four hex digits of a "\u" escape are still to come.
type jsonString struct {
	in, escaped bool
	hex         uint8
}

// advance returns the state after the bytes of s, read from the state k.
func (k jsonString) advance(s string) jsonString {
	for i := range len(s) {
		switch c := s[i]; {
		case k.hex > 0:
			k.hex--
		case k.escaped:
			k.escaped = false
			if c == 'u' {
				k.hex = 4
			}
		case k.in && c == '\\':
			k.escaped = true
		case c == '"':
			k.in = !k.in
		}
	}
	return k
}

// wholeNumber reports whether s[start:end] is all digits and a whole JSON value: after white space
// it follows the start of s, a colon, a comma or "[", and comes before the end of s, a comma, "]"
// or "}".
func wholeNumber(s string, start, end int) bool {
	if digits(s[start:end]) != s[start:end] {
		return false
	}
	before := strings.TrimRight(s[:start], " \t\r\n")
	after := strings.TrimLeft(s[end:], " \t\r\n")
	return (before == "" || strings.ContainsRune(":,[", rune(before[len(before)-1]))) &&
		(after == "" || strings.ContainsRune(",]}", rune(after[0])))
}

// overlaps reports whether s[start:end] overlaps any of the spans.
func overlaps(spans [][]int, start, end int) bool {
	for _, sp := range spans {
		if start < sp[1] && sp[0] < end {
			return true
		}
	}
	return false
}

// escapeEnd returns the end of the JSON string escape that s[i] lies inside, after its backslash,
// and reports whether there is one: s[i] is the byte a backslash escapes, or one of the four hex
// digits of a "\u" escape. at is the string state at the start of s; when it is escaped, s[0] is
// the byte a backslash before s escapes, and when it has hex digits pending, s starts with them.
func escapeEnd(s string, i int, at jsonString) (int, bool) {
	if i < int(at.hex) {
		return min(int(at.hex), len(s)), true
	}
	if at.escaped {
		// The escape opened by the backslash before s.
		end := 1
		if s[0] == 'u' {
			end = 5
		}
		if i < end {
			return min(end, len(s)), true
		}
	}
	from := max(0, i-5)
	j := strings.LastIndexByte(s[from:i], '\\')
	if j < 0 {
		return 0, false
	}
	j += from
	k := j
	for k > 0 && s[k-1] == '\\' {
		k--
	}
	run := j - k // [lydite:exclude_from_mutation][j+k and j-k have the same parity, the only thing read of run]
	if k == 0 && at.escaped {
		// s[0] is the byte the backslash before s escapes.
		run++
	}
	if run%2 == 1 {
		return 0, false
	}
	end := j + 2
	if j+1 < len(s) && s[j+1] == 'u' {
		end = j + 6
	}
	if i < end {
		return min(end, len(s)), true
	}
	return 0, false
}

// replaceValues returns s, read as shape, with every match [redactor.valueMatches] finds replaced.
// at is the string state at the start of s, as [redactor.valueMatches] reads it.
func (r *redactor) replaceValues(s string, shape lineShape, at jsonString) string {
	ms := r.valueMatches(s, shape, at)
	if len(ms) == 0 {
		return s
	}
	var b strings.Builder
	last := 0
	for _, m := range ms {
		b.WriteString(s[last:m.start])
		b.WriteString(m.repl)
		last = m.end
	}
	b.WriteString(s[last:])
	return b.String()
}

// headerValue is the value of a key in JSON text that is not a string.
type headerValue struct {
	// start is where the key's match starts, value where the value starts and end where it ends.
	start, value, end int
	// marker is the marker of the key.
	marker string
	// open holds the state of the skip over the value when it runs to the end of the text, and is
	// nil when the value ends inside it.
	open *jsonSkip
}

// headerValues returns, in order, the values of the keys in the JSON text s that are not strings:
// an array, an object, a number, a boolean or null, including one that runs to the end of s. A key
// whose value has not started before the end of s has none. A string value is left to the
// jsonHeader pattern, which ends it at its closing unescaped quote.
func (r *redactor) headerValues(s string) []headerValue {
	var out []headerValue
	for from := 0; ; {
		m := r.jsonKey.FindStringSubmatchIndex(s[from:])
		if m == nil {
			break
		}
		start, value := from+m[2], from+m[3]
		if value == len(s) || s[value] == '"' {
			from = value
			continue
		}
		mk, _ := r.keyMarker(s[from+m[4] : from+m[5]])
		end, open := skipJSONValue(s, value)
		out = append(out, headerValue{start: start, value: value, end: end, marker: mk, open: open})
		from = end
	}
	return out
}

// jsonValues returns the JSON text s with every value [redactor.headerValues] finds replaced by
// the marker of its key as a JSON string.
func (r *redactor) jsonValues(s string) string {
	values := r.headerValues(s)
	if len(values) == 0 {
		return s
	}
	var b strings.Builder
	last := 0
	for _, v := range values {
		b.WriteString(s[last:v.value])
		b.WriteString(`"` + v.marker + `"`)
		last = v.end
	}
	b.WriteString(s[last:])
	return b.String()
}

// jsonSkip is the state of a skip over one JSON value that is not a string, a byte at a time.
type jsonSkip struct {
	// scalar reports a number, a boolean or null, which ends before the first delimiter; any
	// other value is an array or an object, which ends with the bracket that closes it.
	scalar bool
	// depth is the number of arrays and objects open, inString reports a position inside a
	// string of the value, and escaped one right after a backslash in that string.
	depth             int
	inString, escaped bool
}

// skipStep is where a byte stands relative to the value a [jsonSkip] skips.
type skipStep int

const (
	// skipInside is a byte of the value that is not its last.
	skipInside skipStep = iota
	// skipLast is the last byte of the value, the bracket that closes it.
	skipLast
	// skipAfter is the first byte after the value, the delimiter that ends a scalar or a newline.
	skipAfter
)

// next advances the skip over c and returns where c stands relative to the value. A newline ends
// the value, as it ends the line.
func (k *jsonSkip) next(c byte) skipStep {
	if c == '\n' {
		return skipAfter
	}
	if k.scalar {
		if strings.IndexByte(",}] \t\r", c) >= 0 {
			return skipAfter
		}
		return skipInside
	}
	switch {
	case k.inString && k.escaped:
		k.escaped = false
	case k.inString && c == '\\':
		k.escaped = true
	case k.inString:
		k.inString = c != '"'
	case c == '"':
		k.inString = true
	case c == '{' || c == '[':
		k.depth++
	case c == '}' || c == ']':
		k.depth--
		if k.depth == 0 {
			return skipLast
		}
	}
	return skipInside
}

// skipJSONValue returns where the value that starts at s[i], not a string, ends: after its
// closing bracket, before the delimiter that ends a scalar, or at the end of s, together with
// the state of the skip when the value runs to the end of s.
func skipJSONValue(s string, i int) (int, *jsonSkip) {
	k := &jsonSkip{scalar: s[i] != '{' && s[i] != '['}
	for j := i; j < len(s); j++ {
		switch k.next(s[j]) {
		case skipLast:
			return j + 1, nil
		case skipAfter:
			return j, nil
		case skipInside:
		}
	}
	return len(s), k
}

// text returns s, a message or an attribute's string value, with every secret replaced, read by
// its shape as a line is.
func (r *redactor) text(s string) string { return r.line(s) }

// attr returns a with its value resolved and every secret in it replaced, at any group depth,
// for a handler of format. The whole value of an attribute whose key is a key of the redactor
// becomes the marker of that key. A value of kind [slog.KindAny] is redacted by [redactor.anyValue].
// A redactor with no rule returns a with its value resolved and otherwise as it is, so a value of
// kind [slog.KindAny], an error included, keeps its type.
func (r *redactor) attr(a slog.Attr, format Format) slog.Attr {
	a.Value = a.Value.Resolve()
	if !r.rules {
		return a
	}
	if mk, ok := r.keyMarker(a.Key); ok {
		return slog.String(a.Key, mk)
	}
	switch a.Value.Kind() {
	case slog.KindString:
		a.Value = slog.StringValue(r.text(a.Value.String()))
	case slog.KindGroup:
		a.Value = slog.GroupValue(r.attrs(a.Value.Group(), format)...)
	case slog.KindAny:
		a.Value = r.anyValue(a.Value, format)
	case slog.KindInt64:
		a.Value = r.number(a.Value, strconv.FormatInt(a.Value.Int64(), 10))
	case slog.KindUint64:
		a.Value = r.number(a.Value, strconv.FormatUint(a.Value.Uint64(), 10))
	case slog.KindFloat64:
		if f := a.Value.Float64(); f >= 0 && f < 1e19 && f == math.Trunc(f) {
			a.Value = r.number(a.Value, strconv.FormatFloat(f, 'f', -1, 64))
		}
	default:
	}
	return a
}

// number returns v, an integer value or a float holding an integer, whose decimal form is s, as
// the string the redacted s is when a value rule matches it, so a card number logged as a number
// is redacted as one logged as a string; any other number is returned as it is, of its own kind.
func (r *redactor) number(v slog.Value, s string) slog.Value {
	if len(r.values) == 0 {
		return v
	}
	if out := r.text(s); out != s {
		return slog.StringValue(out)
	}
	return v
}

// attrs returns as with every attribute redacted by [redactor.attr].
func (r *redactor) attrs(as []slog.Attr, format Format) []slog.Attr {
	out := make([]slog.Attr, len(as))
	for i, a := range as {
		out[i] = r.attr(a, format)
	}
	return out
}

// anyValue returns v, of kind [slog.KindAny], rendered once in the form the [slog] handler of
// format writes and redacted in that form, so the text checked is the text written.
//
// For [FormatJSON] the form is the error text of an error that is not a [json.Marshaler],
// and the value as a [json.Encoder] encodes it otherwise, a [encoding.TextMarshaler] as its text
// in a JSON string; the encoded value is read as JSON, so a key at any depth has its value
// redacted whatever its type, and it is handed on as a [json.RawMessage], so an object stays an
// object. A string in the encoded value that is the base64 form of bytes holding a secret is
// replaced by those bytes as a JSON string, redacted, by [redactor.decodeBytes]: a [json.Encoder]
// writes a byte slice in base64, at any depth, unless its type is a [json.Marshaler] or a
// [encoding.TextMarshaler], and whatever the value's own marshaling writes is read the same way.
// A byte array the encoder writes as a JSON array of its decimal byte values, at any depth, is
// checked as its bytes, and when they hold a secret that array is replaced by those bytes as a
// JSON string, redacted, by [redactor.jsonBytes]; a value with no such secret is written exactly
// as the encoder writes it.
// For [FormatText] the form is the text of a [encoding.TextAppender] or
// [encoding.TextMarshaler], and the %+v form otherwise, which is the Error or String of an error
// or a [fmt.Stringer]; it is handed on as a string, which the text handler writes as it would
// have written v. A byte slice, which the text handler writes quoted, is checked as its bytes and
// replaced only when they hold a secret. A byte slice or byte array inside the value, which %+v
// writes as its decimal byte values, is checked as its bytes too, and when they hold a secret its
// decimal form is replaced by those bytes, redacted, as a quoted string, by
// [redactor.secretBytes]; a value with no such secret is written exactly as %+v writes it.
//
// The rendered value is a string or a [json.RawMessage], so a handler downstream of a redactor
// with any rule receives text where the record held an error or another value, and cannot
// inspect its type with [errors.As]. A redactor with no rule does not render, and hands the value
// on as it is.
//
// A value whose rendering panics is handed on unchanged, and the handler writes its own panic
// text. A value whose rendering fails has the "!ERROR:" text the handler writes for the failure
// checked, and is replaced by it, redacted, only when that text holds a secret.
func (r *redactor) anyValue(v slog.Value, format Format) slog.Value {
	if format == FormatJSON {
		return r.jsonAny(v)
	}
	return r.textAny(v)
}

// jsonAny is [redactor.anyValue] for [FormatJSON].
func (r *redactor) jsonAny(v slog.Value) slog.Value {
	a := v.Any()
	if err, ok := a.(error); ok {
		if _, jm := a.(json.Marshaler); !jm {
			s, err := render(func() (string, error) { return err.Error(), nil })
			if err != nil {
				return v
			}
			return slog.StringValue(r.text(s))
		}
	}
	s, err := render(func() (string, error) { return encodeJSON(a) })
	if err != nil {
		return r.failed(v, err)
	}
	for _, sub := range r.jsonBytes(a) {
		s = replaceOutsideStrings(s, sub.form, sub.clean)
	}
	clean := r.lineAs(r.decodeBytes(s), shapeJSON)
	if clean != s && !json.Valid([]byte(clean)) {
		return slog.StringValue(clean)
	}
	return slog.AnyValue(json.RawMessage(clean))
}

// decodeBytes returns the JSON text s with every string that is the base64 form of bytes holding a
// secret replaced by those bytes as a JSON string, redacted by [redactor.text], and every other
// string as it is. The bytes decoded before an error in the base64 are checked as well, so a
// string with its padding cut still has its secret found.
func (r *redactor) decodeBytes(s string) string {
	var b strings.Builder
	last := 0
	for _, m := range r.base64String.FindAllStringSubmatchIndex(s, -1) {
		raw, _ := base64.StdEncoding.DecodeString(s[m[2]:m[3]])
		clean := r.text(string(raw))
		if clean == string(raw) {
			continue
		}
		quoted, _ := encodeJSON(clean)
		b.WriteString(s[last : m[2]-1])
		b.WriteString(quoted)
		last = m[3] + 1
	}
	b.WriteString(s[last:])
	return b.String()
}

// textAny is [redactor.anyValue] for [FormatText].
func (r *redactor) textAny(v slog.Value) slog.Value {
	a := v.Any()
	var text func() (string, error)
	switch t := a.(type) {
	case encoding.TextAppender:
		text = func() (string, error) {
			b, err := t.AppendText(nil)
			return string(b), err
		}
	case encoding.TextMarshaler:
		text = func() (string, error) {
			b, err := t.MarshalText()
			return string(b), err
		}
	default:
		if bs, ok := byteSlice(a); ok {
			if clean := r.text(string(bs)); clean != string(bs) {
				return slog.StringValue(clean)
			}
			return v
		}
		s := fmt.Sprintf("%+v", a)
		for _, sub := range r.secretBytes(a) {
			s = strings.ReplaceAll(s, sub.form, sub.clean)
		}
		return slog.StringValue(r.text(s))
	}
	s, err := render(text)
	if err != nil {
		return r.failed(v, err)
	}
	return slog.StringValue(r.text(s))
}

// bytesSub replaces, in the %+v or JSON form of a value, the decimal form of a byte slice or byte
// array whose bytes hold a secret, such as "[67 111 111]" or "[67,111,111]", by clean, those bytes
// redacted and quoted.
type bytesSub struct{ form, clean string }

// secretBytes returns a [bytesSub] for each byte slice and byte array inside a, the value %+v
// prints, whose bytes hold a secret. %+v writes such bytes as their decimal values, which no
// pattern matches. The walk reads what %+v reads: exported and unexported fields, the elements of
// slices and arrays, the keys and values of maps, and what an interface holds, and it follows a
// pointer only at the top, as %+v prints "&{...}" there and an address below. It therefore ends
// whenever %+v does: a value that holds itself through a pointer is cut at that pointer by both,
// and one that holds itself through a map, a slice or an interface %+v cannot print either.
func (r *redactor) secretBytes(a any) []bytesSub {
	v := reflect.ValueOf(a)
	if v.Kind() == reflect.Pointer {
		v = v.Elem()
	}
	var subs []bytesSub
	r.walkBytes(v, &subs)
	return subs
}

// walkBytes appends to subs a [bytesSub] for each byte slice and byte array in v whose bytes hold
// a secret, as [redactor.secretBytes] walks it. Values are read without Interface, so unexported
// fields are read too.
func (r *redactor) walkBytes(v reflect.Value, subs *[]bytesSub) {
	switch v.Kind() {
	case reflect.Slice, reflect.Array:
		if v.Type().Elem().Kind() == reflect.Uint8 {
			if b, clean, ok := r.heldSecret(v); ok {
				*subs = append(*subs, bytesSub{form: fmt.Sprintf("%d", b), clean: strconv.Quote(clean)})
			}
			return
		}
		for i := range v.Len() {
			r.walkBytes(v.Index(i), subs)
		}
	case reflect.Map:
		for it := v.MapRange(); it.Next(); {
			r.walkBytes(it.Key(), subs)
			r.walkBytes(it.Value(), subs)
		}
	case reflect.Struct:
		for i := range v.NumField() {
			r.walkBytes(v.Field(i), subs)
		}
	case reflect.Interface:
		r.walkBytes(v.Elem(), subs)
	default:
	}
}

// heldSecret returns the bytes of v, a byte slice or byte array, and those bytes redacted by
// [redactor.text], and reports whether they hold a secret. Each element is copied by SetUint, which
// stores the value of a uint8 element whole. Bytes and Copy do not read every such slice or array:
// Bytes refuses an array that is not addressable, and Copy one read through an unexported field.
func (r *redactor) heldSecret(v reflect.Value) (b []byte, clean string, ok bool) {
	b = make([]byte, v.Len())
	dst := reflect.ValueOf(b)
	for i := range b {
		dst.Index(i).SetUint(v.Index(i).Uint())
	}
	clean = r.text(string(b))
	return b, clean, clean != string(b)
}

// jsonBytes returns a [bytesSub] for each byte array inside a whose bytes hold a secret and which
// a [json.Encoder] writes as a JSON array of its decimal byte values, such as "[67,111,111]",
// with clean those bytes, redacted, as a JSON string. No pattern matches the decimal form. The
// walk reads what the encoder writes, by [jsonWalk.walk].
func (r *redactor) jsonBytes(a any) []bytesSub {
	w := jsonWalk{r: r}
	w.walk(reflect.ValueOf(a))
	return w.subs
}

// jsonWalk is the state of [redactor.jsonBytes]'s walk.
type jsonWalk struct {
	r    *redactor
	subs []bytesSub
	// visited holds every pointer, map and slice the walk has read, so it reads each once and
	// ends on a value that holds itself.
	visited map[jsonVisit]bool
}

// jsonVisit identifies a pointer, map or slice by its address, its type and, for a slice, its
// length: a pointer to a struct and one to its first field share an address, as do two slices of
// one array, and each holds what the other does not.
type jsonVisit struct {
	ptr uintptr
	n   int
	t   reflect.Type
}

// walk appends to w.subs a [bytesSub] for each byte array in v that a [json.Encoder] writes as its
// decimal byte values, following the encoder's rules. A value whose type is a [json.Marshaler]
// or a [encoding.TextMarshaler], or whose pointer type is one when v is addressable, is written by
// its method and not read. A byte slice is written in base64, which [redactor.decodeBytes] reads,
// or element by element by the methods of its element type. A byte array is written as its
// decimal byte values unless its element type has those methods, the pointer's when the array is
// addressable. A struct is read through the fields the encoder writes, by [jsonField]; a map
// through its values, as a key the encoder accepts is a string, a number or the text of a
// [encoding.TextMarshaler]; a pointer and an interface through what they hold.
func (w *jsonWalk) walk(v reflect.Value) {
	if !v.IsValid() || marshals(v.Type(), v.CanAddr()) || w.seen(v) {
		return
	}
	switch v.Kind() {
	case reflect.Slice, reflect.Array:
		t := v.Type()
		if t.Elem().Kind() != reflect.Uint8 {
			for i := range v.Len() {
				w.walk(v.Index(i))
			}
		} else if t.Kind() == reflect.Array && !marshals(t.Elem(), v.CanAddr()) {
			if b, clean, ok := w.r.heldSecret(v); ok {
				quoted, _ := encodeJSON(clean)
				w.subs = append(w.subs, bytesSub{form: strings.ReplaceAll(fmt.Sprintf("%d", b), " ", ","), clean: quoted})
			}
		}
	case reflect.Map:
		for it := v.MapRange(); it.Next(); {
			w.walk(it.Value())
		}
	case reflect.Struct:
		for i := range v.NumField() {
			if jsonField(v.Type().Field(i)) {
				w.walk(v.Field(i))
			}
		}
	case reflect.Pointer, reflect.Interface:
		w.walk(v.Elem())
	default:
	}
}

// seen reports whether v, a pointer, a map or a slice, was read before, and records it as read.
// It reports false for a value of any other kind.
func (w *jsonWalk) seen(v reflect.Value) bool {
	key := jsonVisit{t: v.Type()}
	switch v.Kind() {
	case reflect.Slice:
		key.n = v.Len()
		key.ptr = v.Pointer()
	case reflect.Pointer, reflect.Map:
		key.ptr = v.Pointer()
	default:
		return false
	}
	if w.visited[key] {
		return true
	}
	if w.visited == nil {
		w.visited = map[jsonVisit]bool{}
	}
	w.visited[key] = true
	return false
}

// marshals reports whether a [json.Encoder] writes a value of type t by its own MarshalJSON or
// MarshalText: when t has the method, or when the value is addressable and t's pointer type has
// it.
func marshals(t reflect.Type, addressable bool) bool {
	jm := reflect.TypeFor[json.Marshaler]()
	tm := reflect.TypeFor[encoding.TextMarshaler]()
	if t.Implements(jm) || t.Implements(tm) {
		return true
	}
	p := reflect.PointerTo(t)
	return addressable && (p.Implements(jm) || p.Implements(tm))
}

// jsonField reports whether a [json.Encoder] reads the struct field f: an exported field, and an
// embedded struct or pointer to a struct whatever its name, whose exported fields the encoder
// writes, unless the field's tag is `json:"-"`. Where the encoder drops a field whose name
// another field at a shallower depth shares, the walk reads it still, and only finds bytes the
// encoded text does not hold.
func jsonField(f reflect.StructField) bool {
	if f.Tag.Get("json") == "-" {
		return false
	}
	t := f.Type
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return f.IsExported() || f.Anonymous && t.Kind() == reflect.Struct
}

// replaceOutsideStrings returns the JSON text s with every occurrence of old that starts outside
// a string replaced by repl; an occurrence inside a string is text the value holds, not a value of
// its own.
func replaceOutsideStrings(s, old, repl string) string {
	var b strings.Builder
	last := 0
	inString, escaped := false, false
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case escaped:
			escaped = false
		case c == '\\':
			escaped = true
		case c == '"':
			inString = !inString
		case !inString && strings.HasPrefix(s[i:], old):
			b.WriteString(s[last:i])
			b.WriteString(repl)
			i += len(old)
			last = i
			continue
		}
		i++
	}
	b.WriteString(s[last:])
	return b.String()
}

// failed returns v, whose rendering failed with err, replaced by the "!ERROR:" text a handler
// writes for the failure, redacted, when that text holds a secret, and v unchanged otherwise. A
// rendering that panicked leaves v unchanged.
func (r *redactor) failed(v slog.Value, err error) slog.Value {
	if errors.Is(err, errRenderPanic) {
		return v
	}
	s := "!ERROR:" + err.Error()
	if clean := r.text(s); clean != s {
		return slog.StringValue(clean)
	}
	return v
}

// errRenderPanic is the error of a rendering that panicked.
var errRenderPanic = errors.New("rendering panicked")

// render returns what f returns, and [errRenderPanic] when f panics: the handler then renders the
// value itself and writes its own text for the panic.
func render(f func() (string, error)) (s string, err error) {
	defer func() {
		if recover() != nil {
			s, err = "", errRenderPanic
		}
	}()
	return f()
}

// encodeJSON returns v encoded as the [slog] JSON handler encodes it, by a [json.Encoder] that
// does not escape HTML, without the trailing newline.
func encodeJSON(v any) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}

// byteSlice returns a as a byte slice when its underlying type is one, as the [slog] text
// handler tests it.
func byteSlice(a any) ([]byte, bool) {
	if bs, ok := a.([]byte); ok {
		return bs, true
	}
	t := reflect.TypeOf(a)
	if t != nil && t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8 {
		return reflect.ValueOf(a).Bytes(), true
	}
	return nil, false
}

// redactingHandler is a [slog.Handler] that redacts the message and every attribute of a record,
// and every attribute given to WithAttrs, before handing them to next.
type redactingHandler struct {
	next slog.Handler
	r    *redactor
	// format is the format next writes, which decides the form a value of kind [slog.KindAny]
	// is rendered and redacted in.
	format Format
	// follow is set when next writes through the [slog] default as it is at each record. format
	// is then read from that handler at each record, and every WithAttrs and WithGroup call is
	// kept in ds unredacted and applied to next at each record, its attributes redacted in that
	// format, so a value of kind [slog.KindAny] is rendered in the form the default writes.
	follow bool
	ds     []derivation
}

// newRedactingHandler returns a handler that redacts with r and writes through next, a [slog]
// handler of format: [slog.JSONHandler] for [FormatJSON] and [slog.TextHandler] otherwise.
func newRedactingHandler(next slog.Handler, r *redactor, format Format) slog.Handler {
	return &redactingHandler{next: next, r: r, format: format}
}

// newFollowingHandler returns a handler that redacts with r and writes through next, which
// writes through the [slog] default as it is at each record, in the format of that default.
func newFollowingHandler(next slog.Handler, r *redactor) slog.Handler {
	return &redactingHandler{next: next, r: r, follow: true}
}

// defaultFormat returns the format the handler of [slog.Default] writes a value of kind
// [slog.KindAny] in: that of a redacting handler of this package, [FormatJSON] for a
// [slog.JSONHandler], and [FormatText] for any other handler. The handler of a [Logger] reports
// the format of the redacting handler beneath its enrichment.
func defaultFormat() Format {
	switch h := unwrapExecctx(slog.Default().Handler()).(type) {
	case *redactingHandler:
		return h.format
	case *slog.JSONHandler:
		return FormatJSON
	default:
		return FormatText
	}
}

// Enabled reports whether next handles records at level.
func (h *redactingHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

// Handle hands next a copy of rec with its message and attributes redacted.
func (h *redactingHandler) Handle(ctx context.Context, rec slog.Record) error {
	next, format := h.next, h.format
	if h.follow {
		format = defaultFormat()
		for _, d := range h.ds {
			if d.group != "" {
				next = next.WithGroup(d.group)
			} else {
				next = next.WithAttrs(h.r.attrs(d.attrs, format))
			}
		}
	}
	out := slog.NewRecord(rec.Time, rec.Level, h.r.text(rec.Message), rec.PC)
	rec.Attrs(func(a slog.Attr) bool {
		out.AddAttrs(h.r.attr(a, format))
		return true
	})
	return next.Handle(ctx, out)
}

// WithAttrs returns a handler whose next carries attrs, redacted.
func (h *redactingHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	if h.follow {
		if len(attrs) == 0 {
			return h
		}
		return h.derive(derivation{attrs: slices.Clone(attrs)})
	}
	return &redactingHandler{next: h.next.WithAttrs(h.r.attrs(attrs, h.format)), r: h.r, format: h.format}
}

// WithGroup returns a handler whose next opens the group name.
func (h *redactingHandler) WithGroup(name string) slog.Handler {
	if h.follow {
		if name == "" {
			return h
		}
		return h.derive(derivation{group: name})
	}
	return &redactingHandler{next: h.next.WithGroup(name), r: h.r, format: h.format}
}

// derive returns a following handler with d recorded after h's derivations.
func (h *redactingHandler) derive(d derivation) *redactingHandler {
	return &redactingHandler{next: h.next, r: h.r, follow: true, ds: append(slices.Clip(h.ds), d)}
}
