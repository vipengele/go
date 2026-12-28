package redaction

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"
)

// testRedactor redacts the HTTP credentials, the prefix "ghp_" and the key "X-Api-Key".
func testRedactor() *Redactor {
	return New(NewRedaction().HTTP().Prefixes("ghp_").Keys("X-Api-Key"))
}

// writeAll writes each chunk to w and fails the test on an error.
func writeAll(t *testing.T, w io.Writer, chunks ...string) {
	t.Helper()
	for _, c := range chunks {
		n, err := w.Write([]byte(c))
		if err != nil {
			t.Fatalf("Write(%q): %v", c, err)
		}
		if n != len(c) {
			t.Fatalf("Write(%q) = %d, want %d", c, n, len(c))
		}
	}
}

// filler returns n bytes that are neither token characters nor part of any prefix or header.
func filler(n int) string { return strings.Repeat("#", n) }

func TestRedactingWriterSplitAtEveryOffset(t *testing.T) {
	t.Parallel()
	r := testRedactor()
	tests := []struct {
		name string
		in   string
	}{
		{"text", "x ghp_abc123 y\nAuthorization: Bearer zzz\nplain\nsent Basic dXNl= ok\n"},
		{"scheme case", "auth bearer abc\nsent BASIC xyz= ok\n{\"auth\":\"bEaReR tok\"}\nGHP_abc\n"},
		{"json", `{"msg":"Authorization: Bearer a\"b","k":"ghp_q1"}` + "\n" +
			`{"X-Api-Key":"v\\\"w","n":1}` + "\n"},
		{"mixed shapes", `Set-Cookie: sid="abc123"; Path=/` + "\n" + `{"Cookie":"sid=abc"}` + "\n" +
			`  {"x-api-key" : "k1", "n":1}` + "\n" + `{"Cookie":"cut` + "\n" + `plain "X-Api-Key":"k2"` + "\n"},
		{"whole names", "X-Cookie: v\nsent Cookie: w\n" + `{"X-Authorization":"v","msg":"a\nCookie: w","n":1}` + "\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var want strings.Builder
			for line := range strings.Lines(tt.in) {
				want.WriteString(r.line(strings.TrimSuffix(line, "\n")) + "\n")
			}
			for i := range len(tt.in) + 1 {
				for j := i; j <= len(tt.in); j++ {
					var out bytes.Buffer
					w := NewWriter(&out, r)
					writeAll(t, w, tt.in[:i], tt.in[i:j], tt.in[j:])
					if got := out.String(); got != want.String() {
						t.Fatalf("split at %d,%d: got %q, want %q", i, j, got, want.String())
					}
				}
			}
		})
	}
}

func TestRedactingWriterIdentitySplitAtEveryOffset(t *testing.T) {
	t.Parallel()
	r := New(NewRedaction().HTTP().Identity())
	in := "git@github.com: Permission denied (publickey).\nserver listen address: 0.0.0.0:8080\n" +
		"Address: 1 Main St\ncontact bob@example.org today\n" + `{"address":"1 Main St","msg":"IP address: 10.0.0.1"}` + "\n"
	want := "git@github.com: Permission denied (publickey).\nserver listen address: 0.0.0.0:8080\n" +
		"Address: [REDACTED:address]\ncontact [REDACTED:email] today\n" +
		`{"address":"[REDACTED:address]","msg":"IP address: 10.0.0.1"}` + "\n"
	for i := range len(in) + 1 {
		for j := i; j <= len(in); j++ {
			var out bytes.Buffer
			w := NewWriter(&out, r)
			writeAll(t, w, in[:i], in[i:j], in[j:])
			if got := out.String(); got != want {
				t.Fatalf("split at %d,%d: got %q, want %q", i, j, got, want)
			}
		}
	}
}

