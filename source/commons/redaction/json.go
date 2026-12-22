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
// A claimed string, number, boolean or null takes the Rule's Strategy as [Redactor.KeyJSON] writes
// it, a claimed object the Strategy's marker as a JSON string, and a claimed array has each element
// claimed so, at any depth of nested arrays. In what no Rule claims, every string value is redacted
// by the prefix, pattern and "Name:" text Rules as [Redactor.JSON] redacts it, a number by the
// pattern Rules as a whole number outside a string, and every key as [Redactor.Name] redacts it,
// while its key path stays the key as written.
//
// A string value that holds JSON text is redacted as text and is not walked as a document: a key
// named inside it is not found as a key.
//
// Redacting the output again changes nothing. b that is not exactly one JSON document, such as
// empty input, a syntax error or text after the document, returns a nil output and an error that
// wraps [ErrCannotRedact].
func (r *Redactor) JSONBytes(b []byte) ([]byte, bool, error) {
	w := &jsonRewriter{r: r, src: b, dec: newJSONDecoder(b)}
	if err := w.value(false, ""); err != nil {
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
// last, each replaced value rewritten; keys is the key path of the node being read.
type jsonRewriter struct {
	r    *Redactor
	src  []byte
	dec  *json.Decoder
	out  []byte
	last int64
	keys []string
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

// value reads the next value, the node at w.keys, which is the value of key when keyed is set,
// rewriting it whole when a Rule claims it and walking into it otherwise.
func (w *jsonRewriter) value(keyed bool, key string) error {
	if st, ok := w.r.claim(w.keys, keyed, key); ok {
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
			if err := w.value(false, ""); err != nil {
				return err
			}
		}
		_, err := w.dec.Token()
		return err
	}
	var raw string
	switch t := tok.(type) {
	case string:
		// A string is redacted decoded, as Value redacts it: a rule must see \u0067 as g and
		// \/ as /, not the escape's source bytes.
		raw = quoteJSON(t)
	case json.Number:
		raw = string(w.src[start:end])
	default:
		return nil
	}
	out := w.r.JSON(raw)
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
// marker of st, and any other value as [Redactor.keyJSON] writes it.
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
	w.replace(start, end, []byte(w.r.keyJSON(st, string(w.src[start:end]))))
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
// redacted as [Redactor.Name] redacts it, and its value is read at the key path holding the key as
// written.
func (w *jsonRewriter) object() error {
	for w.dec.More() {
		prev := w.dec.InputOffset()
		tok, err := w.dec.Token()
		if err != nil {
			return err
		}
		// The decoder reads an object key as a string or fails.
		key, _ := tok.(string)
		if name := w.r.Name(key); name != key {
			w.replace(w.start(prev), w.dec.InputOffset(), []byte(quoteJSON(name)))
		}
		w.keys = append(w.keys, key)
		if err := w.value(true, key); err != nil {
			return err
		}
		w.keys = w.keys[:len(w.keys)-1]
	}
	_, err := w.dec.Token()
	return err
}

// claim returns the Strategy of the first Rule that claims the node at the key path keys, the value
// of key when keyed is set, and reports whether one does: a name Rule naming key, or a path Rule
// matching keys.
func (r *Redactor) claim(keys []string, keyed bool, key string) (Strategy, bool) {
	at, named := 0, false
	if keyed {
		at, named = r.keyRule[normaliseKey(key)]
	}
	for _, p := range r.paths {
		if named && p.at > at {
			break
		}
		if p.path.matches(keys) {
			return p.strategy, true
		}
	}
	if named {
		return r.keys[normaliseKey(key)], true
	}
	return Strategy{}, false
}

// claimedJSON returns what st puts in place of raw, one JSON value a Rule claims: each element of
// an array claimed in turn, with the bytes between the elements as they are, and any other value
// as [Redactor.keyJSON] writes it.
func (r *Redactor) claimedJSON(st Strategy, raw []byte) []byte {
	if raw[0] != '[' {
		return []byte(r.keyJSON(st, string(raw)))
	}
	// raw is one array the decoder has read whole, so every read of it succeeds.
	dec := newJSONDecoder(raw)
	_, _ = dec.Token()
	var out []byte
	last := 0
	for dec.More() {
		var e json.RawMessage
		_ = dec.Decode(&e)
		end := int(dec.InputOffset())
		out = append(out, raw[last:end-len(e)]...)
		out = append(out, r.claimedJSON(st, e)...)
		last = end
	}
	return append(out, raw[last:]...)
}
