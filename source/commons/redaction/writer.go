package redaction

import (
	"bytes"
	"cmp"
	"io"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"
)

// maxBuffered is the most bytes a [Writer] holds without a newline. Past it, an overflow
// flush writes all but the last [overflowWindow] bytes.
const maxBuffered = 64 << 10

// overflowWindow is the tail an overflow flush retains, so that a prefix, key or value pattern
// match that starts near the flush point is still followed by enough of its secret to be
// recognised when the rest of the line arrives.
const overflowWindow = 256

// continuation is what of a secret a [Writer] still drops from the bytes it receives,
// after a flush that ended inside the secret.
type continuation int

const (
	// continueNone drops nothing.
	continueNone continuation = iota
	// continueToken drops the token characters that follow a flushed prefixed token, by
	// [Writer.tokenChar], and the marker-shaped text it continues across with the token characters
	// after that.
	continueToken
	// continueTokenChars drops the token characters that follow a flushed value pattern match, up
	// to the first byte that is not one; a marker's "[" ends it like any other such byte.
	continueTokenChars
	// continueText drops a text key value up to the end of the line.
	continueText
	// continueJSON drops a JSON key value up to its closing unescaped quote or the end of the
	// line.
	continueJSON
	// continueJSONEscape drops the byte a flushed backslash escapes, then continues as
	// continueJSON.
	continueJSONEscape
	// continueJSONValue drops the rest of a JSON key value other than a string, such as an
	// array, an object or a number, up to its end or the end of the line, by the skip state held.
	continueJSONValue
)

