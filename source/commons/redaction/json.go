package redaction

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// maxJSONDepth is the deepest nesting of arrays and objects JSONBytes reads, claimed or not, the
// limit [encoding/json] applies when it decodes a whole value. Its token reader applies one only in
// a build where the package is backed by encoding/json/v2, and the rewriter recurses once per level,
// so the rewriter bounds itself in every build: a body of opening brackets that exhausts the stack
// is fatal.
const maxJSONDepth = 10000

// pathRule is a path Rule as a [Redactor] applies it to JSON: at is the Rule's index in the
// Redaction, which orders it against the name Rules.
type pathRule struct {
	at       int
	path     jsonPath
	strategy Strategy
}

// JSONBytes returns b, one JSON document, with every secret the Rules of r find replaced, and
// reports whether anything was replaced. b is read token by token and every byte outside a replaced
// value is copied as it is, so key order, white space and number formatting survive, and the output
// differs from b only in the values replaced. When nothing is replaced, b itself is returned.
//
// A node is claimed by the first Rule, in the order of the Redaction, that names its key, matched
// normalised, or whose [Path] matches its key path; every occurrence of a duplicated key is claimed.
// A claimed string or number takes the Rule's Strategy, written as a JSON string, or the Strategy's
// marker when a prefix, pattern or "Name:" text Rule finds something in its text or in the text a mask
// or partial Strategy makes of it, each read also as JSON writes it, with its escapes. A claimed
// object, boolean or null takes the Strategy's marker as a JSON string, and a claimed array has each
// element claimed so, at any depth of nested arrays. In what no Rule claims, every string value is
// redacted by the prefix, pattern and "Name:" text Rules as [Redactor.JSON] redacts it, a number by
// the prefix and pattern Rules, and every key as [Redactor.Name] redacts it. A pattern Rule reads a
// number whole, outside a string; a number a prefix Rule matches takes that Rule's marker whole, as a JSON
// string, under every Strategy. A string holding a token after a prefix that JSON writes with an
// escape, such as one with a tab or a quote, takes the marker of the prefix's Rule whole.
//
// Where a key of the key path is itself redacted, the first Rule, by name or by path, that claims the
// node by the keys as redacted wins, and only when none does, the first that claims it by a key as
// written. The output holds the keys as redacted, so it is claimed by the same Rule or by none. A
// mask or partial Strategy that wins so writes its marker when a Rule before its own claims the node
// by a key as written, as the text it keeps is text the earlier Rule covers.
//
// A string value that holds JSON text is redacted as text and is not walked as a document: a key
// named inside it is not found as a key.
//
// Redacting the output again changes nothing. b that is not exactly one JSON document, such as
// empty input, a syntax error or text after the document, returns a nil output and an error that
// wraps [ErrCannotRedact].
func (r *Redactor) JSONBytes(b []byte) ([]byte, bool, error) {
	w := &jsonRewriter{r: r, src: b, dec: newJSONDecoder(b), paths: newPathSets(r.paths)}
	if err := w.value(false, "", ""); err != nil {
		return nil, false, w.refusal(err)
	}
	if _, err := w.dec.Token(); !errors.Is(err, io.EOF) {
		return nil, false, fmt.Errorf("%w: text after the JSON document at byte %d", ErrCannotRedact, w.dec.InputOffset())
	}
	if w.out == nil {
		return b, false, nil
	}
	return append(w.out, b[w.last:]...), true, nil
}

// newJSONDecoder returns a decoder of b that reads numbers as [json.Number], so a number too large
// for a float64 is read, not refused.
func newJSONDecoder(b []byte) *json.Decoder {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	return dec
}

// jsonRewriter walks the JSON document src with dec and collects in out the bytes of src up to
// last, each replaced value rewritten; paths is the match of the path Rules at the node being read.
type jsonRewriter struct {
	r     *Redactor
	src   []byte
	dec   *json.Decoder
	out   []byte
	last  int64
	paths pathSets
	// depth is the number of arrays and objects being read.
	depth int
}

