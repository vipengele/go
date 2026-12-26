package redaction

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"regexp"
	"regexp/syntax"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"
)

// redacted is the marker of a rule with no tag.
const redacted = "[REDACTED]"

// suffixChars is the character class of the run that follows a prefix, and starredChars that of a
// prefix Rule whose Strategy rewrites the token: its own output holds "*", so a token it masked is
// read again whole and rewritten to itself, where under suffixChars the run after the prefix would
// end at the first "*" and the runes kept before it be masked.
const (
	suffixChars  = `[A-Za-z0-9_+/=.~-]`
	starredChars = `[A-Za-z0-9_+/=.~*-]`
)

// starredToken matches a text that is one token of [starredChars], the only header value
// [Redactor.replaceKeys] rewrites.
var starredToken = regexp.MustCompile(`^` + starredChars + `+$`)

// noMatch is a pattern that matches nothing, the alternation of no literals.
const noMatch = `[^\x00-\x{10FFFF}]`

// lineShape selects how [Redactor.lineAs] reads a line.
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

// mode is what a [Redactor] puts in place of what its Rules find.
type mode uint8

const (
	// modeRewrite applies each Rule's Strategy: a mask or partial Strategy rewrites the whole text it
	// claims, and writes its marker in place of a part of a match or of a value that is cut.
	modeRewrite mode = iota
	// modeMark writes every Rule's marker, with the Rules finding what they find in modeRewrite, so a
	// line redacted in modeMark is redacted again in modeRewrite to itself.
	modeMark
	// modePiece writes every Rule's marker, with a prefix Rule's token read as in modeRewrite, the
	// run a [Writer] drops when a piece ends inside it.
	modePiece
)

// Redactor redacts the secrets of a [Redaction] from text. It is immutable after [New] and safe
// for concurrent use.
//
// Redacting its own output again changes nothing. A marker is protected from every Rule, and a mask
// or partial Strategy rewrites its own output to itself; but a Rule may find something new in text
// a Strategy rewrote, such as \d+ in the digits a partial Strategy kept. A line whose rewritten form
// is not redacted again to itself is written with every Rule's marker instead, in modeMark: it
// fails closed.
type Redactor struct {
	// keys holds the Strategy of every name, by its [normaliseKey] form: the Strategy of the first
	// name Rule that names it.
	keys map[string]Strategy
	// keyRule holds the index in the Redaction of the Rule each key of keys takes its Strategy from,
	// and paths the path Rules in order, so [Redactor.claim] finds the first Rule that claims a JSON
	// node whether it names the node's key or its key path.
	keyRule map[string]int
	paths   []pathRule
	// prefixes holds the prefixes of every prefix Rule, and folded those that match in any letter
	// case.
	prefixes, folded []string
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
	// content holds the prefix and pattern Rules, in order, and values the pattern Rules among them.
	content []contentRule
	values  []valueRule
	// tags holds the tag of every Rule's Strategy and the empty tag of "[REDACTED]": the markers
	// r writes. A marker-shaped text with any other tag is not r's output, so it is redacted as
	// ordinary text, and a credential written as its tag does not pass as a marker.
	tags map[string]bool
	// rules is set when r holds any key, prefix or value pattern. A Redactor with no rule changes
	// nothing, which [Redactor.HasRules] reports.
	rules bool
	// http is set when r holds a Rule of the Policy [Redaction.HTTP], which [Redactor.Error] applies to.
	http bool
	// rewrites is set when a Rule of r has a Strategy that rewrites the text it replaces.
	rewrites bool
	// names holds the names [Redactor.Name] returned unchanged, each by itself, and named how many
	// entries it holds. A name depends only on r's Rules and on the answers of their validators, which
	// [Pattern] requires to be the same for the same match on every call, so its result never
	// changes. At most
	// [nameCacheSize] names of at most [nameCacheKeyLen] bytes are held; once full, a new name is
	// redacted every time and never stored, so a stream of distinct names cannot grow it.
	names sync.Map
	named atomic.Int64
}

// nameCacheSize bounds the names [Redactor.Name] holds, and nameCacheKeyLen the length of a name
// it holds, so the cache holds at most their product of bytes.
const (
	nameCacheSize   = 1024
	nameCacheKeyLen = 256
)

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

// contentRule is a prefix or a pattern Rule as the [Redactor] applies it to text: prefix, set for
// a prefix Rule, matches a prefix in group 1 followed by its token of [suffixChars], and starred
// the same with the token of the characters the Rule's own output may hold, [starredChars] for a
// Strategy that rewrites text; value is the pattern Rule otherwise. strategy replaces what the Rule
// finds. rereads reports a pattern Rule whose own markers can change what it matches beside them,
// as [readsMarkers] decides, and follow, set by [follower], is the pattern anchored at the start of
// the text, which [Redactor.followChains] matches at the end of a span.
type contentRule struct {
	prefix, starred, follow *regexp.Regexp
	strategy                Strategy
	value                   valueRule
	rereads                 bool
}

// tokenChar reports whether b is a character of c's token: in [suffixChars], or "*" when c's
// Strategy rewrites text, so a token runs on across marker-shaped text as far as starred reads it.
func (c contentRule) tokenChar(b byte) bool {
	return isTokenChar(b) || b == '*' && c.starred != c.prefix
}

// oneToken reports whether token, a match of c.starred, is one token as c.prefix reads it: no
// match of c.prefix starts after its first byte. starred reads past a "*", so two tokens joined by
// one, such as "ghp_<suffix>*ghp_abcdef", are one match of it, and the runes a mask or partial
// Strategy keeps at its end may be the whole second token, which reads as itself again once
// rewritten. A Strategy's own output holds no prefix after its stars, so it stays one token.
func (c contentRule) oneToken(token string) bool {
	locs := c.prefix.FindAllStringIndex(token, 2)
	return len(locs) == 0 || len(locs) == 1 && locs[0][0] == 0
}

// rewritten returns m, a match of c in s, with repl what c's Strategy puts in place of its whole
// text, marker c's marker, which a part of m takes when [claim] splits it, and rule the index of c.
// A whole number outside a JSON string, quoted, is rewritten as [Strategy.applyJSON] writes it. A
// match inside a JSON property name takes the marker, which keeps the text valid JSON and never
// collides with a rewritten name: rewritten, a name could become another, starred name the object
// holds, and a parser keeps only one of them. The marker is not unique: two distinct names one Rule
// claims share it, and so does a name the text already holds that is that marker, which is
// protected as a marker, as they do under a Marker Rule.
func (c contentRule) rewritten(s string, m valueMatch, rule int) valueMatch {
	m.marker, m.rule = c.strategy.marker(), rule
	if m.name {
		m.repl = m.marker
		return m
	}
	if m.quoted {
		m.repl, m.marker = c.strategy.applyJSON(s[m.start:m.end]), `"`+m.marker+`"`
		return m
	}
	m.repl, _ = c.strategy.apply(s[m.start:m.end])
	return m
}

// rewrittenAll returns found, the matches of the pattern Rule c, the Rule at index rule, in s, each
// replaced by [contentRule.rewritten] in modeRewrite when c's Strategy rewrites text, and as it is
// otherwise.
func (c contentRule) rewrittenAll(s string, found []valueMatch, rule int, md mode) []valueMatch {
	if md == modeRewrite && c.strategy.rewritesText() {
		for j := range found {
			found[j] = c.rewritten(s, found[j], rule)
		}
	}
	return found
}

// readsMarkers reports whether replacing matches of the pattern v by markers can change what v
// matches in the rest of the text: when its finder reads the text around a match, when re holds
// an assertion that reads the byte beside a match, such as \b, or when re can match the "]" that
// ends a marker, so a match that starts inside a marker and runs past it moves where the next match
// is looked for. A pattern with none of these matches the bytes between two markers as it matched
// them before.
func readsMarkers(v valueRule) bool {
	// v.re was compiled from this source, so it parses.
	re, _ := syntax.Parse(v.re.String(), syntax.Perl)
	return v.find != nil || readsBeside(re)
}

// readsBeside reports whether re or any expression inside it is an assertion or can match "]".
func readsBeside(re *syntax.Regexp) bool {
	switch re.Op {
	case syntax.OpBeginLine, syntax.OpEndLine, syntax.OpBeginText, syntax.OpEndText,
		syntax.OpWordBoundary, syntax.OpNoWordBoundary, syntax.OpAnyChar, syntax.OpAnyCharNotNL:
		return true
	case syntax.OpLiteral:
		return slices.Contains(re.Rune, ']')
	case syntax.OpCharClass:
		for i := 0; i < len(re.Rune); i += 2 {
			if re.Rune[i] <= ']' && ']' <= re.Rune[i+1] {
				return true
			}
		}
	}
	return slices.ContainsFunc(re.Sub, readsBeside)
}