// Writer is an [io.Writer] that redacts every secret of a [Redaction] from the lines
// written to it before they reach its destination. It reads each line by its shape, as
// [Redaction] describes, whatever the format of the handler above it, so the raw output of a tool
// or a subprocess written beside the records is redacted as well: a line that is a JSON document
// has a key value end at the closing unescaped quote, and the value of a key that is an array, an
// object, a number, a boolean or null replaced whole by the key's marker as a JSON string, so it
// stays valid JSON; any other line has a key value run to the end of the line.
//
// A [Path] Rule applies to a complete line that is a JSON document, an object or an array, however
// long the line: with one in the Redaction, such a line is redacted as [Redactor.JSONBytes] redacts it,
// so every Rule claims in it what it claims in a JSON body, and one JSONBytes refuses, such as one
// nested too deep, is replaced whole by "[REDACTED]" as a JSON string, as is any line that opens an
// object or an array nested too deep, whatever follows it. A path Rule finds nothing in any
// other line, a cut-off JSON document or one with text after it included, nor in a line written in
// pieces, where only the name, prefix and pattern Rules apply. Held bytes that are a whole JSON
// document when [Writer.Flush] or [Writer.Close] writes them are redacted as a complete line is.
//
// It is line-buffered: a complete line is redacted whole and written with the Write that
// completes it, and the bytes after the last newline are held. A line longer than 64 KiB is
// written in pieces: once more than that is held, the writer redacts and writes everything but
// the last 256 bytes, never splitting a UTF-8 sequence, and extends the piece over any secret
// that crosses its end. When a secret runs to the end of what is held, the piece ends with the
// redacted secret and the rest of it is dropped as it arrives, a JSON key value that is not a
// string up to the bracket that closes it or the delimiter after a scalar, following the strings
// and nesting inside it, and a prefixed token or a value pattern match up to the first byte that
// is not a token character, "*" being one of a prefixed token's when the token's Rule rewrites text.
// As line redaction follows a prefixed token, and only a prefixed token,
// the drop follows it across marker-shaped text, "[REDACTED]" or "[REDACTED:<tag>]", that comes right after it, and over the
// token characters after that text. Bytes that start like a marker there are held until they
// settle: a whole marker is dropped, and bytes that cannot become one are the start of the next
// piece, as they are when the held bytes end inside them; [Writer.Flush] holds them back and
// [Writer.Close] writes them. Marker-shaped text longer than 64 KiB is written as the text it is,
// so the token characters after it are not dropped. A JSON key is recognised in a piece only when
// its value has started there: a [Writer.Flush] that ends between the key and its value writes
// both unredacted.
// A key at the start of a piece is recognised whatever byte ends the piece before it, so a longer
// name split just before a key it ends in, such as X-Cookie split before Cookie, has its value
// redacted. In a JSON line, whether a value pattern match is inside a string follows the whole
// line: each piece is read from the string state its earlier pieces and dropped bytes leave. A
// piece is therefore not a line on its own, and not a JSON document, but the destination's lines
// are the redacted lines: the pieces of one line concatenate to that line redacted whole with every
// Rule's marker. A piece may end inside a value, which a mask or partial Strategy cannot rewrite
// from a part, so every piece of a line written in pieces, its last included, writes the marker of
// the Rule that claims a secret, whatever its Strategy, and fails closed; a line written whole has
// each Rule's Strategy applied, as [Redactor.Text] redacts a line when no path Rule applies to it.
//
// A line written in pieces, by an overflow or by [Writer.Flush], cannot be checked as a
// JSON document before its end arrives, so its shape is decided by the bytes held when its first
// piece is written, and every later piece of that line is read the same way. It is JSON when
// those bytes are a whole JSON line, an object or an array, or when they start with "{" and are
// the start of a JSON document, every token in them well formed; it is plain text otherwise, so a
// line that starts with "{" but is not JSON, such as a Go %+v dump, has a key value run to the
// end of the line. Only text that follows a complete JSON document on the same line, after a
// piece of the line has been written, is read as JSON without being JSON.
//
// A Writer is safe for concurrent use; each Write is redacted and written whole before
// the next starts.
type Writer struct {
	mu  sync.Mutex
	dst io.Writer
	r   *Redactor
	// buf holds the bytes after the last newline written.
	buf []byte
	// cont is what of a flushed secret is still dropped. It is continueNone whenever buf holds
	// anything, except continueToken with buf holding the proper prefix of a marker, at most
	// [maxBuffered] bytes, that follows the dropped token and is not settled yet.
	cont continuation
	// starred reports, while cont is continueToken, that the dropped token's Rule reads "*" as a
	// token character, as [valueMatch] marks it.
	starred bool
	// skip is the state of the skip over the value continueJSONValue drops.
	skip jsonSkip
	// pieced reports that a piece of the current line has been written, and shape is then the
	// shape every later piece of that line is read as.
	pieced bool
	shape  lineShape
	// at is the string state of the current line at the first byte held in buf, or at the next
	// byte to arrive when buf is empty: the state the bytes of the line written or dropped before
	// it leave.
	at jsonString
}

// NewWriter returns a Writer that redacts with r and writes to dst.
func NewWriter(dst io.Writer, r *Redactor) *Writer {
	return &Writer{dst: dst, r: r}
}

// Write redacts and writes every line p completes and holds the rest. It returns len(p), the
// bytes it took from p, and the destination's error, or [io.ErrShortWrite] for a short write
// with none. The output of a failed write is dropped, not retried.
func (w *Writer) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	rest := w.skipContinuation(p)
	w.buf = append(w.buf, rest...)
	var out []byte
	if i := bytes.LastIndexByte(w.buf, '\n'); i >= 0 {
		for line := range bytes.Lines(w.buf[:i+1]) {
			out = append(out, w.redactLineEnd(line[:len(line)-1])...)
			out = append(out, '\n')
		}
		w.buf = w.buf[:copy(w.buf, w.buf[i+1:])]
		if cap(w.buf) > 2*maxBuffered {
			// A large batch leaves a backing array far past what a held line needs.
			if len(w.buf) == 0 {
				w.buf = nil
			} else {
				w.buf = bytes.Clone(w.buf)
			}
		}
	}
	if len(w.buf) > maxBuffered {
		out = w.appendPiece(out, w.windowStart())
	}
	return len(p), w.emit(out)
}