// enter counts an array or object being read and refuses one nested past maxJSONDepth. It names
// only the byte offset.
func (w *jsonRewriter) enter() error {
	if w.depth >= maxJSONDepth {
		return fmt.Errorf("%w: nesting deeper than %d at byte %d", ErrCannotRedact, maxJSONDepth, w.dec.InputOffset())
	}
	w.depth++
	return nil
}

// refusal returns err, met reading the document, as an error wrapping [ErrCannotRedact]. It names
// only the byte offset, as a decoder's message can quote the content.
func (w *jsonRewriter) refusal(err error) error {
	if errors.Is(err, ErrCannotRedact) {
		return err
	}
	return fmt.Errorf("%w: invalid JSON at byte %d", ErrCannotRedact, w.dec.InputOffset())
}

// replace writes src up to start, then repl in place of src[start:end], when repl differs from it.
func (w *jsonRewriter) replace(start, end int64, repl []byte) {
	if bytes.Equal(w.src[start:end], repl) {
		return
	}
	w.out = append(w.out, w.src[w.last:start]...)
	w.out = append(w.out, repl...)
	w.last = end
}

// start returns where the token that ends at end starts, its read having begun at prev: past the
// white space, comma and colon the decoder consumes before it.
func (w *jsonRewriter) start(prev int64) int64 {
	for prev < int64(len(w.src)) {
		switch w.src[prev] {
		case ' ', '\t', '\r', '\n', ',', ':':
			prev++
		default:
			return prev
		}
	}
	return prev
}

// value reads the next value, the node w.paths is at, which when keyed is set is the value of
// the key written as key and emitted as name, rewriting it whole when a Rule claims it and walking
// into it otherwise.
func (w *jsonRewriter) value(keyed bool, key, name string) error {
	if st, ok := w.r.claim(&w.paths, keyed, key, name); ok {
		return w.claimed(st)
	}
	prev := w.dec.InputOffset()
	tok, err := w.dec.Token()
	if err != nil {
		return err
	}
	start, end := w.start(prev), w.dec.InputOffset()
	switch tok {
	case json.Delim('{'):
		if err := w.enter(); err != nil {
			return err
		}
		defer func() { w.depth-- }()
		return w.object()
	case json.Delim('['):
		if err := w.enter(); err != nil {
			return err
		}
		defer func() { w.depth-- }()
		for w.dec.More() {
			if err := w.value(false, "", ""); err != nil {
				return err
			}
		}
		_, err := w.dec.Token()
		return err
	}
	var raw, out string
	switch t := tok.(type) {
	case string:
		// A string is redacted decoded, as Value redacts it: a rule must see \u0067 as g and
		// \/ as /, not the escape's source bytes.
		raw, out = quoteJSON(t), w.r.stringJSON(t)
	case json.Number:
		raw = string(w.src[start:end])
		out = w.r.numberJSON(raw)
	default:
		return nil
	}
	if out == raw {
		return nil
	}
	if !json.Valid([]byte(out)) {
		return fmt.Errorf("%w: a redacted value at byte %d is not JSON", ErrCannotRedact, start)
	}
	w.replace(start, end, []byte(out))
	return nil
}

// claimed reads the next value, which a Rule claims, and rewrites it by st: each element of an array
// claimed in turn, with the bytes between the elements as they are, an object replaced whole by the
// marker of st, a string or number by what [Redactor.claimedText] makes of it, and a boolean or null
// by the marker of st, each as a JSON string.
func (w *jsonRewriter) claimed(st Strategy) error {
	prev := w.dec.InputOffset()
	tok, err := w.dec.Token()
	if err != nil {
		return err
	}
	start, end := w.start(prev), w.dec.InputOffset()
	switch tok {
	case json.Delim('['):
		if err := w.enter(); err != nil {
			return err
		}
		defer func() { w.depth-- }()
		for w.dec.More() {
			if err := w.claimed(st); err != nil {
				return err
			}
		}
		_, err := w.dec.Token()
		return err
	case json.Delim('{'):
		if err := w.skipObject(); err != nil {
			return err
		}
		w.replace(start, w.dec.InputOffset(), []byte(quoteJSON(st.marker())))
		return nil
	}
	repl := st.marker()
	switch t := tok.(type) {
	case string:
		repl = w.r.claimedText(st, t)
	case json.Number:
		repl = w.r.claimedText(st, t.String())
	}
	w.replace(start, end, []byte(quoteJSON(repl)))
	return nil
}