// follower returns the pattern v anchored at the start of the text, or nil unless what v matches
// at the end of a span depends only on the span's last byte and the text from there to the next
// span: v reads the byte beside a match only through a word boundary, \b or \B, has no finder,
// and matches none of "[", "]" and the quote, the bytes a marker, quoted or not, starts and ends
// with. A match of such a v never runs across a marker, and the byte before a span's end, "]" or a
// quote, is no word character, as the start of the text is not.
//
// The anchored pattern is written from the parsed tree, not from v's source: the source may end
// inside a \Q quote, which would take the closing ")" as a literal and leave the group open. The
// tree writes every literal escaped, so it parses back under the same Perl flags.
func follower(v valueRule) *regexp.Regexp {
	// v.re was compiled from this source, so it parses.
	re, _ := syntax.Parse(v.re.String(), syntax.Perl)
	if v.find != nil || !readsBeside(re) || readsFurther(re) {
		return nil
	}
	return regexp.MustCompile(`^(?:` + re.String() + `)`)
}

// readsFurther reports whether re or any expression inside it is an assertion other than a word
// boundary, or can match "[", "]" or a quote.
func readsFurther(re *syntax.Regexp) bool {
	const edges = `[]"`
	switch re.Op {
	case syntax.OpBeginLine, syntax.OpEndLine, syntax.OpBeginText, syntax.OpEndText,
		syntax.OpAnyChar, syntax.OpAnyCharNotNL:
		return true
	case syntax.OpLiteral:
		return strings.ContainsAny(string(re.Rune), edges)
	case syntax.OpCharClass:
		for i := 0; i < len(re.Rune); i += 2 {
			for _, c := range edges {
				if re.Rune[i] <= c && c <= re.Rune[i+1] {
					return true
				}
			}
		}
	}
	return slices.ContainsFunc(re.Sub, readsFurther)
}