// Flush redacts and writes the bytes held after the last newline, as a piece of their line, read
// by the shape of the line: the shape its earlier pieces were read as, or, for its first piece,
// the shape of the held bytes as [Writer] describes. What it writes is redacted as it
// stands: a prefix, key or value pattern match the held bytes end inside is not recognised once
// the rest of it arrives. It holds back the start of a marker that a token runs up to, as
// [Writer] describes.
func (w *Writer) Flush() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.flush()
}

// Close flushes the held bytes, as [Writer.Flush] does, including the start of a marker Flush
// holds back: the stream ends there, so no token goes on across it, and it is written as the text
// it is. It does not close the destination, which stays the caller's to close.
func (w *Writer) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.flush(); err != nil {
		return err
	}
	if len(w.buf) == 0 {
		return nil
	}
	// buf holds the start of a marker after a dropped token, held for a continuation that ends
	// with the stream.
	w.cont = continueNone
	return w.flush()
}

// flush writes the held bytes as [Writer.Flush] describes, with mu held.
func (w *Writer) flush() error {
	if len(w.buf) == 0 || w.cont != continueNone {
		return nil
	}
	if !w.pieced && w.r.HasPathRules() && shapeOf(w.buf) == shapeJSON {
		// A whole document cuts no secret and leaves the line outside a string, as at is already.
		out := w.r.jsonLine(w.buf)
		w.pieced, w.shape, w.buf = true, shapeJSON, w.buf[:0]
		return w.emit(out)
	}
	return w.emit(w.appendPiece(nil, len(w.buf)))
}

// redactLineEnd returns line, the bytes of the current line up to its newline, redacted: as the
// last piece of the line, by the shape its pieces were read as, when a piece of it has been
// written, and whole, by its own shape, otherwise. The next line starts unpieced, outside a string.
func (w *Writer) redactLineEnd(line []byte) string {
	if !w.pieced {
		shape := shapeOf(line)
		if w.r.HasPathRules() && (shape == shapeJSON || tooDeep(line)) {
			return string(w.r.jsonLine(line))
		}
		return w.r.lineFrom(string(line), shape, w.at)
	}
	shape, at := w.shape, w.at
	w.pieced, w.at = false, jsonString{}
	return w.r.pieceFrom(string(line), shape, at)
}

// jsonLine returns line, a JSON document, redacted by [Redactor.JSONBytes], which applies the path
// Rules, or the marker "[REDACTED]" as a JSON string when it refuses line: a path Rule may name
// something in it.
func (r *Redactor) jsonLine(line []byte) []byte {
	out, _, err := r.JSONBytes(line)
	if err != nil {
		return []byte(quoteJSON(redacted))
	}
	return out
}

// tooDeep reports whether line starts with an object or an array nested past [maxJSONDepth], which
// [shapeOf] reads as text because [encoding/json.Valid] refuses it, valid or not.
func tooDeep(line []byte) bool {
	line = bytes.TrimSpace(line)
	if len(line) == 0 || line[0] != '{' && line[0] != '[' {
		return false
	}
	var k jsonSkip
	for _, c := range line {
		if k.next(c) == skipLast {
			return false
		}
		if k.depth > maxJSONDepth {
			return true
		}
	}
	return false
}

// windowStart returns where the window an overflow flush retains begins, moved back to the start
// of the UTF-8 sequence it would split, by at most [utf8.UTFMax]-1 bytes. It runs only once buf
// holds more than [maxBuffered] bytes, so the window starts far past the start of buf.
func (w *Writer) windowStart() int {
	cut := len(w.buf) - overflowWindow
	for i := 0; i < utf8.UTFMax-1 && !utf8.RuneStart(w.buf[cut]); i++ {
		cut--
	}
	return cut
}