func TestRedactingWriterSplitAtPrefixBoundary(t *testing.T) {
	tests := []struct {
		name   string
		chunks []string
		want   string
	}{
		{"after tool prefix", []string{"token ghp_", "abc123 end\n"}, "token ghp_[REDACTED] end\n"},
		{"inside tool prefix", []string{"token ghp", "_abc123 end\n"}, "token ghp_[REDACTED] end\n"},
		{"after bearer prefix", []string{"Bearer ", "abc\n"}, "Bearer [REDACTED:credential]\n"},
		{"inside lower-case scheme", []string{"bea", "rer abc\n"}, "bearer [REDACTED:credential]\n"},
		{"after header separator", []string{"Cookie: ", "a=b\n"}, "Cookie: [REDACTED:credential]\n"},
		{"inside header name", []string{"Set-Coo", "kie: sid=1\n"}, "Set-Cookie: [REDACTED:credential]\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			w := NewWriter(&out, testRedactor())
			writeAll(t, w, tt.chunks...)
			if got := out.String(); got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRedactingWriterHoldsPartialLine(t *testing.T) {
	var out bytes.Buffer
	w := NewWriter(&out, testRedactor())
	writeAll(t, w, "first\nsecond ghp_abc")
	if got := out.String(); got != "first\n" {
		t.Fatalf("before Flush: got %q, want %q", got, "first\n")
	}
	if err := w.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if got, want := out.String(), "first\nsecond ghp_[REDACTED]"; got != want {
		t.Fatalf("after Flush: got %q, want %q", got, want)
	}
	// The token flushed at the end of the held bytes may continue; its remainder is redacted.
	writeAll(t, w, "def more\n")
	if got, want := out.String(), "first\nsecond ghp_[REDACTED] more\n"; got != want {
		t.Fatalf("after continuation: got %q, want %q", got, want)
	}
}

func TestRedactingWriterFlushInsideMixedCaseSchemeToken(t *testing.T) {
	var out bytes.Buffer
	w := NewWriter(&out, testRedactor())
	writeAll(t, w, "x bEaReR tok")
	if err := w.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	writeAll(t, w, "en more\n")
	if got, want := out.String(), "x bEaReR [REDACTED:credential] more\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// TestRedactingWriterFlushInsideLongerName pins that a header name at the start of a piece is
// recognised whatever ends the piece before it, while a piece that starts with the "-" of a longer
// name holds no header name.
func TestRedactingWriterFlushInsideLongerName(t *testing.T) {
	for _, tt := range []struct{ head, rest, want string }{
		{"X-", "Cookie: v\n", "X-Cookie: [REDACTED:credential]\n"},
		{"X", "-Cookie: v\n", "X-Cookie: v\n"},
	} {
		var out bytes.Buffer
		w := NewWriter(&out, testRedactor())
		writeAll(t, w, tt.head)
		if err := w.Flush(); err != nil {
			t.Fatalf("Flush: %v", err)
		}
		writeAll(t, w, tt.rest)
		if got := out.String(); got != tt.want {
			t.Errorf("%q then %q: got %q, want %q", tt.head, tt.rest, got, tt.want)
		}
	}
}

func TestRedactingWriterCloseEmitsRemainder(t *testing.T) {
	var out bytes.Buffer
	w := NewWriter(&out, testRedactor())
	writeAll(t, w, "line\nAuthorization: secret")
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if got, want := out.String(), "line\nAuthorization: [REDACTED:credential]"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// closeRecorder records whether Close was called.
type closeRecorder struct {
	bytes.Buffer
	closed bool
}

func (c *closeRecorder) Close() error { c.closed = true; return nil }

func TestRedactingWriterCloseLeavesDestinationOpen(t *testing.T) {
	dst := &closeRecorder{}
	w := NewWriter(dst, testRedactor())
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if dst.closed {
		t.Error("Close closed the destination")
	}
}

func TestRedactingWriterFlushEmptyWritesNothing(t *testing.T) {
	dst := &countingWriter{}
	w := NewWriter(dst, testRedactor())
	if err := w.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if dst.calls != 0 {
		t.Errorf("Flush with nothing held made %d writes, want 0", dst.calls)
	}
}

// countingWriter counts its Write calls.
type countingWriter struct{ calls int }

func (c *countingWriter) Write(p []byte) (int, error) { c.calls++; return len(p), nil }

func TestRedactingWriterCapAndWindow(t *testing.T) {
	var out bytes.Buffer
	w := NewWriter(&out, testRedactor())
	writeAll(t, w, filler(maxBuffered))
	if out.Len() != 0 {
		t.Fatalf("at the cap: %d bytes written, want 0", out.Len())
	}
	writeAll(t, w, "#")
	if got, want := out.Len(), maxBuffered+1-overflowWindow; got != want {
		t.Fatalf("past the cap: %d bytes written, want %d", got, want)
	}
	if err := w.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if got, want := out.String(), filler(maxBuffered+1); got != want {
		t.Errorf("after Flush: %d bytes, want %d", len(got), len(want))
	}
}

func TestRedactingWriterOverflowKeepsTokenInWindow(t *testing.T) {
	// The token starts inside the retained window, so it is redacted whole once the line ends.
	var out bytes.Buffer
	w := NewWriter(&out, testRedactor())
	head := filler(maxBuffered + 1 - overflowWindow + 10)
	writeAll(t, w, head+"ghp_SECRET", "MORE", filler(overflowWindow-20)+" end\n")
	want := head + "ghp_[REDACTED]" + filler(overflowWindow-20) + " end\n"
	if got := out.String(); got != want {
		t.Errorf("got suffix %q, want suffix %q", got[len(head)-5:], want[len(head)-5:])
	}
}

func TestRedactingWriterOverflowTokenStraddlingCut(t *testing.T) {
	t.Parallel()
	r := testRedactor()
	cut := maxBuffered + 1 - overflowWindow
	tests := []struct {
		name   string
		json   bool
		before string
		secret string
		after  string
		want   string
	}{
		{"prefixed token", false, "ghp_", "SECRET", " end\n", "#ghp_[REDACTED] end\n"},
		{"mixed-case scheme", false, "bEaReR ", "SECRET", " end\n", "#bEaReR [REDACTED:credential] end\n"},
		{"text header", false, "Authorization: ", "SECRET", "\n", "#Authorization: [REDACTED:credential]\n"},
		{"json header value", true, `"msg":"Cookie: `, `SECRET\"Q`, `","n":1}` + "\n",
			`",` + `"msg":"Cookie: [REDACTED:credential]","n":1}` + "\n"},
		{"json header key", true, `"X-Api-Key":"`, `SECRET`, `"}` + "\n",
			`",` + `"X-Api-Key":"[REDACTED]"}` + "\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// The secret starts before the cut and runs past the end of the buffer, so the
			// overflow flush emits a redacted head and the rest of the secret arrives later.
			head := filler(cut-10-len(tt.before)) + tt.before
			if tt.json {
				// The filler sits inside a first string value, so the line is valid JSON.
				head = `{"pad":"` + filler(cut-10) + `",` + tt.before
			}
			body := strings.Repeat("S", overflowWindow+20)
			var out bytes.Buffer
			w := NewWriter(&out, r)
			writeAll(t, w, head+body)
			if out.Len() == 0 {
				t.Fatal("overflow flushed nothing")
			}
			writeAll(t, w, tt.secret+"MORE", tt.after)
			got := out.String()
			if strings.Contains(got, "SECRET") || strings.Contains(got, "MORE") || strings.Contains(got, "SS") {
				t.Fatalf("secret leaked: %q", got[max(0, len(got)-200):])
			}
			if !strings.HasSuffix(got, tt.want) {
				t.Errorf("got suffix %q, want suffix %q", got[max(0, len(got)-len(tt.want)-20):], tt.want)
			}
			if tt.json && !json.Valid(bytes.TrimSuffix(out.Bytes(), []byte("\n"))) {
				t.Errorf("output line is not valid JSON")
			}
		})
	}
}

func TestRedactingWriterOverflowJSONTrailingEscape(t *testing.T) {
	t.Parallel()
	// The buffer ends on the backslash of an escape inside a header value, so the quote it
	// escapes arrives with the next write and does not end the value.
	r := testRedactor()
	pad := filler(maxBuffered - overflowWindow)
	line := `{"pad":"` + pad + `","msg":"Authorization: ` + strings.Repeat("S", overflowWindow) + `\`
	for _, earlier := range []string{"", filler(len(line)) + "\n"} {
		t.Run(fmt.Sprint(len(earlier) > 0), func(t *testing.T) {
			// An earlier line of the same length in the same write leaves its newline in the
			// buffer's memory just past the held bytes, where a piece that ran one byte past
			// them would pick it up.
			var out bytes.Buffer
			w := NewWriter(&out, r)
			writeAll(t, w, earlier+line)
			writeAll(t, w, `"LEAK","n":1}`+"\n")
			got := strings.TrimPrefix(out.String(), earlier)
			if strings.Contains(got, "LEAK") || strings.Contains(got, "SS") {
				t.Fatalf("secret leaked: %q", got[max(0, len(got)-200):])
			}
			if want := `"msg":"Authorization: [REDACTED:credential]","n":1}` + "\n"; !strings.HasSuffix(got, want) {
				t.Errorf("got suffix %q, want %q", got[max(0, len(got)-len(want)):], want)
			}
			if !json.Valid([]byte(strings.TrimSuffix(got, "\n"))) {
				t.Error("output line is not valid JSON")
			}
		})
	}
}

func TestRedactingWriterOverflowKeepsRunesWhole(t *testing.T) {
	t.Parallel()
	cut := maxBuffered + 1 - overflowWindow
	for _, r := range []string{"é", "€", "😀"} {
		for back := 1; back < len(r); back++ {
			t.Run(fmt.Sprintf("%s/%d", r, back), func(t *testing.T) {
				// The raw cut falls on the back-th byte of the rune, so the window starts back
				// bytes earlier, at the rune's first byte.
				in := filler(cut-back) + r + filler(maxBuffered+1-(cut-back)-len(r))
				var out bytes.Buffer
				w := NewWriter(&out, testRedactor())
				writeAll(t, w, in)
				if got, want := out.Len(), cut-back; got != want {
					t.Fatalf("overflow flushed %d bytes, want %d", got, want)
				}
				if err := w.Flush(); err != nil {
					t.Fatalf("Flush: %v", err)
				}
				if out.String() != in {
					t.Error("output differs from the input")
				}
			})
		}
	}
}

func TestRedactingWriterOverflowBacksUpAtMostARune(t *testing.T) {
	// Six continuation bytes end at the raw cut, which no valid UTF-8 holds: the window starts
	// utf8.UTFMax-1 bytes before the cut, inside the run.
	cut := maxBuffered + 1 - overflowWindow
	run := strings.Repeat("\x80", 6)
	in := filler(cut-5) + run + filler(maxBuffered+1-(cut-5)-len(run))
	var out bytes.Buffer
	w := NewWriter(&out, testRedactor())
	writeAll(t, w, in)
	if got, want := out.Len(), cut-(utf8.UTFMax-1); got != want {
		t.Fatalf("overflow flushed %d bytes, want %d", got, want)
	}
	if err := w.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if out.String() != in {
		t.Error("output differs from the input")
	}
}

// TestRedactingWriterOverflowSecretAtTheCut pins that a secret that starts exactly at the start
// of the retained window is left whole in the window: the overflow flush writes nothing past it,
// and the line is redacted whole when it ends.
func TestRedactingWriterOverflowSecretAtTheCut(t *testing.T) {
	t.Parallel()
	r := testRedactor()
	cut := maxBuffered + 1 - overflowWindow
	tests := []struct {
		name, head, secret, end string
	}{
		{"prefixed token", filler(cut), "ghp_SECRET ", "\n"},
		{"text header", filler(cut), "Authorization: SECRET ", "\n"},
		{"json header key", `{"pad":"` + filler(cut-10) + `",`, `"Cookie":[1],"n":"`, `"}` + "\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if len(tt.head) != cut {
				t.Fatalf("head is %d bytes, want %d", len(tt.head), cut)
			}
			in := tt.head + tt.secret + filler(maxBuffered+1-cut-len(tt.secret))
			var out bytes.Buffer
			w := NewWriter(&out, r)
			writeAll(t, w, in)
			if got := out.Len(); got != cut {
				t.Fatalf("overflow flushed %d bytes, want %d", got, cut)
			}
			writeAll(t, w, tt.end)
			whole := in + strings.TrimSuffix(tt.end, "\n")
			if got, want := out.String(), r.line(whole)+"\n"; got != want {
				t.Errorf("got suffix %q, want suffix %q", got[max(0, len(got)-300):], want[max(0, len(want)-300):])
			}
		})
	}
}

// TestRedactingWriterOverflowEarlierRuleMatchStraddlingCut pins that a piece is extended over a
// match of an earlier Rule that crosses the cut, even when a later Rule's match that overlaps it
// starts first and ends before the cut: line redaction gives the overlap to the earlier Rule, so
// a piece cut inside its match would split the secret.
func TestRedactingWriterOverflowEarlierRuleMatchStraddlingCut(t *testing.T) {
	r := New(NewRedaction().
		Pattern("a", regexp.MustCompile(`S[0-9]{30}`), nil).
		Pattern("b", regexp.MustCompile(`xS`), nil))
	cut := maxBuffered + 1 - overflowWindow
	const secret = "123456789012345678901234567890"
	// The earlier Rule's match starts 9 bytes before the cut and ends 21 bytes past it; the later
	// Rule's match "xS" ends before the cut.
	head := filler(cut-10) + "xS" + secret
	in := head + filler(maxBuffered+1-len(head))
	var out bytes.Buffer
	w := NewWriter(&out, r)
	writeAll(t, w, in)
	if out.Len() == 0 {
		t.Fatal("overflow flushed nothing")
	}
	writeAll(t, w, "\n")
	got := out.String()
	if strings.Contains(got, "12345") || strings.Contains(got, "67890") {
		t.Fatalf("secret leaked: %q", got[max(0, len(got)-300):])
	}
	if want := r.line(in) + "\n"; got != want {
		t.Errorf("got suffix %q, want suffix %q", got[max(0, len(got)-300):], want[max(0, len(want)-300):])
	}
}

// TestRedactingWriterOverflowCutsAtLineRedactionSpans pins that an overflow piece ends where the
// spans line redaction replaces end, as the Rules claim them in order: a prefixed token that runs
// across a marker continues past it, so a cut inside its tail is moved to the end of the token,
// and a later pattern that matches beside an earlier Rule's match, such as a card number right
// after a `foo` marker, is redacted in a piece the same way it is in the whole line. The pieces
// concatenate to the line redacted whole.
func TestRedactingWriterOverflowCutsAtLineRedactionSpans(t *testing.T) {
	t.Parallel()
	cut := maxBuffered + 1 - overflowWindow
	tests := []struct {
		name   string
		red    Redaction
		secret string
		// at is where secret starts, before the cut.
		at int
		// leak is a run of secret that line redaction replaces and the output must not hold.
		leak string
	}{
		{
			name:   "prefixed token across a marker",
			red:    NewRedaction().Prefixes("ghp_"),
			secret: "ghp_abc[REDACTED]defghijklmnopqrstuvwxyz ",
			at:     cut - 20,
			leak:   "jklmn",
		},
		{
			name:   "pattern beside an earlier Rule's match",
			red:    NewRedaction().Pattern("a", regexp.MustCompile(`foo`), nil).Payment(),
			secret: "foo4111111111111111 ",
			at:     cut - 10,
			leak:   "4111111111111111",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := New(tt.red)
			head := filler(tt.at) + tt.secret
			in := head + filler(maxBuffered+1-len(head))
			var out bytes.Buffer
			w := NewWriter(&out, r)
			writeAll(t, w, in)
			if out.Len() == 0 {
				t.Fatal("overflow flushed nothing")
			}
			writeAll(t, w, "\n")
			got := out.String()
			if tt.leak != "" && strings.Contains(got, tt.leak) {
				t.Fatalf("secret leaked: %q", got[max(0, len(got)-300):])
			}
			if want := r.line(in) + "\n"; got != want {
				t.Errorf("got suffix %q, want suffix %q", got[max(0, len(got)-300):], want[max(0, len(want)-300):])
			}
		})
	}
}

// TestRedactingWriterOverflowCutsOutsideRecognisedMatches pins that an overflow piece is extended
// over the whole of every match a Rule recognises, not only over the bytes it replaces: a match
// whose bytes an earlier Rule's match shares, a prefixed token whose scheme is not replaced, and a
// token holding a match of an earlier Rule are each split by a cut between their replaced bytes,
// and the bytes retained past the cut no longer match on their own. The pieces concatenate to the
// line redacted whole, and none of them holds a byte of the secret.
func TestRedactingWriterOverflowCutsOutsideRecognisedMatches(t *testing.T) {
	t.Parallel()
	cut := maxBuffered + 1 - overflowWindow
	short, long := regexp.MustCompile(`foo`), regexp.MustCompile(`foobar`)
	tests := []struct {
		name   string
		red    Redaction
		secret string
		// before is how many bytes of secret come before the cut.
		before int
		// leak is a run of secret that line redaction replaces and the output must not hold.
		leak string
	}{
		{
			name:   "match claimed in two parts, cut where they meet",
			red:    NewRedaction().Pattern("short", short, nil).Pattern("long", long, nil),
			secret: "foobar ",
			before: len("foo"),
			leak:   "bar",
		},
		{
			name:   "cut inside the scheme",
			red:    NewRedaction().HTTP(),
			secret: "Bearer SECRETTOKEN ",
			before: len("Bea"),
			leak:   "SECRET",
		},
		{
			name:   "cut at the token's first byte",
			red:    NewRedaction().HTTP(),
			secret: "Bearer SECRETTOKEN ",
			before: len("Bearer "),
			leak:   "SECRET",
		},
		{
			name:   "cut at the end of an earlier Rule's match inside a token",
			red:    NewRedaction().Identity().HTTP(),
			secret: "Bearer abc.123-45-6789.SECRETTAIL ",
			before: len("Bearer abc.123-45-6789"),
			leak:   "SECRET",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := New(tt.red)
			head := filler(cut-tt.before) + tt.secret
			in := head + filler(maxBuffered+1-len(head))
			var out bytes.Buffer
			w := NewWriter(&out, r)
			writeAll(t, w, in)
			if out.Len() == 0 {
				t.Fatal("overflow flushed nothing")
			}
			if first := out.String(); strings.Contains(first, tt.leak) {
				t.Fatalf("first piece leaked: %q", first[max(0, len(first)-300):])
			}
			writeAll(t, w, "\n")
			got := out.String()
			if strings.Contains(got, tt.leak) {
				t.Fatalf("secret leaked: %q", got[max(0, len(got)-300):])
			}
			if want := r.line(in) + "\n"; got != want {
				t.Errorf("got suffix %q, want suffix %q", got[max(0, len(got)-300):], want[max(0, len(want)-300):])
			}
		})
	}
}

// TestSourceOffset pins how an offset in replaced text maps back: before, at and after each
// replacement by its length change, and inside one to its start, or to its end for a span end.
func TestSourceOffset(t *testing.T) {
	// "ab[MK]cd[M]e" from "abXcdYYYYe": X at 2 becomes 4 bytes, YYYY at 5 becomes 3.
	edits := []keyEdit{{start: 2, end: 3, n: 4}, {start: 5, end: 9, n: 3}}
	tests := []struct {
		pos  int
		end  bool
		want int
	}{
		{0, false, 0}, {2, false, 2}, {2, true, 2}, {3, false, 2}, {3, true, 3},
		{6, false, 3}, {6, true, 3}, {7, false, 4}, {8, false, 5}, {9, true, 9},
		{10, false, 5}, {11, true, 9}, {12, false, 10},
	}
	for _, tt := range tests {
		if got := sourceOffset(tt.pos, edits, tt.end); got != tt.want {
			t.Errorf("sourceOffset(%d, end=%v) = %d, want %d", tt.pos, tt.end, got, tt.want)
		}
	}
}

// TestRedactingWriterContinuationDropsEveryTokenChar pins that the rest of a flushed token is
// dropped up to the first byte that is not a token character, including the bytes at each end of
// every range of them.
func TestRedactingWriterContinuationDropsEveryTokenChar(t *testing.T) {
	var out bytes.Buffer
	w := NewWriter(&out, testRedactor())
	writeAll(t, w, "x ghp_q")
	if err := w.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	writeAll(t, w, "AZaz09+/=.~-_:@[`{ end\n")
	if got, want := out.String(), "x ghp_[REDACTED]:@[`{ end\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestRedactingWriterJSONLinesStayValid(t *testing.T) {
	lines := []string{
		`{"msg":"Authorization: Bearer abc","level":"INFO"}`,
		`{"msg":"x","Cookie":"a=b; c=\"d\"","n":2}`,
		`{"msg":"token ghp_abc and Basic dXNl= here","set-cookie":"sid=1"}`,
		`{"msg":"Proxy-Authorization: Basic \\\"q\\\" tail","x-api-key":"k\\"}`,
	}
	in := strings.Join(lines, "\n") + "\n"
	for _, size := range []int{1, 2, 3, 7, 64} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			var out bytes.Buffer
			w := NewWriter(&out, testRedactor())
			for i := 0; i < len(in); i += size {
				writeAll(t, w, in[i:min(i+size, len(in))])
			}
			got := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
			if len(got) != len(lines) {
				t.Fatalf("%d lines, want %d: %q", len(got), len(lines), out.String())
			}
			for _, line := range got {
				if !json.Valid([]byte(line)) {
					t.Errorf("not valid JSON: %q", line)
				}
				for _, secret := range []string{"abc", "a=b", "sid=1", "dXNl", `\"q`, "k\\\\"} {
					if strings.Contains(line, secret) {
						t.Errorf("secret %q in %q", secret, line)
					}
				}
			}
		})
	}
}