// New returns a Redactor for the rules of red.
func New(red Redaction) *Redactor {
	r := &Redactor{keys: map[string]Strategy{}, keyRule: map[string]int{}, tags: map[string]bool{"": true}}
	words := map[string]bool{}
	for i, rule := range red.rules {
		r.tags[rule.strategy.tag] = true
		r.rewrites = r.rewrites || rule.strategy.rewritesText()
		r.http = r.http || strings.HasPrefix(rule.id, httpName+"/")
		f := rule.finder
		switch f.kind {
		case findName:
			for _, name := range f.names {
				k := normaliseKey(name)
				if _, claimed := r.keys[k]; k == "" || claimed {
					continue
				}
				r.keys[k], r.keyRule[k] = rule.strategy, i
				words[k] = slices.ContainsFunc(f.words, func(w string) bool { return normaliseKey(w) == k })
			}
		case findPrefix:
			lits := nonEmpty(f.prefixes)
			if len(lits) == 0 {
				continue
			}
			pattern := literal
			if f.fold {
				pattern, r.folded = foldedLiteral, append(r.folded, lits...)
			}
			r.prefixes = append(r.prefixes, lits...)
			prefix := `(` + alternation(lits, pattern) + `)`
			c := contentRule{prefix: regexp.MustCompile(prefix + suffixChars + `+`), strategy: rule.strategy}
			c.starred = c.prefix
			if rule.strategy.rewritesText() {
				c.starred = regexp.MustCompile(prefix + starredChars + `+`)
			}
			r.content = append(r.content, c)
		case findPattern:
			v := valueRule{tag: rule.strategy.tag, re: f.re, validate: f.validate, find: f.find}
			r.values = append(r.values, v)
			r.content = append(r.content, contentRule{value: v, strategy: rule.strategy, rereads: readsMarkers(v),
				follow: follower(v)})
		case findPath:
			r.paths = append(r.paths, pathRule{at: i, path: f.path, strategy: rule.strategy})
		case findNothing:
		}
	}

	// The alternations try the longest literal first, so a key that extends another matches whole:
	// Proxy-Authorization ahead of Authorization.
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
	r.rules = len(r.keys) > 0 || len(r.content) > 0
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

// literal returns the pattern of the prefix s as written, and foldedLiteral that of s in any
// letter case.
func literal(s string) string       { return regexp.QuoteMeta(s) }
func foldedLiteral(s string) string { return `(?i:` + regexp.QuoteMeta(s) + `)` }

// isPrefix reports whether p is a prefix of a prefix Rule of r, as the Rule matches it.
func (r *Redactor) isPrefix(p string) bool {
	return slices.Contains(r.prefixes, p) ||
		slices.ContainsFunc(r.folded, func(f string) bool { return strings.EqualFold(f, p) })
}

// KeyMarker returns the marker of key and reports whether key is a key r redacts, matched
// normalised.
func (r *Redactor) KeyMarker(key string) (string, bool) {
	st, ok := r.keys[normaliseKey(key)]
	return st.marker(), ok
}

// KeyRewrites reports whether key is a key r redacts whose Strategy rewrites its value's text, a
// mask or partial Strategy, rather than putting the marker in its place.
func (r *Redactor) KeyRewrites(key string) bool {
	st, ok := r.keys[normaliseKey(key)]
	return ok && st.rewritesText()
}

// KeyText returns what replaces value, the whole text of a value of key, and reports whether key
// is a key r redacts: the marker of key, or value with its runes masked as the Strategy of key's
// Rule says, checked by [Redactor.keyText]. A mask or partial Strategy rewrites its own output to
// itself.
func (r *Redactor) KeyText(key, value string) (string, bool) {
	st, ok := r.keys[normaliseKey(key)]
	return r.keyText(st, value), ok
}

// keyText returns value rewritten by st, or the marker of st when redacting value or the rewritten
// text again, as a line is, changes it. The runes a mask or partial Strategy keeps may be what a
// content Rule claims, such as the prefix and first runes of a token, and a Rule that claims them in
// the rewritten text means it held a secret. A token at the end of a longer value keeps its last
// runes while its prefix is starred, so no Rule claims it in the rewritten text, and only the
// original value shows it. Written as rewritten, the kept runes would leak part of the secret, so the
// value fails closed as [Redactor] describes for a line.
func (r *Redactor) keyText(st Strategy, value string) string {
	out, _ := st.apply(value)
	if st.rewritesText() && (r.line(value) != value || r.line(out) != out) {
		return st.marker()
	}
	return out
}

// KeyJSON returns the JSON text that replaces raw, a whole JSON value of key, and reports whether
// key is a key r redacts, as [Redactor.keyJSON] writes it.
func (r *Redactor) KeyJSON(key, raw string) (string, bool) {
	st, ok := r.keys[normaliseKey(key)]
	return r.keyJSON(st, raw), ok
}

// keyJSON returns the JSON text st puts in place of raw, a whole JSON value: the marker of st as a
// JSON string, or, for a mask or partial st, a string or a number with its runes masked as a JSON
// string, an array with each element replaced so, and the marker as a JSON string in place of an
// object, a boolean, null or raw that is not one JSON value. Each string and number is checked as
// [Redactor.keyText] checks it, the original text and the rewritten one, and becomes the marker
// when a content Rule claims part of either.
func (r *Redactor) keyJSON(st Strategy, raw string) string {
	if !st.rewritesText() {
		return st.applyJSON(raw)
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil || dec.More() {
		return quoteJSON(st.marker())
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	// jsonValue returns only strings and slices of them, which encode.
	_ = enc.Encode(r.jsonValue(st, v))
	return strings.TrimSuffix(b.String(), "\n")
}

// jsonValue returns what a mask or partial st puts in place of the decoded JSON value v, each string
// and number rewritten by [Redactor.keyText].
func (r *Redactor) jsonValue(st Strategy, v any) any {
	switch v := v.(type) {
	case string:
		return r.keyText(st, v)
	case json.Number:
		return r.keyText(st, v.String())
	case []any:
		for i, e := range v {
			v[i] = r.jsonValue(st, e)
		}
		return v
	default:
		return st.marker()
	}
}

// rewriteContent returns what st puts in place of the content of a JSON string, between its quotes
// and with its escapes: the decoded text rewritten and checked by [Redactor.keyText], the original
// text and the rewritten one, and written back with JSON's escapes, or the marker of st when the
// escapes do not decode, as in content a piece cut.
func (r *Redactor) rewriteContent(st Strategy, content string) string {
	var v string
	if json.Unmarshal([]byte(`"`+content+`"`), &v) != nil {
		return st.marker()
	}
	q := quoteJSON(r.keyText(st, v))
	return q[1 : len(q)-1]
}

// markers returns, in order, the markers in s that r writes, a match of markerPattern whose tag
// is in r.tags.
func (r *Redactor) markers(s string) [][]int {
	return slices.DeleteFunc(markerPattern.FindAllStringIndex(s, -1), func(m []int) bool {
		return !r.isMarker(s[m[0]:m[1]])
	})
}

// isMarker reports whether mk, a match of markerPattern, is a marker r writes.
func (r *Redactor) isMarker(mk string) bool {
	return r.tags[strings.TrimPrefix(mk[len("[REDACTED"):len(mk)-1], ":")]
}

// line returns the whole line s with every secret replaced, reading s by its [shapeOf].
func (r *Redactor) line(s string) string { return r.lineAs(s, shapeOf([]byte(s))) }

// lineAs returns s with every secret replaced, reading s as shape: key values first, then the
// spans [Redactor.contentSpans] finds in what the keys left. Redacting its own output again
// changes nothing, as a marker is neither a token nor a key, a value pattern match inside a marker
// is left alone, and a match a marker gives its boundary is found in the same pass, within the
// bound [Redactor.contentSpans] names.
func (r *Redactor) lineAs(s string, shape lineShape) string {
	return r.lineFrom(s, shape, jsonString{})
}

// lineFrom returns s redacted as [Redactor.lineAs] does, with s the rest of a line whose earlier
// bytes leave a JSON line in the string state at: a value pattern match in s is inside a string as
// the whole line has it, not as s alone would. s is redacted in modeRewrite when a Rule rewrites
// text and that output is redacted again to itself, and by [Redactor.settled] in modeMark
// otherwise, as [Redactor] describes; with no Rule rewriting text, both write every Rule's marker.
func (r *Redactor) lineFrom(s string, shape lineShape, at jsonString) string {
	if r.rewrites {
		out := r.redact(s, shape, at, modeRewrite)
		if out == s || r.redact(out, shape, at, modeRewrite) == out {
			return out
		}
	}
	return r.settled(s, shape, at, modeMark)
}

// pieceFrom returns s redacted as [Redactor.lineFrom] reads it, by [Redactor.settled] in
// modePiece: s is a piece of a line a [Writer] cut, which may end inside a value, so every secret
// becomes its marker.
func (r *Redactor) pieceFrom(s string, shape lineShape, at jsonString) string {
	return r.settled(s, shape, at, modePiece)
}

// settled returns s redacted in md, modeMark or modePiece, and that output redacted again in md
// until a pass changes nothing, so a run of matches one pass of [Redactor.contentSpans] leaves
// unfollowed is marked whole, and redacting the output again changes nothing. A marker in the text
// is a span no Rule matches into, so a pass that changes the text puts a marker over bytes no
// marker held, and len(s) passes reach that point; a pass that follows every run, as one usually
// does, makes the second pass the last.
func (r *Redactor) settled(s string, shape lineShape, at jsonString, md mode) string {
	prev, out := s, r.redact(s, shape, at, md)
	for range len(s) {
		if out == prev {
			break
		}
		prev, out = out, r.redact(out, shape, at, md)
	}
	return out
}

// redact returns s, read as shape from the string state at, with its key values and then the spans
// [Redactor.contentSpans] finds in what the keys left replaced as md says. In modeRewrite each key
// stage reads the content Rules' extents in the text it receives, as [Redactor.contentHit] does.
func (r *Redactor) redact(s string, shape lineShape, at jsonString, md mode) string {
	if shape == shapeJSON {
		s = r.jsonValuesChecked(s, md, r.contentHit(s, shape, at, md))
	}
	s = r.replaceKeysChecked(s, shape, md, r.contentHit(s, shape, at, md))
	spans, _ := r.contentSpans(s, shape, at, md)
	s = replaceSpans(s, spans)
	if shape == shapeJSON {
		s = r.decodedValues(s, at)
	}
	return s
}

// decodedValues returns the JSON text s, read from the string state at, with every string, a
// property name or a value, that holds an escape and whose decoded content a value pattern still
// matches replaced whole by that pattern's marker as a JSON string. A decoder restores what an
// escape writes, and an escape can hide a match from a pattern read over the escaped text: the "n"
// of "\n123-45-6789" is a word character, so a \b before the digits does not match there. The
// whole string takes the marker, so the line stays valid JSON. A string that opens before s or
// does not close in it is left as it is, as its content does not decode on its own.
func (r *Redactor) decodedValues(s string, at jsonString) string {
	if len(r.values) == 0 || !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	last, open := 0, -1
	k := at
	for i := range len(s) {
		was := k.in
		k = k.advance(s[i : i+1])
		switch {
		case !was && k.in:
			open = i
		case was && !k.in && open >= 0:
			if repl := r.decodedMatch(s[open+1 : i]); repl != "" {
				b.WriteString(s[last:open])
				b.WriteString(`"` + repl + `"`)
				last = i + 1
			}
		}
	}
	if last == 0 {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}

// decodedMatch returns the marker of the first value pattern that matches the decoded form of
// content, the content of a JSON string between its quotes, outside the markers r writes, or ""
// when none does. Content with no escape reads the same decoded and is not checked.
func (r *Redactor) decodedMatch(content string) string {
	if strings.IndexByte(content, '\\') < 0 {
		return ""
	}
	var v string
	if json.Unmarshal([]byte(`"`+content+`"`), &v) != nil {
		return ""
	}
	ms := r.matchValues(r.values, v, shapeText, jsonString{})
	if len(ms) == 0 {
		return ""
	}
	return ms[0].repl
}

// contentHit returns a function that reports whether an extent of a content Rule, as
// [Redactor.contentSpans] finds it in s, overlaps the bytes [start, end) of s, or nil outside
// modeRewrite or when r rewrites nothing. A key value is rewritten before the content Rules read the
// line, and a content Rule may need the text around the value, such as the key before it: once the
// value is rewritten that Rule no longer matches, and the runes a mask or partial Strategy keeps
// would be written though the Rule covers them. A rewritten key value that such an extent overlaps
// takes its key's marker instead, as [markOverlapped] gives a rewritten content match. The extents
// are read once, on the first call, so a line with no rewritten key value costs no extra read.
func (r *Redactor) contentHit(s string, shape lineShape, at jsonString, md mode) func(start, end int) bool {
	if md != modeRewrite || !r.rewrites || len(r.content) == 0 {
		return nil
	}
	var extents [][]valueMatch
	read := false
	return func(start, end int) bool {
		if !read {
			_, extents = r.contentSpans(s, shape, at, md)
			read = true
		}
		return overlapsExtent(extents, start, end)
	}
}

// overlapsExtent reports whether an extent of extents overlaps the bytes [start, end). Each Rule's
// extents are in order of start, with their ends in order too, so the first extent ending after
// start is found by binary search, and it overlaps the bytes exactly when it starts before end.
func overlapsExtent(extents [][]valueMatch, start, end int) bool {
	for _, ext := range extents {
		i := sort.Search(len(ext), func(i int) bool { return ext[i].end > start })
		if i < len(ext) && ext[i].start < end {
			return true
		}
	}
	return false
}

// replaceKeys returns s with the value of every match of the header of shape, textHeader or
// jsonHeader, replaced by the marker of its key, or, in modeRewrite, as the Strategy of its key
// rewrites it when the match is exactly one value: the content of a JSON string the quoted
// separator opens, decoded, or a text header's value or a JSON header's bare-colon value that is
// one token of [starredChars] before trailing whitespace. A text header's value runs to the end of
// the line and a bare-colon value to the end of the string, so one that holds more than a token,
// such as "Bearer <token>" or a secret followed by other fields, takes the marker: a partial
// Strategy over it keeps runes of the secret at its front. The token class holds the "*" a
// rewriting Strategy writes, so its output is read again as the same one token and rewritten to
// itself.
func (r *Redactor) replaceKeys(s string, shape lineShape, md mode) string {
	return r.replaceKeysChecked(s, shape, md, nil)
}

// replaceKeysChecked returns s with its key values replaced as [Redactor.replaceKeys] does, and a
// value it would rewrite replaced by the marker of its key when hit, set by [Redactor.contentHit],
// reports a content Rule's extent over the value.
func (r *Redactor) replaceKeysChecked(s string, shape lineShape, md mode, hit func(start, end int) bool) string {
	header := r.textHeader
	if shape == shapeJSON {
		header = r.jsonHeader
	}
	ms := header.FindAllStringSubmatchIndex(s, -1)
	if ms == nil {
		return s
	}
	var b strings.Builder
	last := 0
	for _, m := range ms {
		key, keyEnd, value := headerSpan(m)
		b.WriteString(s[last:value])
		st := r.keys[normaliseKey(s[key:keyEnd])]
		repl := st.marker()
		switch {
		case md != modeRewrite || !st.rewritesText():
		case shape == shapeJSON && strings.HasPrefix(s[keyEnd:value], `"`):
			if hit == nil || !hit(value, m[1]) {
				repl = r.rewriteContent(st, s[value:m[1]])
			}
		default:
			token := strings.TrimRight(s[value:m[1]], " \t")
			if starredToken.MatchString(token) && (hit == nil || !hit(value, value+len(token))) {
				repl = r.keyText(st, token) + s[value+len(token):m[1]]
			}
		}
		b.WriteString(repl)
		last = m[1]
	}
	b.WriteString(s[last:])
	return b.String()
}

// contentSpans returns, in order and not overlapping, the spans of s, read as shape from the
// string state at, that the prefix and pattern Rules replace, each with its replacement. Every
// Rule matches s as it is and claims the bytes of its matches that no Rule before it claimed and
// no marker in s holds, so where matches overlap the earlier Rule keeps its marker, and every
// other byte of a later Rule's match becomes a span of the later Rule's own. A match that overlaps
// a marker in s is not found for a pattern Rule. A pattern Rule also matches s with the spans
// claimed before it replaced, as [Redactor.replacedMatches] does, and claims the union of both, so a match
// that needs a marker beside it is found, and a match of s that overlaps an earlier Rule's span
// still has its other bytes redacted. A pattern Rule matches s again with every span replaced
// whenever a span claimed since its last read can change what it matches, a later Rule's, or its
// own when [readsMarkers] reports it reads the bytes beside a match, so a match that needs one of
// those markers beside it is found. A run of matches, each needing the marker of the one before,
// can be longer than the sweeps follow, as "xyz" under \b[xyz] alone is. In modeRewrite the rest
// of such a run is left as it is, and [Redactor.lineFrom] redacts the line in modeMark instead, as
// the output is not redacted again to itself. In modeMark and modePiece, when the last sweep still
// claimed spans, [Redactor.followChains] follows every run that goes on from the end of a span
// in one forward pass. A run a Rule matches leftwards from a span, such as "zyx" under [xyz]\b,
// is followed only by the sweeps, and [Redactor.settled] redacts the output again to mark its rest.
//
// A marker in s is one r writes, as [Redactor.markers] finds it; any other marker-shaped text is
// ordinary text the Rules match.
//
// A prefixed token that runs up to marker-shaped text continues across it and the token characters
// after it, as it may be a secret whose middle was redacted before; the text need not be a marker
// r writes, since only a marker r writes is protected from matches. The bytes of a match that run
// from its start to the first byte already claimed are kept when they are a whole prefix of r,
// such as "ghp_" in "ghp_[REDACTED]" for the prefix "gh": that prefix's token is redacted already,
// and without that a prefix that another prefix extends redacts the other's output again.
//
// It also returns, for each Rule, the extents of the matches it recognised, in order of start: a
// prefixed token's from the start of its prefix to the end of the token and of the markers and
// token characters it continues across, marked token, and a pattern's the union of the matches it
// claims from. An extent holds every span its match was claimed as, and the bytes of the match that claim gives
// to an earlier Rule or that a span keeps as they are.
//
// In modeRewrite a match of a Rule whose Strategy rewrites text, claimed whole, is replaced as the
// Strategy rewrites it, and a part of one, or a prefixed token continued across marker-shaped text,
// takes the Rule's marker, as does a match rewritten whole that an extent of another Rule overlaps,
// by [markOverlapped], as does a prefixed match that holds a second token of its Rule, by
// [contentRule.oneToken].
func (r *Redactor) contentSpans(s string, shape lineShape, at jsonString, md mode) ([]valueMatch, [][]valueMatch) {
	if len(r.content) == 0 {
		return nil, nil
	}
	var spans []valueMatch
	extents := make([][]valueMatch, 0, len(r.content))
	for _, m := range r.markers(s) {
		spans = append(spans, valueMatch{start: m[0], end: m[1], repl: s[m[0]:m[1]]})
	}
	// version counts the Rule reads that claimed new spans, and seen holds, for each Rule, the
	// version its last read reflects: the one it read at, or, for a Rule its own spans cannot
	// change, the one after its own claims.
	version, seen := 0, make([]int, len(r.content))
	for i, c := range r.content {
		v := version
		var found, recognised []valueMatch
		if c.prefix == nil {
			found = unionMatches(r.matchValues([]valueRule{c.value}, s, shape, at),
				r.replacedMatches(c.value, s, spans, shape, at))
			recognised = found
			found = c.rewrittenAll(s, found, i, md)
		} else {
			found, recognised = r.prefixMatches(c, i, s, spans, shape, at, md)
		}
		n := len(spans)
		spans = claim(spans, found)
		if len(spans) > n {
			version++
		}
		if !c.rereads {
			v = version
		}
		seen[i] = v
		extents = append(extents, recognised)
	}
	spans, converged := r.sweepPatterns(s, shape, at, md, spans, extents, seen, version)
	if md != modeRewrite && !converged {
		spans = r.followChains(s, shape, at, spans, extents)
	}
	// An unchanged rewritten span still holds bytes another Rule's match needed, so it takes its
	// marker before the unchanged spans are dropped.
	if md == modeRewrite {
		markOverlapped(spans, extents)
	}
	spans = slices.DeleteFunc(spans, func(sp valueMatch) bool { return s[sp.start:sp.end] == sp.repl })
	return spans, extents
}

// prefixMatches returns what the prefix Rule c, the Rule at index rule, claims in s read as shape
// from the string state at, with spans the earlier Rules' and the markers', as
// [Redactor.contentSpans] describes, and the extents of the tokens it recognised.
func (r *Redactor) prefixMatches(c contentRule, rule int, s string, spans []valueMatch, shape lineShape, at jsonString, md mode) (found, recognised []valueMatch) {
	// The spans are unchanged while this Rule's matches are read, and a match starts after the one
	// before it: cursor only moves forward.
	cursor := 0
	// chainEnd is the end the last walk reached, where no marker starts. The walk from a marker
	// start is the same from any position inside the chain it crossed, so a match ending inside
	// the chain walks on from chainEnd, which stops at once, and a run of adjacent fragments is
	// not walked once per match.
	chainEnd := 0
	ms := c.starred.FindAllStringSubmatchIndex(s, -1)
	found, recognised = make([]valueMatch, 0, len(ms)), make([]valueMatch, 0, len(ms))
	names := jsonNames{s: s, state: at}
	for _, m := range ms {
		start, end := m[3], c.continuedEnd(s, max(m[1], chainEnd))
		chainEnd = end
		for cursor < len(spans) && spans[cursor].end <= start {
			cursor++
		}
		if cursor < len(spans) && spans[cursor].start <= m[1] &&
			r.isPrefix(s[m[0]:max(start, spans[cursor].start)]) {
			start = max(start, spans[cursor].start)
		}
		vm := valueMatch{start: start, end: end, repl: c.strategy.marker()}
		if md == modeRewrite && c.strategy.rewritesText() && start == m[3] && end == m[1] &&
			c.oneToken(s[m[0]:m[1]]) {
			if shape == shapeJSON {
				_, vm.name = names.read(m[0])
			}
			vm = c.rewritten(s, vm, rule)
		}
		found = append(found, vm)
		recognised = append(recognised, valueMatch{start: m[0], end: end, token: true, starred: c.starred != c.prefix})
	}
	return found, recognised
}

// continuedEnd returns where the token of c that runs to end in s ends once it continues across
// every marker-shaped text that starts there and the token characters after it.
func (c contentRule) continuedEnd(s string, end int) int {
	for {
		loc := markerAtStart.FindStringIndex(s[end:])
		if loc == nil {
			return end
		}
		end += loc[1]
		for end < len(s) && c.tokenChar(s[end]) {
			end++
		}
	}
}

// sweepPatterns returns spans, those [Redactor.contentSpans] claimed in s read as shape from the
// string state at, with what the pattern Rules claim once they read s again with every span
// replaced, and reports whether a sweep claimed nothing. seen holds the version each Rule's last
// read reflects and version the current one, and each Rule's new matches are added to its
// extents.
//
// A span can give a pattern Rule the boundary its match needs: a later Rule's, as the marker of
// "foo" does for the card in "foo4111111111111111", and, for a Rule whose rereads is set, its
// own, as the marker of "x" does for the "y" of "xy" under \b[xy]. Every pattern Rule that a span
// claimed since its last read can change matches s with every span replaced again, sweep after
// sweep in Rule order, until a sweep claims nothing or len(r.content) sweeps have run, so a line
// costs at most len(r.content)+1 reads of each Rule. A sweep claims only unclaimed bytes, so the
// Rule that claimed bytes first keeps them.
func (r *Redactor) sweepPatterns(s string, shape lineShape, at jsonString, md mode, spans []valueMatch, extents [][]valueMatch, seen []int, version int) ([]valueMatch, bool) {
	for range r.content {
		start := version
		for i, c := range r.content {
			if c.prefix != nil || seen[i] == version {
				continue
			}
			v := version
			found := c.rewrittenAll(s, r.replacedMatches(c.value, s, spans, shape, at), i, md)
			n := len(spans)
			spans = claim(spans, found)
			if len(spans) > n {
				version++
				extents[i] = unionMatches(extents[i], found)
			}
			if !c.rereads {
				v = version
			}
			seen[i] = v
		}
		if version == start {
			return spans, true
		}
	}
	return spans, false
}

// followChains returns spans, those of s read as shape from the string state at, with the run of
// matches that goes on from the end of each span added, each match a span of the first pattern Rule
// in order whose [follower] matches there, and adds the matches to that Rule's extents. Every span
// is a marker, so a Rule's match at the end of one, up to the next span, is the match the Rule finds
// there in s with the spans replaced: the text between two spans is the same in both, and the bytes
// around it are no word characters. Each end costs a match of the anchored followers there, which
// reads no further than the match, so a line costs one pass.
func (r *Redactor) followChains(s string, shape lineShape, at jsonString, spans []valueMatch, extents [][]valueMatch) []valueMatch {
	var rules []int
	for i, c := range r.content {
		if c.follow != nil {
			rules = append(rules, i)
		}
	}
	if len(rules) == 0 {
		return spans
	}
	out := make([]valueMatch, 0, len(spans))
	added := make([][]valueMatch, len(r.content))
	pos := 0
	for j, sp := range spans {
		out = append(out, sp)
		next := len(s)
		if j+1 < len(spans) {
			next = spans[j+1].start
		}
		// The run stops at next too: s[end:next] is empty there, and followAt finds no match in it.
		for end := sp.end; ; {
			// A span holds no quote it does not close, so the state at its end in s is the state there
			// with the spans replaced.
			at, pos = at.advance(s[pos:end]), end
			m, ok := r.followAt(rules, s[end:next], shape, at)
			if !ok {
				break
			}
			m.start, m.end = m.start+end, m.end+end
			out = append(out, m)
			added[m.rule] = append(added[m.rule], m)
			end = m.end
		}
	}
	for i, ms := range added {
		extents[i] = unionMatches(extents[i], ms)
	}
	return out
}

// followAt returns the match at the start of g, the text from the end of a span to the next span,
// of the first of rules whose follower matches there and whose pattern finds the same match in g as
// [Redactor.matchValues] reads it from the string state at, its rule the index of that Rule. A whole
// number outside a JSON string is never one: a span's marker before it is not a JSON separator. The
// follower is read through a reader, which stops once the anchored match is decided, and the
// pattern only up to the rune after that match, the furthest its assertions read.
func (r *Redactor) followAt(rules []int, g string, shape lineShape, at jsonString) (valueMatch, bool) {
	for _, i := range rules {
		c := r.content[i]
		loc := c.follow.FindReaderIndex(strings.NewReader(g))
		if loc == nil || loc[1] == 0 {
			continue
		}
		ms := r.matchValues([]valueRule{c.value}, g[:min(len(g), loc[1]+utf8.UTFMax)], shape, at)
		if len(ms) > 0 && ms[0].start == 0 && ms[0].end == loc[1] && !ms[0].quoted {
			ms[0].rule = i
			return ms[0], true
		}
	}
	return valueMatch{}, false
}

// markOverlapped gives every span of spans that a Rule rewrote whole its marker instead when an
// extent of another Rule overlaps it, whether or not the rewrite changed its bytes. A mask or
// partial Strategy keeps some runes of what it rewrites, and where another Rule's match lies inside
// or across the rewritten text, the kept runes may be that match's, such as the end of a token in a
// URL a partial Rule claims: the earlier Rule claims those bytes, so the later Rule's match adds no
// span, and the rewritten text, starred, is not found again. A rewritten span therefore never keeps
// a byte another Rule matches.
//
// spans and each Rule's extents are in order of start, so one cursor per Rule only moves forward: it
// passes an extent that ends at or before a span's start, which no later span overlaps either. The
// extent it stops at is the one that starts first of those ending after the span's start, so the
// span overlaps an extent of that Rule exactly when that one starts before the span ends. A line
// costs one pass over spans and over every Rule's extents.
func markOverlapped(spans []valueMatch, extents [][]valueMatch) {
	cursors := make([]int, len(extents))
	for k, sp := range spans {
		if sp.marker == "" || sp.repl == sp.marker {
			continue
		}
		for j, ext := range extents {
			c := cursors[j]
			for c < len(ext) && ext[c].end <= sp.start {
				c++
			}
			cursors[j] = c
			if j != sp.rule && c < len(ext) && ext[c].start < sp.end {
				spans[k].repl = sp.marker
				break
			}
		}
	}
}

// replacedMatches returns, in order and not overlapping, the matches of the pattern Rule v in s
// with spans, the spans claimed so far, replaced, each mapped back to s, and nil when the spans
// change nothing. A pattern that reads the byte beside a match, such as the \b around a card
// number, sees the marker there as line redaction writes it: the "o" of "foo4111111111111111" is a
// word character, and the "]" of "[REDACTED:a]4111111111111111" is not. A match there overlaps no
// replacement, which holds a marker, so it maps to the same bytes of s.
func (r *Redactor) replacedMatches(v valueRule, s string, spans []valueMatch, shape lineShape, at jsonString) []valueMatch {
	var edits []keyEdit
	for _, sp := range spans {
		if s[sp.start:sp.end] != sp.repl {
			edits = append(edits, keyEdit{start: sp.start, end: sp.end, n: len(sp.repl)})
		}
	}
	if len(edits) == 0 {
		return nil
	}
	ms := r.matchValues([]valueRule{v}, replaceSpans(s, spans), shape, at)
	mapSpans(ms, edits)
	return ms
}

// unionMatches returns, in order of start, the matches of a and b, each in order and not
// overlapping, with every two that overlap joined into one over both. Matches that only touch stay
// apart, so two adjacent matches of one pattern keep a marker each.
func unionMatches(a, b []valueMatch) []valueMatch {
	if len(b) == 0 {
		return a
	}
	out := make([]valueMatch, 0, len(a)+len(b))
	for len(a) > 0 || len(b) > 0 {
		var m valueMatch
		if len(b) == 0 || len(a) > 0 && a[0].start <= b[0].start { // [lydite:exclude_from_mutation][two matches of one rule starting together merge to the same union in either order]
			m, a = a[0], a[1:]
		} else {
			m, b = b[0], b[1:]
		}
		if n := len(out); n > 0 && m.start < out[n-1].end {
			out[n-1].end = max(out[n-1].end, m.end)
			continue
		}
		out = append(out, m)
	}
	return out
}

// claim returns spans, in order and not overlapping, with every part of the matches that none of
// the spans holds added as a span replaced by its match's repl. The matches are in order of start
// and may overlap one another, in which case the earlier match keeps the shared bytes. It makes one
// pass over both lists.
func claim(spans, matches []valueMatch) []valueMatch {
	var gaps []valueMatch
	j, claimed := 0, 0
	for _, m := range matches {
		start := max(m.start, claimed)
		claimed = max(claimed, m.end)
		for j < len(spans) && spans[j].end <= start { // [lydite:exclude_from_mutation][a span ending at start leaves no gap and does not move start, so skipping it only keeps the pass linear]
			j++
		}
		for k := j; start < m.end; k++ { // [lydite:exclude_from_mutation][at start == m.end the extra pass adds no gap]
			// next is where the bytes of m after start that no span holds end.
			next := m.end
			if k < len(spans) {
				next = min(next, spans[k].start)
			}
			if next > start {
				repl := m.repl
				if m.marker != "" && (start != m.start || next != m.end) {
					repl = m.marker
				}
				gaps = append(gaps, valueMatch{start: start, end: next, repl: repl, marker: m.marker, rule: m.rule})
			}
			if k == len(spans) {
				break
			}
			start = spans[k].end
		}
	}
	if len(gaps) == 0 {
		return spans
	}
	out := make([]valueMatch, 0, len(spans)+len(gaps))
	for len(spans) > 0 && len(gaps) > 0 {
		if spans[0].end <= gaps[0].start {
			out, spans = append(out, spans[0]), spans[1:]
		} else {
			out, gaps = append(out, gaps[0]), gaps[1:]
		}
	}
	return append(append(out, spans...), gaps...)
}

// keyEdit is the replacement of bytes of a text, such as a key value by its marker: the bytes
// [start, end) of the text become n bytes.
type keyEdit struct {
	start, end, n int
}

// offsetMap maps offsets in the text edits produced, with edits in order and not overlapping, to
// offsets in the text they were applied to. Its cursor only moves forward, so the offsets it is
// asked for are in order, and mapping them is one pass over edits.
type offsetMap struct {
	edits    []keyEdit
	i, shift int
}

// source returns the offset in the text the edits were applied to of pos, at or after every pos
// asked for before. A pos inside a replacement maps to the start of the bytes it replaced, or, for
// the end of a span, to their end.
func (o *offsetMap) source(pos int, end bool) int {
	for ; o.i < len(o.edits); o.i++ {
		e := o.edits[o.i]
		at := e.start + o.shift
		if pos <= at {
			break
		}
		if pos < at+e.n {
			if end {
				return e.end
			}
			return e.start
		}
		o.shift += e.n - (e.end - e.start)
	}
	return pos - o.shift
}

// sourceOffset returns pos, an offset in the text edits produced, mapped as [offsetMap.source]
// maps it.
func sourceOffset(pos int, edits []keyEdit, end bool) int {
	return (&offsetMap{edits: edits}).source(pos, end)
}

// mapSpans moves each of ms, in order and not overlapping, from offsets in the text edits produced
// to offsets in the text they were applied to.
func mapSpans(ms []valueMatch, edits []keyEdit) {
	if len(edits) == 0 {
		return
	}
	o := offsetMap{edits: edits}
	for i := range ms {
		ms[i].start, ms[i].end = o.source(ms[i].start, false), o.source(ms[i].end, true)
	}
}

// valueMatch is a match of a value pattern that is redacted: s[start:end] becomes repl. found
// reports a span a rule's finder returned, which may lie inside a longer number. token reports an
// extent [Redactor.contentSpans] returns for a prefixed token, which continues across marker-shaped
// text after it; a pattern's extent does not. starred reports such a token of a Rule whose Strategy
// rewrites text, which reads "*" as a token character, as [contentRule.tokenChar] does. quoted reports a whole number outside a JSON string,
// whose repl is a JSON string, and name a match inside a JSON property name. marker, when set, is
// what a part of the match becomes, as repl is its whole text rewritten, and rule is the index in
// [Redactor.content] of the Rule that rewrote it, or of the Rule whose match [Redactor.followAt]
// returns.
type valueMatch struct {
	start, end int
	repl       string
	marker     string
	rule       int
	found      bool
	token      bool
	starred    bool
	quoted     bool
	name       bool
}

// matchValues returns, in order and not overlapping, the matches of the value patterns values in
// s, read as shape, that are redacted: those a pattern's validator accepts, or the spans its finder
// returns for a match, that overlap no marker r writes and, in a JSON line, that hold no quote or backslash
// and are inside a string or a whole number outside one. A whole number outside a string is
// replaced by the marker as a JSON string. In a JSON line a match that starts inside an escape,
// such as the "n" of "\nname@example.com", is matched again from the end of that escape. Of two
// overlapping matches the one that starts first is kept, and of two that start together the
// longer. at is the string state at the start of s, the zero [jsonString] when s starts a line.
// A match inside a JSON property name is marked name.
func (r *Redactor) matchValues(values []valueRule, s string, shape lineShape, at jsonString) []valueMatch {
	markers := r.markers(s)
	var out []valueMatch
	for _, v := range values {
		covered := 0
		var escapes escapeCursor
		for _, m := range v.re.FindAllStringIndex(s, -1) {
			start, end := m[0], m[1]
			if shape == shapeJSON {
				if esc, ok := escapes.end(s, start, at); ok {
					// A match that lies inside the escape, which is not text to redact, leaves nothing
					// after it to match again, or only an empty match, which is skipped below.
					again := v.re.FindStringIndex(s[min(esc, end):end])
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
// whole and the line stays valid JSON. Whether a match is inside a string, and inside a property
// name, is read from the state at at the start of s.
func outsideStrings(s string, ms []valueMatch, at jsonString) []valueMatch {
	names := jsonNames{s: s, state: at}
	out := ms[:0]
	for _, m := range ms {
		in, name := names.read(m.start)
		if len(out) > 0 && m.start < out[len(out)-1].end {
			continue
		}
		if in {
			m.name = name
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
			m.start, m.end, m.repl, m.quoted = start, end, `"`+m.repl+`"`, true
			out = append(out, m)
		}
	}
	return out
}

// jsonNames reads, for positions of the JSON text s asked for in order, whether each is inside a
// string and inside a property name: a string whose closing quote is followed, after white space,
// by a colon. It reads each string to its end once, so a text costs one pass however many
// positions it is asked for. A string s does not close is not a property name.
type jsonNames struct {
	s     string
	pos   int
	state jsonString
	// end is where the string read last ends, after its closing quote, and name whether it is a
	// property name.
	end  int
	name bool
}

// read reports whether s[i], at or after every position asked for before, is inside a string, and
// whether that string is a property name.
func (n *jsonNames) read(i int) (in, name bool) {
	n.state, n.pos = n.state.advance(n.s[n.pos:i]), i
	if !n.state.in {
		return false, false
	}
	if i >= n.end {
		k, j := n.state, i
		for ; j < len(n.s) && k.in; j++ {
			k = k.advance(n.s[j : j+1])
		}
		n.end, n.name = j, !k.in && strings.HasPrefix(n.s[skipSpace(n.s, j):], ":")
	}
	return true, n.name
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

// overlaps reports whether s[start:end] overlaps any of the spans, in order and not overlapping. It
// searches them, so a line of many markers costs each match a logarithmic number of comparisons.
func overlaps(spans [][]int, start, end int) bool {
	i := sort.Search(len(spans), func(i int) bool { return spans[i][1] > start })
	return i < len(spans) && spans[i][0] < end
}

// escapeCursor finds the JSON string escapes that offsets of one text lie inside. It remembers the
// last backslash it examined and where the run of backslashes holding it starts, so the offsets it is
// asked for are in order, and a run is walked once however many of them follow its backslashes. The
// zero value is ready to use.
type escapeCursor struct {
	last, start int
}

// end returns the end of the JSON string escape that s[i] lies inside, after its backslash, and
// reports whether there is one: s[i] is the byte a backslash escapes, or one of the four hex digits
// of a "\u" escape. s is the text of every call, and i is at or after every i asked for before. at is
// the string state at the start of s; when it is escaped, s[0] is the byte a backslash before s
// escapes, and when it has hex digits pending, s starts with them.
func (c *escapeCursor) end(s string, i int, at jsonString) (int, bool) {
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
	for k > c.last && s[k-1] == '\\' {
		k--
	}
	if k == c.last {
		k = c.start
	}
	c.last, c.start = j, k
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

// replaceSpans returns s with each of ms, in order and not overlapping, replaced.
func replaceSpans(s string, ms []valueMatch) string {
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

// headerValue is the value of a key in JSON text that is not a string, or the content of a string
// value of a key whose name holds an escape.
type headerValue struct {
	// start is where the key's match starts, value where the value starts and end where it ends.
	start, value, end int
	// strategy is the Strategy of the key.
	strategy Strategy
	// str reports the content of a string, from after its opening quote to its closing unescaped
	// quote, or to the end of the text, before a backslash that ends it.
	str bool
	// open holds the state of the skip over the value when it runs to the end of the text, and is
	// nil when the value ends inside it.
	open *jsonSkip
}

// headerValues returns, in order, the values of the keys in the JSON text s that are not strings:
// an array, an object, a number, a boolean or null, including one that runs to the end of s. A key
// whose value has not started before the end of s has none. The string value of a key written as
// jsonKey matches it is left to the jsonHeader pattern, which ends it at its closing unescaped
// quote; that of a key whose name holds an escape, which jsonHeader does not match, is returned as
// its content, ended where jsonHeader would end it. A name whose escapes do not decode is no key.
// Text with no backslash holds no such name and costs no search for one.
func (r *Redactor) headerValues(s string) []headerValue {
	var out []headerValue
	// esc is the next key [escapedKey] finds at or after from, and searchEsc reports that one may
	// still follow.
	esc := escaped{start: -1}
	searchEsc := strings.IndexByte(s, '\\') >= 0
	// m holds the indices in s of the first match of jsonKey in s[mFrom:], where mFrom is the from
	// the search that found it started at, and is nil when there is none, so each search reads the
	// text up to its match once. It is the first match in s[from:] as well while from has not passed
	// m[0]. No match starts between mFrom and m[0], and the one match s[from:] adds, through jsonKey's ^ at from, is a key whose quote follows an even run of
	// backslashes from from on: when the b backslashes just before from are even in number and
	// s[from-b-1] lies at or after mFrom, jsonKey matches that key from s[from-b-1] through [^\\],
	// before from, so m[0] would already be behind from. Every from after mFrom is such a place or
	// one where no key starts: the start of a value, after its ':' or white space; the end of a
	// bracketed value, after its bracket; the delimiter that ends a scalar; the end of s; or where
	// [stringEnd] ends a string, at its closing quote after an even run inside the string, or at a
	// backslash before a line break or the end of s.
	m := r.jsonKey.FindStringSubmatchIndex(s)
	for from := 0; ; {
		if m != nil && from > m[0] { // [lydite:exclude_from_mutation][searching again from m[0] finds the same match]
			m = offset(r.jsonKey.FindStringSubmatchIndex(s[from:]), from)
		}
		if searchEsc && esc.start < from { // [lydite:exclude_from_mutation][escapedKey from esc.start returns the same key]
			esc, searchEsc = escapedKey(s, from)
		}
		// A key both find at one quote is a name that holds a backslash and matches a key as written,
		// as jsonHeader matches a string value's, so jsonKey takes it whatever its name decodes to.
		if m != nil && (!searchEsc || m[2] <= esc.start) {
			start, value := m[2], m[3]
			if value == len(s) || s[value] == '"' {
				from = value
				continue
			}
			st := r.keys[normaliseKey(s[m[4]:m[5]])]
			end, open := skipJSONValue(s, value)
			out = append(out, headerValue{start: start, value: value, end: end, strategy: st, open: open})
			from = end
			continue
		}
		if !searchEsc {
			break
		}
		start, value := esc.start, esc.value
		from = value
		var name string
		if json.Unmarshal([]byte(s[esc.start:esc.nameEnd]), &name) != nil || value == len(s) {
			continue
		}
		st, ok := r.keys[normaliseKey(name)]
		if !ok {
			continue
		}
		if s[value] == '"' {
			end := stringEnd(s, value+1)
			out = append(out, headerValue{start: start, value: value + 1, end: end, strategy: st, str: true})
			from = end
			continue
		}
		end, open := skipJSONValue(s, value)
		out = append(out, headerValue{start: start, value: value, end: end, strategy: st, open: open})
		from = end
	}
	return out
}

// offset returns the submatch indices m of a match in s[from:] as indices in s, and nil for nil.
// Every group of jsonKey takes part in a match, so no index is -1.
func offset(m []int, from int) []int {
	for i := range m {
		m[i] += from
	}
	return m
}

// escaped is a JSON object key whose name holds an escape, such as "Coo\u006bie": its quoted name
// is s[start:nameEnd] and its value starts at value, after the colon and the white space around it.
type escaped struct {
	start, nameEnd, value int
}

// escapedKey returns the first key in s at or after from whose name holds an escape, and reports
// whether there is one. A JSON decoder reads a name with its escapes decoded, and jsonKey and
// jsonHeader match a name only as written, so [Redactor.headerValues] decodes the name and looks it
// up by [Redactor.KeyMarker]. The opening quote follows what jsonKey's does: from, or a byte other
// than a backslash and then an even run of backslashes. The quotes a string's content holds are
// escaped, so the search moves from a quote to the end of the string it opens, and reads each byte
// a bounded number of times.
func escapedKey(s string, from int) (escaped, bool) {
	for q := from; ; {
		i := strings.IndexByte(s[q:], '"')
		if i < 0 {
			return escaped{}, false
		}
		q += i
		run := 0
		for q-run > from && s[q-run-1] == '\\' {
			run++
		}
		if run%2 == 1 {
			q++
			continue
		}
		e := stringEnd(s, q+1)
		if e == len(s) {
			return escaped{}, false
		}
		if s[e] != '"' {
			// A backslash before a line break ends the content without closing the string.
			q = e + 1
			continue
		}
		j := skipSpace(s, e+1)
		if j == len(s) || s[j] != ':' || strings.IndexByte(s[q+1:e], '\\') < 0 {
			q = e
			continue
		}
		return escaped{start: q, nameEnd: e + 1, value: skipSpace(s, j+1)}, true
	}
}

// skipSpace returns where the run of white space, as \s matches it, that starts at s[i] ends.
func skipSpace(s string, i int) int {
	for i < len(s) && strings.IndexByte(" \t\n\f\r", s[i]) >= 0 {
		i++
	}
	return i
}

// stringEnd returns where the content of the JSON string that starts at s[i], after its opening
// quote, ends, as jsonHeader's value pattern ends it: at its closing unescaped quote, at a backslash
// that ends s or comes before a line break, or at the end of s.
func stringEnd(s string, i int) int {
	for i < len(s) && s[i] != '"' {
		if s[i] == '\\' {
			if i+1 == len(s) || s[i+1] == '\n' {
				break
			}
			i++
		}
		i++
	}
	return i
}

// repl returns what replaces v: the marker of its key, as a JSON string unless v is the content of
// one.
func (v headerValue) repl() string {
	if v.str {
		return v.strategy.marker()
	}
	return `"` + v.strategy.marker() + `"`
}

// rewritten returns what replaces v in s, the text it was found in, as the Strategy of its key
// rewrites it, for a v [headerValue.rewrites] reports rewritten: the content of a string decoded,
// rewritten and written back with JSON's escapes, and any other value as [Redactor.keyJSON] writes
// it, each checked by r as [Redactor.keyText] checks a value.
func (v headerValue) rewritten(r *Redactor, s string) string {
	if v.str {
		return r.rewriteContent(v.strategy, s[v.value:v.end])
	}
	return r.keyJSON(v.strategy, s[v.value:v.end])
}

// rewrites reports whether [headerValue.rewritten] rewrites v in s, the text it was found in, rather
// than writing [headerValue.repl]: its key's Strategy rewrites text and v is whole, neither cut by
// the end of s nor a string with no closing quote.
func (v headerValue) rewrites(s string) bool {
	return v.strategy.rewritesText() && v.open == nil && (!v.str || v.end < len(s) && s[v.end] == '"')
}

// jsonValues returns the JSON text s with every value [Redactor.headerValues] finds replaced by
// the marker of its key, as a JSON string unless the value is the content of one, or, in
// modeRewrite, by [headerValue.rewritten].
func (r *Redactor) jsonValues(s string, md mode) string {
	return r.jsonValuesChecked(s, md, nil)
}

// jsonValuesChecked returns s with its values replaced as [Redactor.jsonValues] does, and a value it
// would rewrite replaced by [headerValue.repl], the marker, when hit, set by [Redactor.contentHit],
// reports a content Rule's extent over the value. hit is asked only about a value
// [headerValue.rewrites] says is rewritten, as the marker of any other value does not depend on it.
func (r *Redactor) jsonValuesChecked(s string, md mode, hit func(start, end int) bool) string {
	values := r.headerValues(s)
	if len(values) == 0 {
		return s
	}
	var b strings.Builder
	last := 0
	for _, v := range values {
		b.WriteString(s[last:v.value])
		if md == modeRewrite && v.rewrites(s) && (hit == nil || !hit(v.value, v.end)) {
			b.WriteString(v.rewritten(r, s))
		} else {
			b.WriteString(v.repl())
		}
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
	// skipAfter is the first byte after a scalar, the delimiter that ends it.
	skipAfter
)

// next advances the skip over c and returns where c stands relative to the value. An array or an
// object runs across newlines to the bracket that closes it, so a pretty-printed value is skipped
// whole.
func (k *jsonSkip) next(c byte) skipStep {
	if k.scalar {
		if strings.IndexByte(",}] \t\r\n", c) >= 0 {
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

// Text returns s, a message or an attribute's string value, with every secret replaced, read by
// its shape as a line is: as JSON when s, without its surrounding white space, is a JSON object or
// array, and as plain text otherwise.
func (r *Redactor) Text(s string) string { return r.line(s) }

// JSON returns s, JSON text, with every secret replaced, read as JSON whatever its shape: the
// value of a key r redacts that is not a string becomes the key's marker as a JSON string.
func (r *Redactor) JSON(s string) string { return r.lineAs(s, shapeJSON) }

// stringJSON returns the JSON text of s, a decoded string value no Rule claims, redacted as
// [Redactor.JSON] redacts it. Quoting can hide a prefix, a tab or a quote in it becoming a JSON
// escape the prefix Rule does not match, so a string that holds a token after such a prefix fails
// closed to the marker of the first Rule that finds one.
func (r *Redactor) stringJSON(s string) string {
	for _, c := range r.content {
		if c.prefix == nil {
			continue
		}
		for _, m := range c.prefix.FindAllStringSubmatchIndex(s, -1) {
			if p := s[m[2]:m[3]]; quoteJSON(p) != `"`+p+`"` {
				return quoteJSON(c.strategy.marker())
			}
		}
	}
	return r.JSON(quoteJSON(s))
}

// numberJSON returns raw, the text of a JSON number no content Rule matches, or what the first Rule
// that matches it puts in its place, a JSON string. A prefix Rule matches a number that holds a token
// after one of its prefixes, and replaces the number whole with its Strategy's marker under every
// Strategy, as a prefix that keeps its digits and marks the rest leaves no valid JSON. A pattern Rule
// matches the whole number and applies its Strategy. A number a mask or partial Strategy rewrites
// takes the Strategy's marker when another Rule matches it too or a Rule finds something in the
// rewritten text, as the kept digits would leak part of what that Rule covers.
func (r *Redactor) numberJSON(raw string) string {
	var first *Strategy
	for i, c := range r.content {
		if c.prefix != nil {
			if !c.prefix.MatchString(raw) {
				continue
			}
		} else if len(r.matchValues([]valueRule{c.value}, raw, shapeJSON, jsonString{})) == 0 {
			continue
		}
		if first != nil {
			return quoteJSON(first.marker())
		}
		if c.prefix != nil {
			return quoteJSON(c.strategy.marker())
		}
		first = &r.content[i].strategy
		if !first.rewritesText() {
			break
		}
	}
	if first == nil {
		return raw
	}
	out := first.applyJSON(raw)
	if first.rewritesText() && r.JSON(out) != out {
		return quoteJSON(first.marker())
	}
	return out
}

// Name returns s, an attribute or group name written as a JSON property name or as the key of a
// text line, with every secret replaced as it is inside a JSON property name: a prefix or pattern
// match takes its Rule's marker under every Strategy, as [contentRule.rewritten] gives it, and
// "Name:" text inside s has its value replaced. A name holding no secret is returned as it is.
// Quoting can hide a secret from a Rule, a tab or line break becoming a JSON escape a prefix or a
// \b no longer matches, so a name quoting changes that [Redactor.Text] changes, a result
// [Redactor.Text] still changes, or a redacted name that does not read back as a JSON property name,
// fails closed to the marker "[REDACTED]". A name holding no secret is cached per Redactor, within the
// bound [nameCacheSize] sets.
func (r *Redactor) Name(s string) string {
	if !r.rules {
		return s
	}
	if v, ok := r.names.Load(s); ok {
		return v.(string)
	}
	name := r.name(s)
	// Only a name holding no secret is cached, so a credential in a name is never kept reachable
	// from the Redactor; the key is a copy, so it pins no larger buffer s is a slice of.
	if name != s || len(s) > nameCacheKeyLen {
		return name
	}
	// A slot is reserved before the insert and released when it is not used, so goroutines racing
	// to insert cannot hold more than nameCacheSize entries between them.
	if r.named.Add(1) <= nameCacheSize {
		c := strings.Clone(s)
		if _, loaded := r.names.LoadOrStore(c, c); !loaded {
			return name
		}
	}
	r.named.Add(-1)
	return name
}

// name is [Redactor.Name] without its cache.
func (r *Redactor) name(s string) string {
	quoted := quoteJSON(s)
	// A name quoting escapes can hold a match only its raw form shows, and the JSON pass can
	// rewrite part of that match first, so the text read of its result no longer sees the match.
	if quoted != `"`+s+`"` && r.Text(s) != s {
		return marker("")
	}
	name, ok := s, true
	in := "{" + quoted + ":0}"
	if out := r.JSON(in); out != in {
		// out keeps the "{" of in, as no Rule rewrites a byte outside a string or a key's value. A
		// first token that is no string, or an error, fails closed below.
		tok, _ := json.NewDecoder(strings.NewReader(out[1:])).Token()
		name, ok = tok.(string)
	}
	// A Rule anchored to the whole name cannot match inside the synthetic line while another Rule
	// rewrites part of the name there, which leaves the rest of the anchored match in the result; the
	// raw name with every Rule writing its marker over it is what the JSON pass gives when no match
	// is lost that way.
	if !ok || name != s && r.Text(s) != s && name != r.settled(s, shapeText, jsonString{}, modeMark) ||
		r.Text(name) != name {
		return marker("")
	}
	return name
}

// Error returns what [Error] gives for err when r holds the Policy [Redaction.HTTP], and err itself
// otherwise. It applies no Rule to the text, which [Redactor.Text] does.
func (r *Redactor) Error(err error) error {
	if !r.http {
		return err
	}
	return Error(err)
}

// HasRules reports whether r holds any key, prefix or value pattern. A Redactor with no rule
// returns every text as it is. A path Rule is not counted: only [Redactor.JSONBytes],
// [Redactor.Value] and [Redactor.PathMarker] read it, so a Redactor of path Rules alone reports
// false while those still redact.
func (r *Redactor) HasRules() bool { return r.rules }

// HasPathRules reports whether r holds any path Rule. A path Rule names a node by its key path, so a
// caller holding structured data applies it through [Redactor.JSONBytes], [Redactor.Value] or
// [Redactor.PathMarker], as [Redactor.Text] and [Redactor.JSON] do not read it.
func (r *Redactor) HasPathRules() bool { return len(r.paths) > 0 }

// PathMarker returns the marker of the Rule, by name or by path, that claims the node at path, the
// object keys from the root of a JSON document, or one above it, and reports whether one does, as
// [Redactor.JSONBytes] claims it. It reads no value and builds no document. An invalid UTF-8 byte in
// a key reads as U+FFFD, as [encoding/json] writes it. A path nested past the depth JSONBytes reads
// cannot be judged, so it is claimed, with the marker "[REDACTED]".
func (r *Redactor) PathMarker(path []string) (string, bool) {
	if len(path) > maxJSONDepth {
		return redacted, true
	}
	sets := newPathSets(r.paths)
	if st, ok := r.claim(&sets, false, "", ""); ok {
		return st.marker(), true
	}
	for _, key := range path {
		if !utf8.ValidString(key) {
			key = string([]rune(key))
		}
		name := r.Name(key)
		sets.push(key, name)
		if st, ok := r.claim(&sets, true, key, name); ok {
			return st.marker(), true
		}
	}
	return "", false
}

// HasValueRules reports whether r holds any value pattern.
func (r *Redactor) HasValueRules() bool { return len(r.values) > 0 }

// DecodeBytes returns the JSON text s with every string that is the base64 form of bytes holding
// a secret replaced by those bytes as a JSON string, redacted by [Redactor.Text], and every other
// string as it is. The bytes decoded before an error in the base64 are checked as well, so a
// string with its padding cut still has its secret found. A [json.Encoder] writes a byte slice in
// this form.
func (r *Redactor) DecodeBytes(s string) string {
	var b strings.Builder
	last := 0
	for _, m := range r.base64String.FindAllStringSubmatchIndex(s, -1) {
		raw, _ := base64.StdEncoding.DecodeString(s[m[2]:m[3]])
		clean := r.Text(string(raw))
		if clean == string(raw) {
			continue
		}
		b.WriteString(s[last : m[2]-1])
		b.WriteString(quoteJSON(clean))
		last = m[3] + 1
	}
	b.WriteString(s[last:])
	return b.String()
}

// quoteJSON returns s as a JSON string, written by a [json.Encoder] that does not escape HTML, as
// the [log/slog] JSON handler writes a string.
func quoteJSON(s string) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return strings.TrimSuffix(buf.String(), "\n")
}