// appendPiece appends to out the redacted bytes of buf up to cut, extended over every secret
// that crosses it, removes them from buf and records what of a secret that runs to the end of
// buf is still to be dropped. The first piece of a line decides the shape of the line from the
// bytes held, by [shapeOfStart].
func (w *Writer) appendPiece(out []byte, cut int) []byte {
	if !w.pieced {
		w.pieced, w.shape = true, shapeOfStart(w.buf)
	}
	end, cont := w.pieceEnd(cut)
	head := w.buf[:end]
	if cont == continueJSONEscape {
		// The trailing backslash escapes a byte not yet written; written alone it would
		// escape the next byte of the output instead.
		head = head[:len(head)-1]
	}
	out = append(out, w.r.pieceFrom(string(head), w.shape, w.at)...)
	w.at = w.at.advance(string(w.buf[:end]))
	w.buf = w.buf[:copy(w.buf, w.buf[end:])]
	w.cont = cont
	return out
}

// pieceEnd returns cut extended to the end of every key value, and every extent of a prefixed
// token or value pattern match, in buf that starts before it and does not end before it, read as
// the shape of the line, and what to drop of one that runs to the end of buf. A JSON key value
// that is not a string and runs to the end of buf takes precedence over a string inside it, and
// its skip state is kept in skip. An extent of a prefixed token that runs to the end of buf goes on
// as continueToken, and one of a value pattern match as continueTokenChars. When the last such
// extent is a prefixed token's and is followed by the proper prefix of a marker up to the end of
// buf, at most [maxBuffered] bytes, it ends the piece there instead, and the prefix stays in buf for
// [Writer.dropContinuation] to settle: the token may go on across the marker. A value pattern match
// never goes on across a marker, so the bytes after it are cut as any others are.
func (w *Writer) pieceEnd(cut int) (int, continuation) {
	cont := continueNone
	matches := w.contentMatches()
	for {
		end := cut
		end, cont = w.headerExtents(cut, end, cont)
		if w.shape == shapeJSON {
			end, cont = w.valueExtents(cut, end, cont)
		}
		end, cont = w.matchExtents(matches, cut, end, cont)
		if end == cut {
			if n := len(matches); n > 0 && cont == continueNone && w.endsBeforeMarker(matches[n-1], end) {
				w.starred = matches[n-1].starred
				return matches[n-1].end, continueToken
			}
			return end, cont
		}
		cut = end
	}
}

// headerExtents returns end extended to the end of every key value in buf that a match of the
// header of the line's shape holds, starts before cut and does not end before it, and cont set to
// what to drop of one that runs to the end of buf.
func (w *Writer) headerExtents(cut, end int, cont continuation) (int, continuation) {
	header, headerCont := w.r.textHeader, continueText
	if w.shape == shapeJSON {
		header, headerCont = w.r.jsonHeader, continueJSON
	}
	for _, m := range header.FindAllSubmatchIndex(w.buf, -1) {
		// The secret starts at the key, not at the bytes before it the match holds.
		start, _, _ := headerSpan(m)
		stop, kind := m[1], headerCont
		// The value pattern stops short of an escape whose escaped byte is not held yet.
		if w.shape == shapeJSON && stop == len(w.buf)-1 && w.buf[stop] == '\\' {
			stop, kind = len(w.buf), continueJSONEscape
		}
		if start < cut && stop >= cut {
			end = max(end, stop)
			if stop == len(w.buf) {
				cont = kind
			}
		}
	}
	return end, cont
}

// valueExtents returns end extended to the end of every value [Redactor.headerValues] finds in buf,
// read as JSON, that starts before cut and does not end before it, and cont set to what to drop of
// one that runs to the end of buf, with the skip state of a value that is not a string kept in
// skip.
func (w *Writer) valueExtents(cut, end int, cont continuation) (int, continuation) {
	for _, v := range w.r.headerValues(string(w.buf)) {
		stop, kind := v.end, continueJSON
		// A string value stops short of an escape whose escaped byte is not held yet.
		if v.str && stop == len(w.buf)-1 && w.buf[stop] == '\\' {
			stop, kind = len(w.buf), continueJSONEscape
		}
		if v.start < cut && stop >= cut {
			end = max(end, stop)
			switch {
			case v.open != nil:
				cont, w.skip = continueJSONValue, *v.open
			case v.str && stop == len(w.buf):
				cont = kind
			}
		}
	}
	return end, cont
}