func TestRedactingWriterConcurrentWriters(t *testing.T) {
	var out bytes.Buffer
	w := NewWriter(&out, testRedactor())
	const writers, perWriter = 8, 200
	var wg sync.WaitGroup
	for g := range writers {
		wg.Go(func() {
			for i := range perWriter {
				line := fmt.Sprintf("writer %d line %d ghp_SECRET%d%d\n", g, i, g, i)
				if _, err := w.Write([]byte(line)); err != nil {
					t.Errorf("Write: %v", err)
					return
				}
			}
		})
	}
	wg.Wait()
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	got := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(got) != writers*perWriter {
		t.Fatalf("%d lines, want %d", len(got), writers*perWriter)
	}
	for _, line := range got {
		if strings.Contains(line, "SECRET") || !strings.HasSuffix(line, " ghp_[REDACTED]") {
			t.Errorf("line not redacted whole: %q", line)
		}
	}
}

// failingWriter fails every write with err after writing n bytes.
type failingWriter struct {
	n   int
	err error
}

func (f *failingWriter) Write(p []byte) (int, error) { return min(f.n, len(p)), f.err }

func TestRedactingWriterDestinationError(t *testing.T) {
	errBoom := errors.New("boom")
	t.Run("write", func(t *testing.T) {
		w := NewWriter(&failingWriter{err: errBoom}, testRedactor())
		if _, err := w.Write([]byte("line\n")); !errors.Is(err, errBoom) {
			t.Errorf("Write error = %v, want %v", err, errBoom)
		}
	})
	t.Run("partial line is not written", func(t *testing.T) {
		w := NewWriter(&failingWriter{err: errBoom}, testRedactor())
		if n, err := w.Write([]byte("held")); err != nil || n != 4 {
			t.Errorf("Write = %d, %v; want 4, nil", n, err)
		}
	})
	t.Run("flush", func(t *testing.T) {
		w := NewWriter(&failingWriter{err: errBoom}, testRedactor())
		writeAll(t, w, "held")
		if err := w.Flush(); !errors.Is(err, errBoom) {
			t.Errorf("Flush error = %v, want %v", err, errBoom)
		}
	})
	t.Run("close", func(t *testing.T) {
		w := NewWriter(&failingWriter{err: errBoom}, testRedactor())
		writeAll(t, w, "held")
		if err := w.Close(); !errors.Is(err, errBoom) {
			t.Errorf("Close error = %v, want %v", err, errBoom)
		}
	})
	t.Run("short write", func(t *testing.T) {
		w := NewWriter(&failingWriter{n: 2}, testRedactor())
		if _, err := w.Write([]byte("line\n")); !errors.Is(err, io.ErrShortWrite) {
			t.Errorf("Write error = %v, want %v", err, io.ErrShortWrite)
		}
	})
}