// skipObject reads the rest of an object whose "{" has been read, up to and including its closing
// "}", and discards it.
func (w *jsonRewriter) skipObject() error {
	outer := w.depth
	if err := w.enter(); err != nil {
		return err
	}
	for w.depth > outer {
		tok, err := w.dec.Token()
		if err != nil {
			return err
		}
		switch tok {
		case json.Delim('{'), json.Delim('['):
			if err := w.enter(); err != nil {
				return err
			}
		case json.Delim('}'), json.Delim(']'):
			w.depth--
		}
	}
	return nil
}

// object reads the members of an object whose "{" has been read, and its closing "}". A key is
// redacted as [Redactor.Name] redacts it, and its value is read at the key path holding the key both
// as written and as redacted.
func (w *jsonRewriter) object() error {
	for w.dec.More() {
		prev := w.dec.InputOffset()
		tok, err := w.dec.Token()
		if err != nil {
			return err
		}
		// The decoder reads an object key as a string or fails.
		key, _ := tok.(string)
		name := w.r.Name(key)
		if name != key {
			w.replace(w.start(prev), w.dec.InputOffset(), []byte(quoteJSON(name)))
		}
		w.paths.push(key, name)
		if err := w.value(true, key, name); err != nil {
			return err
		}
		w.paths.pop()
	}
	_, err := w.dec.Token()
	return err
}

// claim returns the Strategy of the Rule that claims the node paths is at, which when keyed is set is
// the value of the key written as key and emitted as name, and reports whether one does. The first
// Rule that claims the node by its key path as emitted wins, and only when none does, the first that
// claims it by a key as written: the output holds only the emitted keys, so reading it again finds the
// same Rule, or none. When a Rule before the winner claims the node by a key as written, the winner
// writes its marker whatever its Strategy: a mask or partial Strategy would keep text the earlier Rule
// covers, and the winner's own marker, not the earlier Rule's, is what it leaves as it is when it
// claims the output.
func (r *Redactor) claim(paths *pathSets, keyed bool, key, name string) (Strategy, bool) {
	st, at, ok := r.firstClaim(paths.emittedNode(), keyed, name)
	// With no redacted key on the key path, both spellings are the same.
	if paths.split == 0 {
		return st, ok
	}
	written, writtenAt, found := r.firstClaim(paths.node(), keyed, key)
	switch {
	case !ok:
		return written, found
	case found && writtenAt < at:
		return Strategy{kind: strategyMarker, tag: st.tag}, true
	}
	return st, true
}

// claimedText returns text, a string or the text of a number a Rule claims, rewritten by st as
// [Redactor.keyText] rewrites it, or the marker of st when text or the result, read as an unclaimed
// string of a JSON document, is redacted. A Rule may name the value only by a key as written, which the
// output does not hold, and quoting can show a content Rule a match the text does not: the n of a line
// break written \n is a word character, so \B holds after it. The result can keep part of a match only
// text holds, and a mask can make a match text does not hold, so both are read.
func (r *Redactor) claimedText(st Strategy, text string) string {
	if !st.rewritesText() {
		return st.marker()
	}
	out := r.keyText(st, text)
	if r.stringJSON(text) != quoteJSON(text) || r.stringJSON(out) != quoteJSON(out) {
		return st.marker()
	}
	return out
}

// firstClaim returns the Strategy, and the index in the Redaction, of the first Rule that is a name
// Rule naming key, when keyed is set, or a path Rule whose set in sets, the sets of one node, is at
// the end of its path, and reports whether there is one. at means nothing when there is none.
func (r *Redactor) firstClaim(sets []bool, keyed bool, key string) (st Strategy, at int, ok bool) {
	named := false
	if keyed {
		at, named = r.keyRule[normaliseKey(key)]
	}
	for _, p := range r.paths {
		if named && p.at > at {
			break
		}
		end := len(p.path)
		if sets[end] {
			return p.strategy, p.at, true
		}
		sets = sets[end+1:]
	}
	if named {
		return r.keys[normaliseKey(key)], at, true
	}
	return st, at, false
}