// matchExtents returns end extended to the end of every one of matches that starts before cut and
// does not end before it, and cont, when it drops nothing yet, set to what to drop of one that runs
// to the end of buf, with starred set from a prefixed token's.
func (w *Writer) matchExtents(matches []valueMatch, cut, end int, cont continuation) (int, continuation) {
	for _, m := range matches {
		if m.start < cut && m.end >= cut {
			end = max(end, m.end)
			if m.end == len(w.buf) && cont == continueNone {
				cont = continueTokenChars
				if m.token {
					cont, w.starred = continueToken, m.starred
				}
			}
		}
	}
	return end, cont
}

// endsBeforeMarker reports whether m, the last extent in buf, is a prefixed token's that lies in
// the piece that ends at end and is followed by the proper prefix of a marker up to the end of buf,
// at most [maxBuffered] bytes.
func (w *Writer) endsBeforeMarker(m valueMatch, end int) bool {
	return m.token && m.end <= end && len(w.buf)-m.end <= maxBuffered && openMarker(w.buf[m.end:])
}

// contentMatches returns, in order of start, the extent in buf of every match a prefix or pattern
// Rule recognises when buf is redacted as a piece of its line, with the extents that overlap joined
// into one: the extents [Redactor.contentSpans] returns, read as the shape of the line from the
// string state at, in buf with its key values replaced as [Redactor.lineFrom] replaces them, each
// mapped back to buf. A joined extent is a prefixed token's, marked token, when the extent that
// sets its end is, or either of two that end together is, and marked starred the same way. A piece cut outside them splits no match line redaction replaces, whether
// the match is claimed whole, in parts shared with earlier Rules' matches, or with bytes it keeps,
// such as the scheme before a Bearer token; bytes of a match retained past a cut that splits it no
// longer match on their own. An extent that reaches into a replaced key value, such as a prefixed
// token that runs across its marker, extends over the whole of that value in buf.
func (w *Writer) contentMatches() []valueMatch {
	s, edits := string(w.buf), []keyEdit(nil)
	header := w.r.textHeader
	if w.shape == shapeJSON {
		header = w.r.jsonHeader
		for _, v := range w.r.headerValues(s) {
			edits = append(edits, keyEdit{start: v.value, end: v.end, n: len(v.repl())})
		}
		s = w.r.jsonValues(s, modePiece)
	}
	var keys []keyEdit
	for _, m := range header.FindAllStringSubmatchIndex(s, -1) {
		key, keyEnd, value := headerSpan(m)
		mk, _ := w.r.KeyMarker(s[key:keyEnd])
		keys = append(keys, keyEdit{start: value, end: m[1], n: len(mk)})
	}
	_, perRule := w.r.contentSpans(w.r.replaceKeys(s, w.shape, modePiece), w.shape, w.at, modePiece)
	var extents []valueMatch
	for _, ms := range perRule {
		extents = append(extents, ms...)
	}
	slices.SortFunc(extents, func(a, b valueMatch) int { return cmp.Compare(a.start, b.start) })
	joined := extents[:0]
	for _, e := range extents {
		if n := len(joined); n > 0 && e.start < joined[n-1].end {
			switch j := &joined[n-1]; {
			case e.end > j.end:
				j.end, j.token, j.starred = e.end, e.token, e.starred
			case e.end == j.end:
				j.token, j.starred = j.token || e.token, j.starred || e.starred
			}
			continue
		}
		joined = append(joined, e)
	}
	mapSpans(joined, keys)
	mapSpans(joined, edits)
	return joined
}

// skipContinuation returns p without the leading bytes that continue a flushed secret, and
// clears the continuation once p holds the byte that ends the secret. The string state moves
// over the bytes it drops, which are part of the line, and over the start of a marker it holds in
// buf, which holds no quote or backslash and so leaves the state as it was.
func (w *Writer) skipContinuation(p []byte) []byte {
	rest := w.dropContinuation(p)
	w.at = w.at.advance(string(p[:len(p)-len(rest)]))
	return rest
}