// TestRedactingWriterPiecedLineKeepsItsShape pins that a line flushed before its end is read in
// every piece by the shape of its start: a JSON object stays valid JSON, and a plain line drops a
// quoted value to its end.
func TestRedactingWriterPiecedLineKeepsItsShape(t *testing.T) {
	tests := []struct {
		name, head, rest, want string
	}{
		{"json object", ` {"Cookie":"ab`, `c\"d","n":1}` + "\n", ` {"Cookie":"[REDACTED:credential]","n":1}` + "\n"},
		{"plain line", `Set-Cookie: sid="ab`, `c"; Path=/` + "\n", "Set-Cookie: [REDACTED:credential]\n"},
		{"json array is text", `[{"Cookie":"ab`, `c"}]` + "\n", `[{"Cookie":[REDACTED:credential]` + "\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			w := NewWriter(&out, testRedactor())
			writeAll(t, w, tt.head)
			if err := w.Flush(); err != nil {
				t.Fatalf("Flush: %v", err)
			}
			writeAll(t, w, tt.rest, "next Cookie: x\n")
			if want := tt.want + "next Cookie: [REDACTED:credential]\n"; out.String() != want {
				t.Errorf("got %q, want %q", out.String(), want)
			}
		})
	}
}

// TestRedactingWriterFlushBraceLineThatIsNotJSON pins that a held line starting with "{" that is
// not JSON is flushed as text, so a header value in it runs to the end of the line instead of
// stopping at its first quote.
func TestRedactingWriterFlushBraceLineThatIsNotJSON(t *testing.T) {
	tests := []struct {
		name, in, want string
		secrets        []string
	}{
		{"cookie", `{Cookie: sid="abc"; Path=/`, "{Cookie: [REDACTED:credential]", []string{"abc", "Path"}},
		{"go value dump", `{Header:map[Authorization:[Token "s3cr3t"]]}`,
			"{Header:map[Authorization:[REDACTED:credential]", []string{"s3cr3t", "Token"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			w := NewWriter(&out, testRedactor())
			writeAll(t, w, tt.in)
			if err := w.Flush(); err != nil {
				t.Fatalf("Flush: %v", err)
			}
			got := out.String()
			for _, s := range tt.secrets {
				if strings.Contains(got, s) {
					t.Errorf("%q leaked: %q", s, got)
				}
			}
			if got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRedactingWriterFlushWholeJSONLineStaysValid(t *testing.T) {
	for _, in := range []string{
		`{"msg":"Authorization: Bearer abc","Cookie":"a=\"b\"","n":1}`,
		`  [{"Cookie":"a=b"},"Proxy-Authorization: Basic dXNl"]`,
	} {
		t.Run(in, func(t *testing.T) {
			var out bytes.Buffer
			w := NewWriter(&out, testRedactor())
			writeAll(t, w, in)
			if err := w.Flush(); err != nil {
				t.Fatalf("Flush: %v", err)
			}
			got := out.String()
			if !json.Valid([]byte(got)) {
				t.Errorf("not valid JSON: %q", got)
			}
			for _, s := range []string{"abc", "a=", "dXNl"} {
				if strings.Contains(got, s) {
					t.Errorf("%q leaked: %q", s, got)
				}
			}
		})
	}
}

func TestRedactingWriterOverflowBraceLineThatIsNotJSON(t *testing.T) {
	// The line starts with "{" but is not JSON, and its header value straddles the overflow cut.
	head := "{Header:map[" + filler(maxBuffered-overflowWindow) + " Authorization:[Token \"s3cr3t"
	var out bytes.Buffer
	w := NewWriter(&out, testRedactor())
	writeAll(t, w, head+strings.Repeat("S", overflowWindow))
	if out.Len() == 0 {
		t.Fatal("overflow flushed nothing")
	}
	writeAll(t, w, `MORE"]]}`+"\n")
	got := out.String()
	if strings.Contains(got, "s3cr3t") || strings.Contains(got, "MORE") || strings.Contains(got, "SS") {
		t.Fatalf("secret leaked: %q", got[max(0, len(got)-200):])
	}
	if want := " Authorization:[REDACTED:credential]\n"; !strings.HasSuffix(got, want) {
		t.Errorf("got suffix %q, want %q", got[max(0, len(got)-len(want)-20):], want)
	}
}

func TestShapeOfStart(t *testing.T) {
	tests := []struct {
		in   string
		want lineShape
	}{
		{`{"a":1}`, shapeJSON},
		{`[1,"x"]`, shapeJSON},
		{` {"Cookie":"ab`, shapeJSON},
		{`{"a":"x\`, shapeJSON},
		{`{"a":tr`, shapeJSON},
		{`{"a":12`, shapeJSON},
		{`{ "a" : { "b" :`, shapeJSON},
		{`{`, shapeJSON},
		{`{Cookie: sid="abc"`, shapeText},
		{`{Header:map[Authorization:[Token "s3cr3t"]]}`, shapeText},
		{`{"a":1} Cookie: "x"`, shapeText},
		{`{"a" 1`, shapeText},
		{`[{"Cookie":"ab`, shapeText},
		{`[INFO] Cookie: "x"`, shapeText},
		{"", shapeText},
		{" \t", shapeText},
	}
	for _, tt := range tests {
		if got := shapeOfStart([]byte(tt.in)); got != tt.want {
			t.Errorf("shapeOfStart(%q) = %v, want %v", tt.in, got, tt.want)
		}
	}
}

func TestRedactorJSONHeaderValueOfAnyType(t *testing.T) {
	r := testRedactor()
	tests := []struct {
		name, in, want string
	}{
		{"array", `{"Cookie":["sid=abc"]}`, `{"Cookie":"[REDACTED:credential]"}`},
		{"object", `{"Cookie":{"a":"b"}}`, `{"Cookie":"[REDACTED:credential]"}`},
		{"number", `{"Cookie":123,"n":1}`, `{"Cookie":"[REDACTED:credential]","n":1}`},
		{"negative number", `{"x-api-key":-1.5e3}`, `{"x-api-key":"[REDACTED]"}`},
		{"bool", `{"Cookie":true}`, `{"Cookie":"[REDACTED:credential]"}`},
		{"null", `{"Cookie":null}`, `{"Cookie":"[REDACTED:credential]"}`},
		{"spacing kept", `{ "Cookie" : [ "a" , "b" ] , "n" : 1 }`, `{ "Cookie" : "[REDACTED:credential]" , "n" : 1 }`},
		{"nested", `{"req":{"In":{"Header":{"Cookie":["sid=abc"],"Accept":["*/*"]}}}}`,
			`{"req":{"In":{"Header":{"Cookie":"[REDACTED:credential]","Accept":["*/*"]}}}}`},
		{"in an array", `[{"Set-Cookie":["a=1","b=2"]},{"Cookie":{"x":[1,{"y":"]"}]}}]`,
			`[{"Set-Cookie":"[REDACTED:credential]"},{"Cookie":"[REDACTED:credential]"}]`},
		{"brackets and quotes in strings", `{"Cookie":["a]\"}","{"],"n":1}`, `{"Cookie":"[REDACTED:credential]","n":1}`},
		{"repeated key", `{"Cookie":1,"cookie":[2],"COOKIE":"3"}`,
			`{"Cookie":"[REDACTED:credential]","cookie":"[REDACTED:credential]","COOKIE":"[REDACTED:credential]"}`},
		{"escaped key text in a string", `{"msg":"see \"Cookie\": [1]"}`, `{"msg":"see \"Cookie\": [1]"}`},
		{"key after an escaped backslash", `{"a":"x\\","Cookie":[1]}`, `{"a":"x\\","Cookie":"[REDACTED:credential]"}`},
		{"other key ending in a name", `{"X-Cookie":[1]}`, `{"X-Cookie":[1]}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := r.line(tt.in)
			if got != tt.want {
				t.Errorf("line(%q) = %q, want %q", tt.in, got, tt.want)
			}
			if !json.Valid([]byte(got)) {
				t.Errorf("line(%q) = %q, not valid JSON", tt.in, got)
			}
			if again := r.line(got); again != got {
				t.Errorf("line(%q) = %q, want it unchanged", got, again)
			}
		})
	}
}

func TestRedactingWriterJSONHeaderValueSplitAtEveryOffset(t *testing.T) {
	t.Parallel()
	r := testRedactor()
	in := `{"Cookie":["sid=abc","x\"]"],"n":1}` + "\n" +
		`{"h":{"Cookie":{"a":{"b":"c"}},"X-Api-Key":12345}}` + "\n" +
		`{"Set-Cookie":true,"Cookie":null}` + "\n"
	var want strings.Builder
	for line := range strings.Lines(in) {
		want.WriteString(r.line(strings.TrimSuffix(line, "\n")) + "\n")
	}
	for i := range len(in) + 1 {
		for j := i; j <= len(in); j++ {
			var out bytes.Buffer
			w := NewWriter(&out, r)
			writeAll(t, w, in[:i], in[i:j], in[j:])
			if got := out.String(); got != want.String() {
				t.Fatalf("split at %d,%d: got %q, want %q", i, j, got, want.String())
			}
		}
	}
}

func TestRedactingWriterOverflowJSONHeaderValueStraddlingCut(t *testing.T) {
	t.Parallel()
	r := testRedactor()
	cut := maxBuffered + 1 - overflowWindow
	tests := []struct {
		name, open, more, after, want string
	}{
		{"array", `["SECRET","S`, `MORE\"]"]`, `,"n":1}`, `"Cookie":"[REDACTED:credential]","n":1}`},
		{"object", `{"a":{"b":"SECRET\\`, `MORE"}}`, `,"n":1}`, `"Cookie":"[REDACTED:credential]","n":1}`},
		{"number", `1234`, `5678`, `,"n":1}`, `"Cookie":"[REDACTED:credential]","n":1}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// The value starts before the cut and runs past the end of the buffer, so the overflow
			// flush emits the redacted value and the rest of it is dropped as it arrives.
			head := `{"pad":"` + filler(cut-20) + `","Cookie":` + tt.open
			body := strings.Repeat("S", overflowWindow+20)
			if tt.name == "number" {
				body = strings.Repeat("9", overflowWindow+20)
			}
			var out bytes.Buffer
			w := NewWriter(&out, r)
			writeAll(t, w, head+body)
			if out.Len() == 0 {
				t.Fatal("overflow flushed nothing")
			}
			writeAll(t, w, tt.more, tt.after+"\n")
			got := out.String()
			for _, s := range []string{"SECRET", "MORE", "SS", "99", "1234", "5678"} {
				if strings.Contains(got, s) {
					t.Fatalf("%q leaked: %q", s, got[max(0, len(got)-200):])
				}
			}
			if !strings.HasSuffix(got, tt.want+"\n") {
				t.Errorf("got suffix %q, want suffix %q", got[max(0, len(got)-len(tt.want)-20):], tt.want)
			}
			if !json.Valid(bytes.TrimSuffix(out.Bytes(), []byte("\n"))) {
				t.Error("output line is not valid JSON")
			}
		})
	}
}

func TestRedactingWriterJSONHeaderValueCutAfterBackslash(t *testing.T) {
	// A piece ends on the backslash of an escape inside a string nested in a header value that is
	// not a string, so the quote it escapes arrives with the next write and does not end the
	// string or the value.
	r := testRedactor()
	const rest = `"x","tok"]}`
	tests := []struct {
		name, head string
		flush      bool
	}{
		{"overflow", `{"Cookie":["a` + strings.Repeat("S", maxBuffered-len(`{"Cookie":["a`)) + `\`, false},
		{"flush", `{"Cookie":["a\`, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			w := NewWriter(&out, r)
			writeAll(t, w, tt.head)
			if tt.flush {
				if err := w.Flush(); err != nil {
					t.Fatalf("Flush: %v", err)
				}
			}
			if out.Len() == 0 {
				t.Fatal("nothing was written before the rest arrived")
			}
			writeAll(t, w, rest+"\n")
			got := out.String()
			for _, s := range []string{"tok", `x"`, "SS"} {
				if strings.Contains(got, s) {
					t.Fatalf("%q leaked: %q", s, got)
				}
			}
			if want := r.line(tt.head+rest) + "\n"; got != want {
				t.Errorf("got %q, want %q", got, want)
			}
			if want := `{"Cookie":"[REDACTED:credential]"}` + "\n"; got != want {
				t.Errorf("got %q, want %q", got, want)
			}
			if !json.Valid(bytes.TrimSuffix(out.Bytes(), []byte("\n"))) {
				t.Error("output line is not valid JSON")
			}
		})
	}
}

func TestRedactingWriterFlushInsideJSONHeaderValue(t *testing.T) {
	var out bytes.Buffer
	w := NewWriter(&out, testRedactor())
	writeAll(t, w, `{"Cookie":["sid=a`)
	if err := w.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	writeAll(t, w, `bc","[\"]"],"n":1}`+"\n", `{"Cookie":["x"]}`+"\n")
	want := `{"Cookie":"[REDACTED:credential]","n":1}` + "\n" + `{"Cookie":"[REDACTED:credential]"}` + "\n"
	if got := out.String(); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// TestRedactingWriterNewlineEndsAFlushedJSONValue pins that a newline ends what of a flushed JSON
// header value is still dropped, whether the flush ended inside a value that is not a string or
// right after a backslash inside a string, so the lines after it are written.
func TestRedactingWriterNewlineEndsAFlushedJSONValue(t *testing.T) {
	tests := []struct{ name, head, want string }{
		{"array", `{"Cookie":[1,`, `{"Cookie":"[REDACTED:credential]"`},
		{"escape", `{"Cookie":"ab\`, `{"Cookie":"[REDACTED:credential]`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			w := NewWriter(&out, testRedactor())
			writeAll(t, w, tt.head)
			if err := w.Flush(); err != nil {
				t.Fatalf("Flush: %v", err)
			}
			writeAll(t, w, "\nafter\n", "next\n")
			if got, want := out.String(), tt.want+"\nafter\nnext\n"; got != want {
				t.Errorf("got %q, want %q", got, want)
			}
		})
	}
}

// writeChunks writes each chunk to a new writer that redacts with red and returns what reaches the
// destination.
func writeChunks(t *testing.T, red Redaction, chunks ...string) string {
	t.Helper()
	var out bytes.Buffer
	writeAll(t, NewWriter(&out, New(red)), chunks...)
	return out.String()
}

// checkPiecedLine fails the test unless the chunks, which concatenate to one JSON line, are
// redacted to what a single write of that line produces, without secret, as valid JSON.
func checkPiecedLine(t *testing.T, red Redaction, secret string, chunks ...string) {
	t.Helper()
	got := writeChunks(t, red, chunks...)
	want := writeChunks(t, red, strings.Join(chunks, ""))
	if strings.Contains(got, secret) {
		t.Errorf("secret %q leaked: %q", secret, got[max(0, len(got)-200):])
	}
	if got != want {
		t.Errorf("pieced output ends %q, want %q", got[max(0, len(got)-200):], want[max(0, len(want)-200):])
	}
	if !json.Valid([]byte(strings.TrimSuffix(got, "\n"))) {
		t.Error("output line is not valid JSON")
	}
}

func TestRedactingWriterPieceStartsInsideString(t *testing.T) {
	t.Parallel()
	// The piece after an overflow starts inside the string value, so a value pattern match in it
	// is inside a string although no quote of that piece opens one.
	for _, tt := range []struct {
		name   string
		red    Redaction
		secret string
	}{
		{"email", NewRedaction().Identity(), "bob@example.org"},
		{"card", NewRedaction().Payment(), "4111111111111111"},
	} {
		tail := ` contact ` + tt.secret + `"}` + "\n"
		for _, n := range []int{70000, maxBuffered + 1, maxBuffered + overflowWindow + 3, 100000} {
			t.Run(fmt.Sprint(tt.name, "/write/", n), func(t *testing.T) {
				checkPiecedLine(t, tt.red, tt.secret, `{"msg":"`+strings.Repeat("a", n), tail)
			})
			line := `{"msg":"` + strings.Repeat("a", n) + tail
			for _, size := range []int{32 << 10, 32<<10 + 7, 50000} {
				t.Run(fmt.Sprint(tt.name, "/chunks/", n, "/", size), func(t *testing.T) {
					var chunks []string
					for i := 0; i < len(line); i += size {
						chunks = append(chunks, line[i:min(i+size, len(line))])
					}
					checkPiecedLine(t, tt.red, tt.secret, chunks...)
				})
			}
		}
	}
}

func TestRedactingWriterPieceStartsAfterBackslash(t *testing.T) {
	t.Parallel()
	// The overflow cut falls right after a backslash inside a string that holds no secret, so the
	// next piece starts with the byte that backslash escapes.
	red := NewRedaction().Identity()
	head := `{"msg":"` + strings.Repeat("a", maxBuffered-overflowWindow) + `\`
	for _, tt := range []struct{ name, window, rest string }{
		// An escaped quote leaves the email inside the string.
		{"quote", `"` + strings.Repeat("a", overflowWindow-1), ` contact bob@example.org"}`},
		// The "n" of "\n" is not part of the email that follows it.
		{"letter", "nbob@example.org" + strings.Repeat(" ", overflowWindow-len("nbob@example.org")), `"}`},
		// An escaped backslash is followed by an escape of its own.
		{"backslash", `\\nbob@example.org` + strings.Repeat(" ", overflowWindow-len(`\\nbob@example.org`)), `"}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			checkPiecedLine(t, red, "bob@example.org", head+tt.window, tt.rest+"\n")
		})
	}
}

func TestRedactingWriterPieceCutInsideUnicodeEscape(t *testing.T) {
	t.Parallel()
	// A cut anywhere inside a "\u0041" escape, by overflow or by Flush, leaves the escape whole: the
	// hex digits at the start of the next piece belong to it, not to the address that follows.
	red := NewRedaction().Identity()
	r := New(red)
	const escape = `\u0041`
	for cut := 1; cut < len(escape); cut++ {
		prefix := `{"msg":"` + strings.Repeat("a", maxBuffered-overflowWindow)
		head := prefix + escape[:cut]
		rest := escape[cut:] + "bob@example.org"
		window := rest + strings.Repeat(" ", overflowWindow-len(rest))
		t.Run(fmt.Sprint("overflow/", cut), func(t *testing.T) {
			checkPiecedLine(t, red, "bob@example.org", head+window, `"}`+"\n")
		})
		t.Run(fmt.Sprint("flush/", cut), func(t *testing.T) {
			var out bytes.Buffer
			w := NewWriter(&out, r)
			writeAll(t, w, `{"msg":"x`+escape[:cut])
			if err := w.Flush(); err != nil {
				t.Fatalf("Flush: %v", err)
			}
			writeAll(t, w, rest+`"}`+"\n")
			got := out.String()
			if want := writeChunks(t, red, `{"msg":"x`+escape+"bob@example.org"+`"}`+"\n"); got != want {
				t.Errorf("got %q, want %q", got, want)
			}
			if !json.Valid([]byte(strings.TrimSuffix(got, "\n"))) {
				t.Errorf("output line is not valid JSON: %q", got)
			}
		})
	}
}

func TestRedactingWriterReleasesOversizedBufferAfterLargeBatch(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	w := NewWriter(&out, testRedactor())
	writeAll(t, w, strings.Repeat("short line\n", 1<<20/11)+"tail")
	if c := cap(w.buf); c > 2*maxBuffered {
		t.Errorf("cap(buf) = %d after the batch, want at most %d", c, 2*maxBuffered)
	}
	if got := string(w.buf); got != "tail" {
		t.Errorf("held %q, want %q", got, "tail")
	}
}

// TestRedactingWriterBackslashKeyNameSplitAtEveryOffset pins that a member whose name holds a
// backslash and matches a key as written has its value redacted through the writer, whatever its
// type, when the line is split anywhere.
func TestRedactingWriterBackslashKeyNameSplitAtEveryOffset(t *testing.T) {
	r := New(NewRedaction().Keys(`a\b`))
	in := `{"a\b":"s1","a\b":12,"a\b":true,"a\b":null,"a\b":{"x":"s2"},"a\b":["s3"],"n":1}` + "\n"
	want := `{"a\b":"[REDACTED]","a\b":"[REDACTED]","a\b":"[REDACTED]","a\b":"[REDACTED]",` +
		`"a\b":"[REDACTED]","a\b":"[REDACTED]","n":1}` + "\n"
	for i := range len(in) + 1 {
		var out bytes.Buffer
		w := NewWriter(&out, r)
		writeAll(t, w, in[:i], in[i:])
		if got := out.String(); got != want {
			t.Fatalf("split at %d: got %q, want %q", i, got, want)
		}
	}
}

// TestRedactingWriterEscapedJSONKeyName pins that the value of a JSON key whose name holds an
// escape is redacted through the writer as line redaction redacts it, whole, when the line is
// split anywhere and when an overflow cut falls inside the value.
func TestRedactingWriterEscapedJSONKeyName(t *testing.T) {
	t.Parallel()
	r := testRedactor()
	in := `{"Coo\u006bie":"session\"value","\u0041uthorization":"Bearer abc","n":1}` + "\n" +
		`{"X-Api-\u004bey":[1,"two"],"n":2}` + "\n"
	var want strings.Builder
	for line := range strings.Lines(in) {
		want.WriteString(r.line(strings.TrimSuffix(line, "\n")) + "\n")
	}
	for _, s := range []string{"session", "value", "abc", "two"} {
		if strings.Contains(want.String(), s) {
			t.Fatalf("%q leaked from line redaction: %q", s, want.String())
		}
	}
	for i := range len(in) + 1 {
		for j := i; j <= len(in); j++ {
			var out bytes.Buffer
			w := NewWriter(&out, r)
			writeAll(t, w, in[:i], in[i:j], in[j:])
			if got := out.String(); got != want.String() {
				t.Fatalf("split at %d,%d: got %q, want %q", i, j, got, want.String())
			}
		}
	}

	cut := maxBuffered + 1 - overflowWindow
	head := `{"pad":"` + filler(cut-20) + `","Coo\u006bie":"SECRET`
	tests := []struct{ name, body, more string }{
		{"open", strings.Repeat("S", overflowWindow+20), `MORE\"MORE","n":1}`},
		{"escape", strings.Repeat("S", overflowWindow+20) + `\`, `"MORE","n":1}`},
		{"closed", strings.Repeat("S", overflowWindow) + `","n":1`, `,"m":2}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			w := NewWriter(&out, r)
			writeAll(t, w, head+tt.body)
			if out.Len() == 0 {
				t.Fatal("overflow flushed nothing")
			}
			writeAll(t, w, tt.more+"\n")
			got := out.String()
			for _, s := range []string{"SECRET", "MORE", "SS"} {
				if strings.Contains(got, s) {
					t.Fatalf("%q leaked: %q", s, got[max(0, len(got)-200):])
				}
			}
			if want := r.line(head+tt.body+tt.more) + "\n"; got != want {
				t.Errorf("got %q, want %q", got[max(0, len(got)-120):], want[max(0, len(want)-120):])
			}
			if !json.Valid(bytes.TrimSuffix(out.Bytes(), []byte("\n"))) {
				t.Error("output line is not valid JSON")
			}
		})
	}
}

// markerChainRedactor redacts two prefixes, one of which extends the other, as a prefixed token
// that runs across marker-shaped text is redacted through it.
func markerChainRedactor() *Redactor {
	return New(NewRedaction().Prefixes("gh").Prefixes("ghp_"))
}

// tokenStart is how every head writePieced is given starts.
const tokenStart = "x ghp_"

// writePieced writes head, which starts with tokenStart, to a new writer that redacts with r, makes
// it write head as a piece of its line, by an overflow or by a Flush, then writes rest, and returns
// the line and what reaches the destination. For an overflow the line starts with filler and the
// token is lengthened, so that it crosses the overflow cut.
func writePieced(t *testing.T, r *Redactor, overflow bool, head, rest string) (line, got string) {
	t.Helper()
	if overflow {
		head = filler(maxBuffered) + tokenStart + strings.Repeat("a", overflowWindow+40) + head[len(tokenStart):]
	}
	var out bytes.Buffer
	w := NewWriter(&out, r)
	writeAll(t, w, head)
	if overflow {
		if out.Len() == 0 {
			t.Fatal("overflow flushed nothing")
		}
	} else if err := w.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	writeAll(t, w, rest)
	return head + rest, out.String()
}

// TestRedactingWriterTokenContinuesAcrossMarker pins that the rest of a prefixed token written as
// the end of a piece follows the token across marker-shaped text and the token characters after
// it, as line redaction does, whether the piece ends at the token, inside the marker or after it,
// and that text which turns out not to be a marker is kept as line redaction keeps it.
func TestRedactingWriterTokenContinuesAcrossMarker(t *testing.T) {
	t.Parallel()
	r := markerChainRedactor()
	tests := []struct{ name, head, rest string }{
		{"before marker", "x ghp_abc", "[REDACTED:n]secret end\n"},
		{"inside marker", "x ghp_abc[RED", "ACTED:n]secret end\n"},
		{"inside tag", "x ghp_abc[REDACTED:", "n]secret end\n"},
		{"after marker", "x ghp_abc[REDACTED:n]", "secret end\n"},
		{"inside next marker", "x ghp_abc[REDACTED:n]sec[REDACTED", ":m]ret end\n"},
		{"not a marker", "x ghp_abc[x", "y]z end\n"},
		{"newline inside marker", "x ghp_abc[RED", "\nsecret end\n"},
		{"empty tag", "x ghp_abc[REDACTED:", "]secret end\n"},
	}
	for _, tt := range tests {
		for _, overflow := range []bool{false, true} {
			t.Run(fmt.Sprint(tt.name, "/overflow=", overflow), func(t *testing.T) {
				line, got := writePieced(t, r, overflow, tt.head, tt.rest)
				var want strings.Builder
				for l := range strings.Lines(line) {
					want.WriteString(r.Text(strings.TrimSuffix(l, "\n")) + "\n")
				}
				if got != want.String() {
					t.Errorf("got %q, want %q", got[max(0, len(got)-80):], want.String()[max(0, want.Len()-80):])
				}
				if strings.Contains(got, "secret") != strings.Contains(want.String(), "secret") {
					t.Errorf("secret leaked: %q", got[max(0, len(got)-80):])
				}
			})
		}
	}
}

// TestRedactingWriterTokenAcrossMarkerSplitAtEveryOffset pins that a line holding a prefixed token
// that runs across a marker is redacted as line redaction redacts it, wherever a Flush or an
// overflow cut that ends inside the token chain falls.
func TestRedactingWriterTokenAcrossMarkerSplitAtEveryOffset(t *testing.T) {
	t.Parallel()
	r := markerChainRedactor()
	in := "x ghp_abc[REDACTED:n]se[x[REDACTED]cr[REDACTED:a]et [y\n"
	// A Flush that ends before the first token character leaves a prefix the rest cannot complete.
	for i := len(tokenStart) - 1; i < len(in); i++ {
		for _, overflow := range []bool{false, true} {
			if overflow && i < len(tokenStart) {
				continue
			}
			line, got := writePieced(t, r, overflow, in[:i], in[i:])
			if want := r.Text(strings.TrimSuffix(line, "\n")) + "\n"; got != want {
				t.Fatalf("split at %d, overflow=%v: got %q, want %q",
					i, overflow, got[max(0, len(got)-80):], want[max(0, len(want)-80):])
			}
		}
	}
}

// TestRedactingWriterPatternMatchStopsAtMarker pins that the rest of a value pattern match written
// as the end of a piece is dropped up to the first byte that is not a token character, and does not
// follow the match across marker-shaped text after it, as line redaction does not: only a prefixed
// token continues across a marker.
func TestRedactingWriterPatternMatchStopsAtMarker(t *testing.T) {
	r := New(NewRedaction().Payment())
	tests := []struct{ name, head, rest string }{
		{"inside marker", "card 4111111111111111[RE", "DACTED]note end\n"},
		{"at match end", "card 4111111111111111", "[REDACTED]note end\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			w := NewWriter(&out, r)
			writeAll(t, w, tt.head)
			if err := w.Flush(); err != nil {
				t.Fatalf("Flush: %v", err)
			}
			writeAll(t, w, tt.rest)
			line := strings.TrimSuffix(tt.head+tt.rest, "\n")
			if got, want := out.String(), r.Text(line)+"\n"; got != want {
				t.Errorf("got %q, want %q", got, want)
			}
		})
	}
}

// TestRedactingWriterCloseWritesHeldMarkerStart pins that the start of a marker held after a
// flushed token is written by Close, as line redaction keeps text that never becomes a marker.
func TestRedactingWriterCloseWritesHeldMarkerStart(t *testing.T) {
	r := markerChainRedactor()
	var out bytes.Buffer
	w := NewWriter(&out, r)
	writeAll(t, w, "x ghp_abc[RED")
	if err := w.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if got, want := out.String(), r.Text("x ghp_abc[RED"); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// TestRedactingWriterCloseEndsStream pins that Close writes everything the writer holds, the
// start of a marker after a prefixed token included, as line redaction keeps it, whether or not a
// Flush came first, and that a second Close writes nothing.
func TestRedactingWriterCloseEndsStream(t *testing.T) {
	cases := []struct {
		name, line string
		flush      bool
	}{
		{"marker tag after token", "x ghp_abc[REDACTED:foo", false},
		{"marker head after token", "ghp_abc[RE", false},
		{"after a flush", "x ghp_abc[REDACTED:foo", true},
		{"empty", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := markerChainRedactor()
			var out bytes.Buffer
			w := NewWriter(&out, r)
			writeAll(t, w, tc.line)
			if tc.flush {
				if err := w.Flush(); err != nil {
					t.Fatalf("Flush: %v", err)
				}
			}
			if err := w.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}
			want := r.Text(tc.line)
			if got := out.String(); got != want {
				t.Fatalf("got %q, want %q", got, want)
			}
			if err := w.Close(); err != nil {
				t.Fatalf("second Close: %v", err)
			}
			if got := out.String(); got != want {
				t.Errorf("second Close wrote %q", got[len(want):])
			}
		})
	}
}

// TestRedactingWriterUnendingMarkerAfterToken pins that marker-shaped text after a flushed token
// that never ends is held no longer than the buffer cap, then written as the text it is.
func TestRedactingWriterUnendingMarkerAfterToken(t *testing.T) {
	r := markerChainRedactor()
	var out bytes.Buffer
	w := NewWriter(&out, r)
	writeAll(t, w, "x ghp_abc")
	if err := w.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	tag := "[REDACTED:" + strings.Repeat("a", 2*maxBuffered)
	for i := 0; i < len(tag); i += 4096 {
		writeAll(t, w, tag[i:min(i+4096, len(tag))])
		if len(w.buf) > maxBuffered+4096 {
			t.Fatalf("holds %d bytes", len(w.buf))
		}
	}
	writeAll(t, w, " end\n")
	if got, want := out.String(), r.Text("x ghp_abc"+tag+" end")+"\n"; got != want {
		t.Errorf("got %d bytes ending %q, want %d ending %q", len(got), got[len(got)-40:], len(want), want[len(want)-40:])
	}
}

// TestRedactingWriterOverflowHoldsAMarkerStartUpToTheCap pins how much of the start of a marker
// after a prefixed token an overflow holds back: [maxBuffered] bytes, so the piece ends with the
// token, and not one more, so the piece ends at the cut instead.
func TestRedactingWriterOverflowHoldsAMarkerStartUpToTheCap(t *testing.T) {
	r := testRedactor()
	const token = "x ghp_abc"
	for _, tt := range []struct {
		name        string
		held, piece int
	}{
		{"at the cap", maxBuffered, len(token)},
		{"past the cap", maxBuffered + 1, len(token) + maxBuffered + 1 - overflowWindow},
	} {
		t.Run(tt.name, func(t *testing.T) {
			in := token + "[REDACTED:" + strings.Repeat("a", tt.held-len("[REDACTED:"))
			want := r.line(in[:tt.piece])
			var out bytes.Buffer
			w := NewWriter(&out, r)
			writeAll(t, w, in)
			if got := out.String(); got != want {
				t.Errorf("overflow wrote %d bytes ending %q, want %d ending %q",
					len(got), got[max(0, len(got)-40):], len(want), want[max(0, len(want)-40):])
			}
		})
	}
}

// TestRedactingWriterFlushWritesTheTextAfterAToken pins that Flush writes every held byte when a
// prefixed token is followed by text that cannot start a marker: only the start of a marker after
// the token is held back.
func TestRedactingWriterFlushWritesTheTextAfterAToken(t *testing.T) {
	var out bytes.Buffer
	w := NewWriter(&out, testRedactor())
	writeAll(t, w, "x ghp_abc yyy")
	if err := w.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if got, want := out.String(), "x ghp_[REDACTED] yyy"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// TestRedactingWriterKeepsABufferOfTwiceTheCap pins the capacity past which a batch of complete
// lines releases the held backing array: one of exactly twice [maxBuffered] is kept for the next
// line, and a larger one is dropped, to nothing when no partial line is held.
func TestRedactingWriterKeepsABufferOfTwiceTheCap(t *testing.T) {
	line := filler(1023) + "\n"
	batch := strings.Repeat(line, 2*maxBuffered/len(line))
	for _, tt := range []struct {
		name string
		in   string
		want int
	}{
		{"at twice the cap", batch, 2 * maxBuffered},
		{"past twice the cap", batch + line, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			w := NewWriter(&out, testRedactor())
			writeAll(t, w, tt.in)
			if c := cap(w.buf); c != tt.want {
				t.Errorf("cap(buf) = %d after a batch of %d bytes, want %d", c, len(tt.in), tt.want)
			}
			if out.String() != tt.in {
				t.Error("the batch was not written as it is")
			}
		})
	}
}

// TestRedactingWriterOverflowJSONTokenAfterKeyValues pins that an overflow cut inside a prefixed
// token of a JSON line, after key values whose markers are shorter than the values, a string and
// an array, moves to the end of the token, read where the token lies in the held bytes and not in
// the bytes with the values replaced, so no byte of the token is written.
func TestRedactingWriterOverflowJSONTokenAfterKeyValues(t *testing.T) {
	r := testRedactor()
	cut := maxBuffered + 1 - overflowWindow
	start := `{"Cookie":"` + strings.Repeat("S", 100) + `","X-Api-Key":[` + strings.Repeat("1,", 50) + `1],"m":"`
	head := start + filler(cut-20-len(start)) + "ghp_" + strings.Repeat("Q", 40)
	in := head + filler(maxBuffered+1-len(head))
	var out bytes.Buffer
	w := NewWriter(&out, r)
	writeAll(t, w, in)
	if out.Len() == 0 {
		t.Fatal("overflow flushed nothing")
	}
	writeAll(t, w, `"}`+"\n")
	got := out.String()
	for _, s := range []string{"Q", "SS", "1,1"} {
		if strings.Contains(got, s) {
			t.Fatalf("%q leaked: %q", s, got[max(0, len(got)-300):])
		}
	}
	if want := r.line(in+`"}`) + "\n"; got != want {
		t.Errorf("got suffix %q, want suffix %q", got[max(0, len(got)-300):], want[max(0, len(want)-300):])
	}
}

// TestRedactingWriterOverflowCardASweepFinds pins that an overflow cut inside a card number whose
// word boundary only the marker of a later Rule gives, which line redaction finds in a sweep after
// that Rule claims, moves to the end of the card.
func TestRedactingWriterOverflowCardASweepFinds(t *testing.T) {
	r := New(NewRedaction().Payment().Pattern("a", regexp.MustCompile(`foo`), nil))
	cut := maxBuffered + 1 - overflowWindow
	head := filler(cut-10) + "foo4111111111111111 "
	in := head + filler(maxBuffered+1-len(head))
	var out bytes.Buffer
	w := NewWriter(&out, r)
	writeAll(t, w, in)
	if out.Len() == 0 {
		t.Fatal("overflow flushed nothing")
	}
	writeAll(t, w, "\n")
	got := out.String()
	if strings.Contains(got, "4111") {
		t.Fatalf("card leaked: %q", got[max(0, len(got)-300):])
	}
	if want := r.line(in) + "\n"; got != want {
		t.Errorf("got suffix %q, want suffix %q", got[max(0, len(got)-300):], want[max(0, len(want)-300):])
	}
}

// TestRedactingWriterOverflowCutBetweenTouchingMatches pins that an overflow cut where one match
// ends and the next, touching it, starts ends the piece there: matches that only touch are apart,
// so the piece takes the first and leaves the second whole for the next piece.
func TestRedactingWriterOverflowCutBetweenTouchingMatches(t *testing.T) {
	r := New(NewRedaction().Pattern("n", regexp.MustCompile(`\d{4}`), nil))
	cut := maxBuffered + 1 - overflowWindow
	head := filler(cut-4) + "1234"
	in := head + "5678" + filler(maxBuffered+1-len(head)-4)
	var out bytes.Buffer
	w := NewWriter(&out, r)
	writeAll(t, w, in)
	if got, want := out.String(), r.line(head); got != want {
		t.Errorf("overflow wrote %q, want %q", got[max(0, len(got)-40):], want[max(0, len(want)-40):])
	}
	writeAll(t, w, "\n")
	if got, want := out.String(), r.line(in)+"\n"; got != want {
		t.Errorf("got suffix %q, want suffix %q", got[max(0, len(got)-300):], want[max(0, len(want)-300):])
	}
}

// TestOpenMarker pins that a whole marker is not the proper prefix of one, nor is empty text, and
// that the start of a marker is.
func TestOpenMarker(t *testing.T) {
	for in, want := range map[string]bool{
		"":             false,
		"[":            true,
		"[REDACTED":    true,
		"[REDACTED:a":  true,
		"[REDACTED:a]": false,
		"[REDACTED]":   false,
		"[x":           false,
	} {
		if got := openMarker([]byte(in)); got != want {
			t.Errorf("openMarker(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestRedactingWriterRewritesWholeLinesAndMarksCutValues(t *testing.T) {
	red := NewRedaction().
		Add(NewRule(Name("password"), Partial("pw"))).
		Add(NewRule(Prefix("ghp_"), Mask("gh")))
	tests := []struct {
		name   string
		writes []string
		want   string
	}{
		{"whole line", []string{`{"password":"abcdefghij","t":"ghp_abcd"}` + "\n"}, `{"password":"ab*******j","t":"ghp_****"}` + "\n"},
		{"split line", []string{`{"password":"abcde`, `fghij","t":"ghp_ab`, `cd"}` + "\n"}, `{"password":"ab*******j","t":"ghp_****"}` + "\n"},
		{"json value cut by a flush", []string{`{"password":"abcde`, "", `fghij"}` + "\n"}, `{"password":"[REDACTED:pw]"}` + "\n"},
		{"token cut by a flush", []string{"t ghp_ab", "", "cd end\n"}, "t ghp_[REDACTED:gh] end\n"},
		{"token cut by a flush before a star", []string{"t ghp_ab", "", "*rest end\n"}, "t ghp_[REDACTED:gh] end\n"},
		{"starred token cut by a flush", []string{"t ghp_a*b", "", "c end\n"}, "t ghp_[REDACTED:gh] end\n"},
		{"text value cut by a flush", []string{"password: abc", "", "defghij\n"}, "password: [REDACTED:pw]\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			w := NewWriter(&out, New(red))
			for _, p := range tt.writes {
				if p == "" {
					if err := w.Flush(); err != nil {
						t.Fatal(err)
					}
					continue
				}
				if _, err := w.Write([]byte(p)); err != nil {
					t.Fatal(err)
				}
			}
			if got := out.String(); got != tt.want {
				t.Errorf("output = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestRedactingWriterContinuesAFlushedTokenByItsOwnRulesCharacters pins that a token cut by a flush
// goes on over "*" only when its own Rule rewrites text: a Marker token ends at the star, as line
// redaction ends it, even beside a Mask prefix Rule.
func TestRedactingWriterContinuesAFlushedTokenByItsOwnRulesCharacters(t *testing.T) {
	r := New(NewRedaction().
		Add(NewRule(Prefix("mk_"), Marker("mk"))).
		Add(NewRule(Prefix("ghp_"), Mask("gh"))))
	for _, tt := range []struct{ name, token, want string }{
		{"marker token", "t mk_ab", "t mk_[REDACTED:mk]*completed ok\n"},
		{"mask token", "t ghp_ab", "t ghp_[REDACTED:gh] ok\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			w := NewWriter(&out, r)
			writeAll(t, w, tt.token)
			if err := w.Flush(); err != nil {
				t.Fatal(err)
			}
			writeAll(t, w, "*completed ok\n")
			if got := out.String(); got != tt.want {
				t.Errorf("output = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRedactingWriterMarksAValueCutByAnOverflow(t *testing.T) {
	var out bytes.Buffer
	w := NewWriter(&out, New(NewRedaction().Add(NewRule(Prefix("ghp_"), Partial("gh")))))
	// The token runs past what the writer holds, so a piece ends inside it.
	line := "a ghp_" + strings.Repeat("b", maxBuffered+1000) + " end\n"
	for i := 0; i < len(line); i += 1000 {
		if _, err := w.Write([]byte(line[i:min(i+1000, len(line))])); err != nil {
			t.Fatal(err)
		}
	}
	if got, want := out.String(), "a ghp_[REDACTED:gh] end\n"; got != want {
		t.Errorf("output = %.80q, want %q", got, want)
	}
}

func TestRedactingWriterMarksAPartialTextHeaderValueRunningToTheEndOfTheLine(t *testing.T) {
	var out bytes.Buffer
	w := NewWriter(&out, New(NewRedaction().Add(NewRule(Name("password"), Partial("pw")))))
	if _, err := w.Write([]byte("password: hunter2 user=alice path=/api/v1/things\n")); err != nil {
		t.Fatal(err)
	}
	if got, want := out.String(), "password: [REDACTED:pw]\n"; got != want {
		t.Errorf("output = %q, want %q", got, want)
	}
}

// patientRules are a path Rule and the Rules of every kind that reads text.
func patientRules() Redaction {
	return NewRedaction().Add(NewRule(Path("$*.patient.name"), Marker("name"))).
		Keys("password").Prefixes("ghp_").Pattern("ssn", regexp.MustCompile(`\d{3}-\d{2}-\d{4}`), nil)
}

func TestRedactingWriterAppliesPathRules(t *testing.T) {
	path := func(expr string, st Strategy) Redaction { return NewRedaction().Add(NewRule(Path(expr), st)) }
	mask := path("$.auth.cookie", Mask("m"))
	deep := func(n int) string {
		return `{"patient":{"name":"Ada"},"d":` + strings.Repeat("[", n-1) + strings.Repeat("]", n-1) + `}`
	}
	for _, tt := range []struct {
		name     string
		red      Redaction
		in, want string
	}{
		{"node", path("$.patient.name", Marker("name")), `{"patient": {"name":"Ada","age":36}}`, `{"patient": {"name":"[REDACTED:name]","age":36}}`},
		{"array line", path("$.name", Marker("name")), `[{"name":"Ada"},{"name":"Eve"}]`, `[{"name":"[REDACTED:name]"},{"name":"[REDACTED:name]"}]`},
		{"members only a handler's own output holds", path("$.time", Marker("t")), `{"time":"noon","level":"INFO"}`, `{"time":"[REDACTED:t]","level":"INFO"}`},
		{"redacted group collapses", path("$.patient", Marker("")), `{"patient":{"name":"[REDACTED]"}}`, `{"patient":"[REDACTED]"}`},
		{"root", path("$", Marker("all")), `{"a":1}`, `"[REDACTED:all]"`},
		{"path before name", mask.HTTP(), `{"auth":{"cookie":"c=1"},"cookie":["a",1]}`, `{"auth":{"cookie":"***"},"cookie":["[REDACTED:credential]","[REDACTED:credential]"]}`},
		{"name before path", NewRedaction().HTTP().With(mask), `{"auth":{"cookie":"c=1"}}`, `{"auth":{"cookie":"[REDACTED:credential]"}}`},
		{"other rules", patientRules(), `{"patient":{"name":"Ada"},"password":"p","n":"ghp_abc 123-45-6789"}`, `{"patient":{"name":"[REDACTED:name]"},"password":"[REDACTED]","n":"ghp_[REDACTED] [REDACTED:ssn]"}`},
		{"longer than the buffer in one write", path("$.patient.name", Marker("name")), `{"f":"` + filler(maxBuffered) + `","patient":{"name":"Ada"}}`, `{"f":"` + filler(maxBuffered) + `","patient":{"name":"[REDACTED:name]"}}`},
		{"deepest read", path("$.patient.name", Marker("name")), deep(maxJSONDepth), strings.Replace(deep(maxJSONDepth), "Ada", "[REDACTED:name]", 1)},
		{"too deep to judge", path("$.patient.name", Marker("name")), deep(maxJSONDepth + 1), `"[REDACTED]"`},
		{"array too deep to judge", path("$.name", Marker("name")), strings.Repeat("[", maxJSONDepth+1), `"[REDACTED]"`},
		{"text after the deepest document", path("$.name", Marker("name")), deep(maxJSONDepth) + " x", deep(maxJSONDepth) + " x"},
		{"cut-off document", patientRules(), `{"n":"ghp_abc"`, `{"n":"ghp_[REDACTED]"`},
		{"text", patientRules(), `patient.name=Ada ghp_abc`, `patient.name=Ada ghp_[REDACTED]`},
		{"text after a document", patientRules(), `{"patient":{}} ghp_abc`, `{"patient":{}} ghp_[REDACTED]`},
		{"blank", patientRules(), ` `, ` `},
	} {
		t.Run(tt.name, func(t *testing.T) {
			once := writeChunks(t, tt.red, tt.in+"\n")
			if once != tt.want+"\n" {
				t.Errorf("wrote %.300q, want %.300q", once, tt.want)
			}
			if twice := writeChunks(t, tt.red, once); twice != once {
				t.Errorf("redacted twice %.300q, once %.300q", twice, once)
			}
		})
	}
}

func TestRedactingWriterPathRulesOnAnOverBufferLine(t *testing.T) {
	const secrets = `"patient":{"name":"Ada"},"password":"hunter2","n":"ghp_abc 123-45-6789"`
	const redacted = `"patient":{"name":"Ada"},"password":"[REDACTED]","n":"ghp_[REDACTED] [REDACTED:ssn]"`
	head := `{` + secrets + `,"f":"` + filler(maxBuffered)
	got := writeChunks(t, patientRules(), head, `",`+secrets+"}\n", `{"patient":{"name":"Ada"}}`+"\n")
	want := `{` + redacted + `,"f":"` + filler(maxBuffered) + `",` + redacted + "}\n" +
		`{"patient":{"name":"[REDACTED:name]"}}` + "\n"
	if got != want {
		t.Errorf("wrote %q", strings.ReplaceAll(got, filler(maxBuffered), "..."))
	}
}

func TestRedactingWriterFlushAppliesPathRulesToAWholeDocument(t *testing.T) {
	const doc, want = `{"patient":{"name":"Ada"}}`, `{"patient":{"name":"[REDACTED:name]"}}`
	for name, end := range map[string]func(*Writer) error{"Flush": (*Writer).Flush, "Close": (*Writer).Close} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			w := NewWriter(&out, New(patientRules()))
			writeAll(t, w, doc)
			if err := end(w); err != nil {
				t.Fatal(err)
			}
			writeAll(t, w, " ghp_abc\n", doc+"\n")
			if got := out.String(); got != want+" ghp_[REDACTED]\n"+want+"\n" {
				t.Errorf("wrote %q", got)
			}
		})
	}
}