// dropContinuation returns p without the leading bytes that continue a flushed secret, and
// clears the continuation once p holds the byte that ends the secret. A token continues across
// a marker: the bytes that may start one are held in buf until they are a whole marker, dropped
// with the rest of the token, or a byte cannot extend them, or they would exceed [maxBuffered];
// the held bytes then stay in buf, ahead of the rest of p, as the start of the next piece.
func (w *Writer) dropContinuation(p []byte) []byte {
	for i, c := range p {
		switch w.cont {
		case continueNone:
			return p[i:]
		case continueToken:
			if len(w.buf) == 0 && c != '[' {
				if !w.tokenChar(c) {
					w.cont = continueNone
					return p[i:]
				}
				continue
			}
			switch whole, open := extendMarker(w.buf, c); {
			case whole:
				w.buf = w.buf[:0]
			case open && len(w.buf) < maxBuffered:
				w.buf = append(w.buf, c)
			default:
				w.cont = continueNone
				return p[i:]
			}
		case continueTokenChars:
			if !isTokenChar(c) {
				w.cont = continueNone
				return p[i:]
			}
		case continueText:
			if c == '\r' || c == '\n' {
				w.cont = continueNone
				return p[i:]
			}
		case continueJSONEscape:
			if c == '\n' {
				w.cont = continueNone
				return p[i:]
			}
			w.cont = continueJSON
		case continueJSONValue:
			// A newline ends the record, and with it the value the record cut off.
			if c == '\n' {
				w.cont = continueNone
				return p[i:]
			}
			switch w.skip.next(c) {
			case skipLast:
				w.cont = continueNone
				return p[i+1:]
			case skipAfter:
				w.cont = continueNone
				return p[i:]
			case skipInside:
			}
		case continueJSON:
			switch c {
			case '\\':
				w.cont = continueJSONEscape
			case '"', '\n':
				w.cont = continueNone
				return p[i:]
			}
		}
	}
	if w.cont == continueNone {
		return p
	}
	return nil
}

// extendMarker reports whether held, empty or a proper prefix of a match of [markerAtStart], is
// a whole marker with c after it, or still a proper prefix of one. Whether a byte extends a marker
// depends only on the bytes before it up to the first of its tag, so held is read only up to there.
func extendMarker(held []byte, c byte) (whole, open bool) {
	const head = "[REDACTED:"
	probe := append(slices.Clip(held[:min(len(held), len(head)+1)]), c)
	if loc := markerAtStart.FindIndex(probe); loc != nil && loc[1] == len(probe) {
		return true, false
	}
	closed := append(probe, ']')
	loc := markerAtStart.FindIndex(closed)
	return false, loc != nil && loc[1] == len(closed) || strings.HasPrefix(head, string(probe))
}

// openMarker reports whether b is a proper prefix of a match of [markerAtStart], not empty.
func openMarker(b []byte) bool {
	for i := range b {
		if _, open := extendMarker(b[:i], b[i]); !open {
			return false
		}
	}
	return len(b) > 0
}

// tokenChar reports whether c continues a flushed prefixed token: a character of [suffixChars], or
// "*" when the token's Rule rewrites text, as line redaction reads that Rule's tokens.
func (w *Writer) tokenChar(c byte) bool {
	return isTokenChar(c) || c == '*' && w.starred
}

// isTokenChar reports whether c is in [suffixChars], the characters of a prefixed token.
func isTokenChar(c byte) bool {
	return 'A' <= c && c <= 'Z' || 'a' <= c && c <= 'z' || '0' <= c && c <= '9' ||
		strings.IndexByte("_+/=.~-", c) >= 0
}

// emit writes out to the destination, if it holds anything.
func (w *Writer) emit(out []byte) error {
	if len(out) == 0 {
		return nil
	}
	n, err := w.dst.Write(out)
	if err != nil {
		return err
	}
	if n < len(out) {
		return io.ErrShortWrite
	}
	return nil
}
