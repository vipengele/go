package redaction

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestValueMatchesOfTwoStartingTogetherGoToTheEarlierRule(t *testing.T) {
	short, long := regexp.MustCompile(`foo`), regexp.MustCompile(`foobar`)
	tests := []struct {
		name     string
		red      Redaction
		text     string
		jsonLine string
	}{
		{"short first", NewRedaction().Pattern("short", short, nil).Pattern("long", long, nil),
			"a [REDACTED:short][REDACTED:long] b", `{"m":"a [REDACTED:short][REDACTED:long] b"}`},
		{"long first", NewRedaction().Pattern("long", long, nil).Pattern("short", short, nil),
			"a [REDACTED:long] b", `{"m":"a [REDACTED:long] b"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertLine(t, New(tt.red), "a foobar b", tt.text)
			assertLine(t, New(tt.red), `{"m":"a foobar b"}`, tt.jsonLine)
		})
	}
}

func TestValueMatchesAdjacentMatchesAreBothRedacted(t *testing.T) {
	r := New(NewRedaction().
		Pattern("a", regexp.MustCompile(`aa`), nil).
		Pattern("b", regexp.MustCompile(`bb`), nil))
	assertLine(t, r, "x aabb y", "x [REDACTED:a][REDACTED:b] y")
	assertLine(t, r, `{"m":"x aabb y"}`, `{"m":"x [REDACTED:a][REDACTED:b] y"}`)
}

func TestValueMatchesNumberOutsideAStringRunningToTheEdgesOfTheText(t *testing.T) {
	r := New(NewRedaction().Payment())
	// A piece of a JSON line may start and end inside a number, with no byte before or after it.
	const number = "4111111111111111123"
	got := r.matchValues(r.values, number, shapeJSON, jsonString{})
	want := []valueMatch{{start: 0, end: len(number), repl: `"[REDACTED:card]"`, found: true, quoted: true}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("matchValues(%q) = %v, want %v", number, got, want)
	}
}

func TestValueMatchesTouchingAMarkerAreNotOverlappingIt(t *testing.T) {
	r := New(NewRedaction().Identity())
	assertLine(t, r, "[REDACTED]alice@example.com", "[REDACTED][REDACTED:email]")
	assertLine(t, r, "alice@example.com[REDACTED]", "[REDACTED:email][REDACTED]")
}

func TestEscapeEnd(t *testing.T) {
	var none jsonString
	tests := []struct {
		name string
		s    string
		i    int
		at   jsonString
		end  int
		ok   bool
	}{
		{"plain text", "abc", 2, none, 0, false},
		{"byte after a simple escape", `a\nb`, 3, none, 0, false},
		{"escaped byte", `a\nb`, 2, none, 3, true},
		{"unicode escape digit", `a\u0041x`, 6, none, 7, true},
		{"unicode escape letter", `a\u0041x`, 3, none, 7, true},
		{"byte after a unicode escape", `a\u0041x`, 7, none, 0, false},
		{"escaped backslash then byte", `a\\nb`, 4, none, 0, false},
		{"byte after an escaped backslash and a backslash", `a\\\nb`, 4, none, 5, true},
		{"hex digits pending", "12abc", 1, jsonString{in: true, hex: 2}, 2, true},
		{"byte after the pending hex digits", "12abc", 2, jsonString{in: true, hex: 2}, 0, false},
		{"hex digits pending past the end", "1", 0, jsonString{in: true, hex: 3}, 1, true},
		{"escape opened before the text", "nabc", 0, jsonString{in: true, escaped: true}, 1, true},
		{"byte after the escape opened before the text", "nabc", 1, jsonString{in: true, escaped: true}, 0, false},
		{"unicode escape opened before the text", "u1234x", 4, jsonString{in: true, escaped: true}, 5, true},
		{"byte after the unicode escape opened before the text", "u1234x", 5, jsonString{in: true, escaped: true}, 0, false},
		{"backslash ending the text", `a\`, 2, none, 2, true},
		{"backslash escaped by one before the text", `\nabc`, 2, jsonString{in: true, escaped: true}, 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			end, ok := escapeEnd(tt.s, tt.i, tt.at)
			if end != tt.end || ok != tt.ok {
				t.Errorf("escapeEnd(%q, %d, %+v) = %d, %v, want %d, %v", tt.s, tt.i, tt.at, end, ok, tt.end, tt.ok)
			}
		})
	}
}

func TestRedactingWriterOverflowValueMatchStartingAtTheCut(t *testing.T) {
	t.Parallel()
	r := New(NewRedaction().Identity())
	cut := maxBuffered + 1 - overflowWindow
	const email = "alice@example.com"
	in := filler(cut) + email + filler(maxBuffered+1-cut-len(email))
	var out bytes.Buffer
	w := NewWriter(&out, r)
	writeAll(t, w, in)
	if got := out.Len(); got != cut {
		t.Fatalf("overflow flushed %d bytes, want %d", got, cut)
	}
	writeAll(t, w, "\n")
	if got, want := out.String(), r.line(in)+"\n"; got != want {
		t.Errorf("got suffix %q, want suffix %q", got[len(got)-100:], want[len(want)-100:])
	}
}

// TestRedactionRewritingRuleChainLongerThanTheSweepsIsMarkedWhole pins that a run of matches,
// each needing the marker of the one before, longer than the sweeps follow is marked whole, for a
// Strategy that rewrites text and for Marker: the marked line is stable, by Text, JSON, a Writer's
// whole line, a piece a Flush writes and the last piece of a line written in pieces.
func TestRedactionRewritingRuleChainLongerThanTheSweepsIsMarkedWhole(t *testing.T) {
	chain := Pattern(regexp.MustCompile(`\b[xyz]`), nil)
	const mk = "[REDACTED:n]"
	for name, st := range map[string]Strategy{"mask": Mask("n"), "partial": Partial("n"), "marker": Marker("n")} {
		t.Run(name, func(t *testing.T) {
			r := New(NewRedaction().Add(NewRule(chain, st)))
			for _, tt := range []struct{ in, want string }{
				{"xyz", mk + mk + mk},
				{"a xyz b", "a " + mk + mk + mk + " b"},
				{`{"m":"xyz"}`, `{"m":"` + mk + mk + mk + `"}`},
			} {
				once := r.Text(tt.in)
				if once != tt.want {
					t.Errorf("Text(%q) = %q, want %q", tt.in, once, tt.want)
				}
				if again := r.Text(once); again != once {
					t.Errorf("Text(%q) = %q, want it unchanged", once, again)
				}
				if strings.ContainsAny(strings.ReplaceAll(once, mk, ""), "xyz") {
					t.Errorf("Text(%q) = %q, leaves a match unredacted", tt.in, once)
				}
				var out bytes.Buffer
				writeAll(t, NewWriter(&out, r), tt.in+"\n")
				if got := out.String(); got != tt.want+"\n" {
					t.Errorf("Writer wrote %q, want %q", got, tt.want+"\n")
				}
				out.Reset()
				w := NewWriter(&out, r)
				writeAll(t, w, tt.in)
				if err := w.Flush(); err != nil {
					t.Fatal(err)
				}
				writeAll(t, w, "\n")
				if got := out.String(); got != tt.want+"\n" {
					t.Errorf("Writer wrote %q flushed, want %q", got, tt.want+"\n")
				}
				out.Reset()
				w = NewWriter(&out, r)
				writeAll(t, w, "> ")
				if err := w.Flush(); err != nil {
					t.Fatal(err)
				}
				writeAll(t, w, tt.in+"\n")
				if got := out.String(); got != "> "+tt.want+"\n" {
					t.Errorf("Writer wrote %q as the last piece, want %q", got, "> "+tt.want+"\n")
				}
			}
		})
	}
}

// TestRedactionMarkingPassFollowsALongChain pins that one pass in modeMark or modePiece marks a run
// of matches far longer than the sweeps follow, each needing the marker of the one before, so a
// line costs that pass and the one that checks it.
func TestRedactionMarkingPassFollowsALongChain(t *testing.T) {
	r := New(NewRedaction().Add(NewRule(Pattern(regexp.MustCompile(`\b[xyz]`), nil), Mask("n"))))
	in := "a " + strings.Repeat("xyz", 100) + " b"
	want := "a " + strings.Repeat("[REDACTED:n]", 300) + " b"
	for _, md := range []mode{modeMark, modePiece} {
		if got := r.redact(in, shapeText, jsonString{}, md); got != want {
			t.Errorf("redact in mode %d = %.80q, want %.80q", md, got, want)
		}
	}
}

// BenchmarkRedactionLongChain measures a 64 KiB run of matches, each needing the marker of the one
// before, as one complete line through Text and through a Writer's Write.
func BenchmarkRedactionLongChain(b *testing.B) {
	r := New(NewRedaction().Add(NewRule(Pattern(regexp.MustCompile(`\b[xyz]`), nil), Mask("n"))))
	line := strings.Repeat("xyz", (64<<10)/3)
	b.Run("Text", func(b *testing.B) {
		for b.Loop() {
			r.Text(line)
		}
	})
	b.Run("Writer", func(b *testing.B) {
		w := NewWriter(io.Discard, r)
		p := []byte(line + "\n")
		for b.Loop() {
			if _, err := w.Write(p); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func TestRedactionCardRunEdges(t *testing.T) {
	r := New(NewRedaction().Payment().Identity())
	tests := []struct{ name, in, want string }{
		{"19 digits", "ref 2222222222242222222", "ref [REDACTED:card]"},
		{"cards around a dash and a bracket",
			"ref 796154084354771507102 pay 11 40128888888818-3740-3100053782822-222230031220032222]",
			"ref 796154084354771507102 pay 11 [REDACTED:card]8-[REDACTED:card]]"},
		{"card cut inside a group beside a group", "x 222222224222222222 789015073", "x [REDACTED:card]22222 789015073"},
		{"card then a group", "3-053566002020360 0195557834391826", "[REDACTED:card] 0195557834391826"},
		{"run of 13 digits with no card", "0051051051051  5", "0051051051051  5"},
		{"card in a longer run", "ref 11111111-411111111111111141 166177 1111111]", "ref 11111111-[REDACTED:card]]"},
		{"digits before a card", "ref 23003122003222", "ref 2[REDACTED:card]"},
		{"run of 15 digits before a letter", "ref 378363002627291 77a", "ref 378363002627291 77a"},
		{"card then a group then a comma", "ref 401288888888188140 1111111111111,", "ref [REDACTED:card]40 1111111111111,"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) { assertLine(t, r, tt.in, tt.want) })
	}
}

func TestFindCardsRunEnd(t *testing.T) {
	in := "0051051051051  5"
	m := cardPattern.FindStringIndex(in)
	if m == nil {
		t.Fatalf("cardPattern does not match %q", in)
	}
	if spans, end := findCards(in, m[0], m[1]); len(spans) != 0 || end != m[1] {
		t.Errorf("findCards(%q) = %v, %d, want no spans and the end %d of the match", in, spans, end, m[1])
	}
}

func TestDigits(t *testing.T) {
	if got := digits("a0-1 2z3456789!"); got != "0123456789" {
		t.Errorf("digits = %q, want all ten digits", got)
	}
	if got := digits("/:"); got != "" {
		t.Errorf("digits(%q) = %q, want none", "/:", got)
	}
}

func TestByteClasses(t *testing.T) {
	for _, c := range "AMZamz" {
		if !isLetter(byte(c)) || !isWordByte(byte(c)) {
			t.Errorf("%q is a letter and a word byte", c)
		}
	}
	for _, c := range "@[`{ 09/:-" {
		if isLetter(byte(c)) {
			t.Errorf("%q is not a letter", c)
		}
	}
	for _, c := range "@[`{ /:-" {
		if isWordByte(byte(c)) {
			t.Errorf("%q is not a word byte", c)
		}
	}
	for _, c := range "09_" {
		if !isWordByte(byte(c)) {
			t.Errorf("%q is a word byte", c)
		}
	}
}

func TestCardIssuer(t *testing.T) {
	for _, p4 := range []int{
		4000, 4999, 5100, 5599, 2221, 2720, 3400, 3499, 3700, 3799, 6011, 6500, 6599, 6440, 6499,
		6200, 6299, 3528, 3589, 3600, 3699, 3800, 3899, 3000, 3059,
	} {
		if !cardIssuer(p4) {
			t.Errorf("cardIssuer(%d) = false", p4)
		}
	}
	for _, p4 := range []int{
		1000, 3999, 5099, 5600, 2220, 2721, 3300, 3500, 3527, 3590, 3900, 3060, 3399, 6010, 6012,
		6439, 6600, 6100, 6300, 7000, 0,
	} {
		if cardIssuer(p4) {
			t.Errorf("cardIssuer(%d) = true", p4)
		}
	}
}

// ibanOfLength returns a valid IBAN of n characters: "XX", its check digits and n-4 digits.
func ibanOfLength(n int) string {
	bban := strings.Repeat("1", n-4)
	rem := 0
	for _, c := range bban + "XX00" {
		if c == 'X' {
			rem = (rem*100 + 33) % 97
		} else {
			rem = (rem*10 + int(c-'0')) % 97
		}
	}
	return fmt.Sprintf("XX%02d%s", 98-rem, bban)
}

func TestValidIBANLengthBounds(t *testing.T) {
	for n, want := range map[int]bool{14: false, 15: true, 34: true, 35: false} {
		if got := validIBAN(ibanOfLength(n)); got != want {
			t.Errorf("validIBAN of %d characters = %v, want %v", n, got, want)
		}
	}
}

func TestValidCardLengthBounds(t *testing.T) {
	for _, c := range []struct {
		card string
		want bool
	}{
		{"4222222222222", true},
		{"2222222222242222222", true},
		{"411111111111", false},
		{"41111111111111111111", false},
	} {
		if got := validCard(c.card); got != c.want {
			t.Errorf("validCard(%q) = %v, want %v", c.card, got, c.want)
		}
	}
}

func TestWidenLeft(t *testing.T) {
	tests := []struct {
		name string
		s    string
		lo   int
		e    int
		want int
	}{
		{"card cut off at the end of the text", "4111111111111111", 0, 16, 0},
		{"card before a letter", "4111111111111111 x", 0, 16, 0},
		{"edge after a separator", "4111111111111111 55", 0, 17, 17},
		{"card inside 19 digits", "9994111111111111111", 0, 19, 3},
		{"no card inside 20 digits", "99994111111111111111", 0, 20, 20},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := widenLeft(tt.s, tt.lo, tt.e); got != tt.want {
				t.Errorf("widenLeft(%q, %d, %d) = %d, want %d", tt.s, tt.lo, tt.e, got, tt.want)
			}
		})
	}
}

func TestWidenRight(t *testing.T) {
	tests := []struct {
		name string
		s    string
		e    int
		want int
	}{
		{"card inside 18 digits", "411111111111111199", 0, 16},
		{"card inside 18 digits after a prefix", "aaaaa411111111111111199", 5, 21},
		{"card inside 19 digits", "aaaaa4111111111111111999", 5, 21},
		{"no card inside 20 digits", "aaaaa41111111111111111999", 5, 5},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := widenRight(tt.s, tt.e, len(tt.s)); got != tt.want {
				t.Errorf("widenRight(%q, %d, %d) = %d, want %d", tt.s, tt.e, len(tt.s), got, tt.want)
			}
		})
	}
}

func TestDigitRun(t *testing.T) {
	tests := []struct {
		name       string
		s          string
		start, end int
		wantStart  int
		wantEnd    int
	}{
		{"one digit before the match", "3-4111111111111111", 2, 18, 0, 18},
		{"group after the match", "4111111111111111 5", 0, 16, 0, 18},
		{"digit after the match", "4111111111111111 5x", 0, 16, 0, 16},
		{"digit before a word", "x3-4111111111111111", 3, 19, 3, 19},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if a, b := digitRun(tt.s, tt.start, tt.end); a != tt.wantStart || b != tt.wantEnd {
				t.Errorf("digitRun(%q, %d, %d) = %d, %d, want %d, %d", tt.s, tt.start, tt.end, a, b, tt.wantStart, tt.wantEnd)
			}
		})
	}
}

func TestRedactionJSONNumberAndEscapeEdges(t *testing.T) {
	card := New(NewRedaction().Payment())
	assertLine(t, card, `{"n":1234111111111111111}`, `{"n":"[REDACTED:card]"}`)
	assertLine(t, card, "card 4111 1111 1111 1111 123a", "card [REDACTED:card] 123a")
	assertLine(t, card, "ref 48940155153274458 41111 6820134331579023065-7434355134934539 pay",
		"ref [REDACTED:card]-7434355134934539 pay")

	// A match inside a number that the card match widened over is dropped.
	overlap := New(NewRedaction().Payment().Pattern("x", regexp.MustCompile(`123`), nil))
	assertLine(t, overlap, `{"n":4111111111111111123}`, `{"n":"[REDACTED:card]"}`)

	// A match that starts at the byte an escape names, and holds that byte, is dropped when the
	// text after the escape does not match alone.
	tag := New(NewRedaction().Pattern("tag", regexp.MustCompile(`n\d{3}`), nil))
	if got, in := tag.lineAs(`{"msg":"a\n123"}`, shapeJSON), `{"msg":"a\n123"}`; got != in {
		t.Errorf("lineAs(%q) = %q, want it unchanged", in, got)
	}
}

func TestWholeNumber(t *testing.T) {
	tests := []struct {
		s          string
		start, end int
		want       bool
	}{
		{"[1 2]", 1, 4, false},
		{"[12]", 1, 3, true},
		{"[12 x]", 1, 3, false},
		{"a12", 1, 3, false},
	}
	for _, tt := range tests {
		if got := wholeNumber(tt.s, tt.start, tt.end); got != tt.want {
			t.Errorf("wholeNumber(%q, %d, %d) = %v, want %v", tt.s, tt.start, tt.end, got, tt.want)
		}
	}
}

// escapeEnd returns what an [escapeCursor] that has examined nothing returns for s[i].
func escapeEnd(s string, i int, at jsonString) (int, bool) {
	return new(escapeCursor).end(s, i, at)
}

// TestEscapeCursorAgreesWithAFreshOne pins that what a cursor remembers of the offsets before changes
// no result, whether it is asked for every offset or skips some.
func TestEscapeCursorAgreesWithAFreshOne(t *testing.T) {
	odd, even := strings.Repeat(`\`, 41), strings.Repeat(`\`, 40)
	for _, s := range []string{
		odd, even, odd + "nab", even + "nab", odd + "u0041b", even + "u0041b",
		"a" + odd + "n" + even + "u0041" + odd + "u0041" + even + "b" + `\\` + "c",
		"u0041" + odd + "nabcdefgh" + even + "x",
	} {
		for _, at := range []jsonString{{}, {in: true}, {in: true, escaped: true}, {in: true, hex: 3}} {
			for step := 1; step <= 7; step++ {
				var c escapeCursor
				for i := 0; i < len(s); i += step {
					end, ok := c.end(s, i, at)
					if wantEnd, want := escapeEnd(s, i, at); end != wantEnd || ok != want {
						t.Fatalf("end(%q, %d, %+v) in steps of %d = %d, %v, want %d, %v", s, i, at, step, end, ok, wantEnd, want)
					}
				}
			}
		}
	}
}

// TestMatchValuesOfEachBackslashOfALongRun pins that a pattern matching every backslash of a long run
// in JSON text matches none of them, and matches the text after the run from the end of its last
// escape.
func TestMatchValuesOfEachBackslashOfALongRun(t *testing.T) {
	r := New(NewRedaction())
	rules := []valueRule{{re: regexp.MustCompile(`\\|n?\d{4}`), tag: "p"}}
	for _, tt := range []struct{ run, start int }{
		{20000, 20000}, // n1234 follows a run of whole escapes
		{20001, 20002}, // the last backslash escapes the n
	} {
		s := strings.Repeat(`\`, tt.run) + "n1234"
		got := r.matchValues(rules, s, shapeJSON, jsonString{in: true})
		if len(got) != 1 || got[0].start != tt.start || got[0].end != len(s) {
			t.Errorf("run of %d: matches = %+v, want one of [%d, %d)", tt.run, got, tt.start, len(s))
		}
	}
}

func TestEscapeEndStopsAtTheEscape(t *testing.T) {
	if end, ok := escapeEnd(`\nab`, 1, jsonString{}); !ok || end != 2 {
		t.Errorf("escapeEnd inside the escape = %d, %v, want 2, true", end, ok)
	}
	if end, ok := escapeEnd(`\nab`, 3, jsonString{}); ok {
		t.Errorf("escapeEnd past the escape = %d, true, want false", end)
	}
}

func TestCloseSpansMergesASpanWidenedLeftIntoThePreviousOne(t *testing.T) {
	got := closeSpans("49734233509401973 6116382984149825561", 0, 37, [][2]int{{0, 4}, {35, 36}})
	if want := [][2]int{{0, 36}}; !slices.Equal(got, want) {
		t.Errorf("closeSpans = %v, want %v", got, want)
	}
}

func TestPatternMatchInsideUnicodeEscapeIsLeftAlone(t *testing.T) {
	r := New(NewRedaction().Pattern("digit", regexp.MustCompile(`\d`), nil))
	in := `{"m":"a\u0041b"}`
	if got := r.line(in); got != in {
		t.Errorf("line(%q) = %q, want it unchanged", in, got)
	}
	// The escape of a digit decodes to the digit, which the pattern matches.
	in = `{"m":"a\u0031b"}`
	if got, want := r.line(in), `{"m":"[REDACTED:digit]"}`; got != want {
		t.Errorf("line(%q) = %q, want %q", in, got, want)
	}
}

func fragmentChain(n int) string {
	return "x " + strings.Repeat("tok_a[REDACTED]", n) + " y"
}

func TestPrefixChainOfAdjacentFragmentsRedactsEveryFragment(t *testing.T) {
	r := New(NewRedaction().Prefixes("tok_"))
	for _, n := range []int{1, 2, 50, 2000} {
		want := "x tok_" + strings.Repeat("[REDACTED]", 2*n) + " y"
		if got := r.line(fragmentChain(n)); got != want {
			t.Errorf("line(chain of %d) = %.80q, want %.80q", n, got, want)
		}
	}
}

func BenchmarkPrefixChainOfAdjacentFragments(b *testing.B) {
	r := New(NewRedaction().Prefixes("tok_"))
	for _, n := range []int{1000, 4000} {
		in := fragmentChain(n)
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			for range b.N {
				r.line(in)
			}
		})
	}
}

// TestRedactorEscapedJSONKeyName pins that a JSON key whose name a decoder reads as a key r
// redacts, written with escapes, has its value redacted like the key written plainly, and that a
// name whose escapes do not decode leaves the line as it is.
func TestRedactorEscapedJSONKeyName(t *testing.T) {
	r := New(NewRedaction().HTTP().Keys("X-Api-Key"))
	tests := []struct{ in, want string }{
		{`{"Coo\u006bie":"sessionvalue"}`, `{"Coo\u006bie":"[REDACTED:credential]"}`},
		{`{"\u0041uthorization":"Bearer abc123"}`, `{"\u0041uthorization":"[REDACTED:credential]"}`},
		{`{"a":"b\\","Coo\u006Bie" : "s\"v","n":1}`, `{"a":"b\\","Coo\u006Bie" : "[REDACTED:credential]","n":1}`},
		{`{"X-Api-\u004bey":["k1",{"k":"k2"}],"n":1}`, `{"X-Api-\u004bey":"[REDACTED]","n":1}`},
		{`{"h":{"Set\u002dCookie":12345}}`, `{"h":{"Set\u002dCookie":"[REDACTED:credential]"}}`},
		{`{"Coo\u006bie":""}`, `{"Coo\u006bie":"[REDACTED:credential]"}`},
	}
	for _, tt := range tests {
		assertLine(t, r, tt.in, tt.want)
		if got := r.JSON(tt.in); got != tt.want {
			t.Errorf("JSON(%q) = %q, want %q", tt.in, got, tt.want)
		}
		if got := r.Text(tt.in); got != tt.want {
			t.Errorf("Text(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
	for _, in := range []string{
		`{"Coo\x6bie":"sessionvalue"}`,
		`{"Coo\u006"`,
		`{"Coo\u006bie`,
		`{"Coo\u006bie":`,
		`{"a\nCookie\\":"v"}`,
		`{"x\u0041":"v","msg":"Coo\u006bie\": v"}`,
	} {
		if got := r.JSON(in); got != in {
			t.Errorf("JSON(%q) = %q, want it unchanged", in, got)
		}
		if got := r.Text(in); got != in {
			t.Errorf("Text(%q) = %q, want it unchanged", in, got)
		}
	}
}

// TestRedactorEscapedJSONKeyNextToPlainKey pins the keys found when a key whose name holds an
// escape and a key written plainly follow each other in either order, including a plain key whose
// opening quote closes the string before it or follows a run of backslashes, which opens it only
// when the run is even.
func TestRedactorEscapedJSONKeyNextToPlainKey(t *testing.T) {
	r := New(NewRedaction().HTTP())
	tests := []struct{ in, want string }{
		{`{"\u0061":1,"Cookie":12}`, `{"\u0061":1,"Cookie":"[REDACTED:credential]"}`},
		{`{"Cookie":12,"\u0061":1}`, `{"Cookie":"[REDACTED:credential]","\u0061":1}`},
		{`{"Coo\u006bie":1,"Authorization":[2]}`,
			`{"Coo\u006bie":"[REDACTED:credential]","Authorization":"[REDACTED:credential]"}`},
		{`{"Authorization":[2],"Coo\u006bie":1}`,
			`{"Authorization":"[REDACTED:credential]","Coo\u006bie":"[REDACTED:credential]"}`},
		{`{"Cookie":"v","\u0061":1,"Authorization":"Bearer t"}`,
			`{"Cookie":"[REDACTED:credential]","\u0061":1,"Authorization":"[REDACTED:credential]"}`},
		{`{"\u0061":"Cookie":12}`, `{"\u0061":"Cookie":"[REDACTED:credential]"}`},
		{`{"\u0061":"x\\"Cookie":12}`, `{"\u0061":"x\\"Cookie":"[REDACTED:credential]"}`},
		{`{"\u0061":"x\\\"Cookie":12}`, `{"\u0061":"x\\\"Cookie":12}`},
		{`{"\u0061":\\"Cookie":12}`, `{"\u0061":\\"Cookie":"[REDACTED:credential]"}`},
		{`{"\u0061":\"Cookie":12}`, `{"\u0061":\"Cookie":12}`},
		{`{"\u0061":[1]\\"Cookie":12}`, `{"\u0061":[1]\\"Cookie":"[REDACTED:credential]"}`},
		{`{"Cookie":12,\\"\u0061":1}`, `{"Cookie":"[REDACTED:credential]",\\"\u0061":1}`},
	}
	for _, tt := range tests {
		if got := r.JSON(tt.in); got != tt.want {
			t.Errorf("JSON(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

// BenchmarkEscapedJSONKeys measures a line of many keys whose names hold an escape and no key r
// redacts, whose cost grows linearly with the length of the line.
func BenchmarkEscapedJSONKeys(b *testing.B) {
	r := New(NewRedaction().HTTP())
	for _, size := range []int{64 << 10, 128 << 10} {
		line := "{" + strings.Repeat(`"\u0061":1,`, size/11) + `"n":1}`
		b.Run(fmt.Sprintf("%dKiB", size>>10), func(b *testing.B) {
			for range b.N {
				r.JSON(line)
			}
		})
	}
}

// TestRedactorEscapedJSONKeyNameEveryValueType pins that a member whose name holds a backslash
// has its value redacted whatever its type, as one whose name holds none does: when the name
// decodes to a key, and when it matches a key as written, a name both the escaped-key search and
// jsonKey find at the same quote.
func TestRedactorEscapedJSONKeyNameEveryValueType(t *testing.T) {
	keys := New(NewRedaction().Keys(`a\b`, "password"))
	http := New(NewRedaction().HTTP())
	names := []struct {
		r    *Redactor
		name string
		repl string
	}{
		{keys, `password`, `"[REDACTED]"`},
		{keys, `a\b`, `"[REDACTED]"`},
		{keys, `a\\b`, `"[REDACTED]"`},
		{keys, `\u0070assword`, `"[REDACTED]"`},
		{keys, `\u0070a\u0073sword`, `"[REDACTED]"`},
		{http, `Cookie`, `"[REDACTED:credential]"`},
		{http, `Coo\u006bie`, `"[REDACTED:credential]"`},
		{http, `\u0041uthorization`, `"[REDACTED:credential]"`},
	}
	values := []string{`"v"`, `"v\"w"`, `""`, `1`, `-1.5e3`, `true`, `false`, `null`, `{"x":[1,"y"]}`, `[1,"y"]`, `[]`, `{}`}
	for _, n := range names {
		for _, v := range values {
			in := `{"` + n.name + `":` + v + `,"n":1}`
			want := `{"` + n.name + `":` + n.repl + `,"n":1}`
			if got := n.r.Text(in); got != want {
				t.Errorf("Text(%s) = %s, want %s", in, got, want)
			}
		}
	}
}

// TestRedactorEscapedJSONKeyNameAtTheEdgesOfTheText pins where the opening quote of a key whose
// name holds an escape is found in JSON text that need not start with "{", such as a piece of a
// line: at the start of the text, after an even run of backslashes that starts the text, and after
// a string whose content a backslash before a line break ends; a quote after an odd run is escaped
// and opens no key. The value of such a key whose content a backslash before a line break ends is
// redacted up to that backslash, and the bytes after the line break are left as they are.
func TestRedactorEscapedJSONKeyNameAtTheEdgesOfTheText(t *testing.T) {
	r := New(NewRedaction().HTTP())
	tests := []struct{ name, in, want string }{
		{"quote at the start", `"Coo\u006bie":[1,2]`, `"Coo\u006bie":"[REDACTED:credential]"`},
		{"even run of backslashes at the start", `\\"Coo\u006bie":[1,2]`, `\\"Coo\u006bie":"[REDACTED:credential]"`},
		{"odd run of backslashes", `x\"Coo\u006bie":[1,2]`, `x\"Coo\u006bie":[1,2]`},
		{"after an empty string a backslash ends", "\"\\\n\"Coo\\u006bie\":[1,2]",
			"\"\\\n\"Coo\\u006bie\":\"[REDACTED:credential]\""},
		{"value a backslash before a line break ends", "\"Coo\\u006bie\":\"abc\\\nx\"",
			"\"Coo\\u006bie\":\"[REDACTED:credential]\\\nx\""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			done := make(chan string, 1)
			go func() { done <- r.JSON(tt.in) }()
			select {
			case got := <-done:
				if got != tt.want {
					t.Errorf("JSON(%q) = %q, want %q", tt.in, got, tt.want)
				}
			case <-time.After(30 * time.Second):
				t.Fatalf("JSON(%q) did not return", tt.in)
			}
		})
	}
}

// TestValueMatchesOfSeveralPatterns pins how matchValues keeps the matches of several patterns at
// once: of two that start together the longer, and in a JSON line a match inside a whole number
// that a finder's span outside a string is widened to is dropped.
func TestValueMatchesOfSeveralPatterns(t *testing.T) {
	r := New(NewRedaction().Pattern("short", regexp.MustCompile(`foo`), nil).
		Pattern("long", regexp.MustCompile(`foobar`), nil))
	got := r.matchValues(r.values, "a foobar b", shapeText, jsonString{})
	want := []valueMatch{{start: 2, end: 8, repl: "[REDACTED:long]"}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("matchValues = %v, want %v", got, want)
	}

	r = New(NewRedaction().Payment().Pattern("n", regexp.MustCompile(`123`), nil))
	const number = "4111111111111111123"
	got = r.matchValues(r.values, number, shapeJSON, jsonString{})
	want = []valueMatch{{start: 0, end: len(number), repl: `"[REDACTED:card]"`, found: true, quoted: true}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("matchValues(%q) = %v, want %v", number, got, want)
	}
}

// A rewriting prefix Rule's token continues across marker-shaped text over the characters its own
// output holds, "*" among them, so no byte of the token after the marker is written.
func TestStarredTokenContinuesAcrossAMarker(t *testing.T) {
	r := New(NewRedaction().Add(NewRule(Prefix("ghp_"), Partial("gh"))))
	const in, want = "x ghp_abc[REDACTED]*rest y", "x ghp_[REDACTED:gh][REDACTED][REDACTED:gh] y"
	if got := r.Text(in); got != want {
		t.Errorf("Text(%q) = %q, want %q", in, got, want)
	}
	if got := r.Text(want); got != want {
		t.Errorf("Text(%q) = %q, want it unchanged", want, got)
	}
}

// A rewriting Strategy is never applied to a JSON property name: a match inside one takes the
// Rule's marker, so it never becomes a real key the object holds, while a match inside a string
// value is still rewritten.
func TestRewritingRuleMatchInAJSONPropertyNameTakesTheMarker(t *testing.T) {
	pattern := Pattern(regexp.MustCompile(`abcdefghij`), nil)
	for _, st := range []Strategy{Mask("field"), Partial("field")} {
		r := New(NewRedaction().Add(NewRule(pattern, st)))
		got := r.Text(`{"abcdefghij":1,"ab*******j":2}`)
		var fields map[string]any
		if err := json.Unmarshal([]byte(got), &fields); err != nil {
			t.Fatalf("Text gave %q, not JSON: %v", got, err)
		}
		if len(fields) != 2 {
			t.Errorf("Text gave %q, %d distinct property names, want 2", got, len(fields))
		}
		if want := `{"[REDACTED:field]":1,"ab*******j":2}`; got != want {
			t.Errorf("Text = %q, want %q", got, want)
		}
		if twice := r.Text(got); twice != got {
			t.Errorf("Text(%q) = %q, want it unchanged", got, twice)
		}
		value, _ := st.apply("abcdefghij")
		if got, want := r.Text(`{"k":"abcdefghij"}`), `{"k":"`+value+`"}`; got != want {
			t.Errorf("Text = %q, want %q", got, want)
		}
	}
}

func TestRewritingPrefixRuleTokenInAJSONPropertyNameTakesTheMarker(t *testing.T) {
	r := New(NewRedaction().Add(NewRule(Prefix("ghp_"), Partial("gh"))))
	const in = `{"ghp_abcdefghij" :1,"k":"ghp_abcdefghij"}`
	const want = `{"ghp_[REDACTED:gh]" :1,"k":"ghp_ab*******j"}`
	if got := r.Text(in); got != want {
		t.Errorf("Text(%q) = %q, want %q", in, got, want)
	}
	if got := r.Text(want); got != want {
		t.Errorf("Text(%q) = %q, want it unchanged", want, got)
	}
}

// A pattern whose source ends inside a \Q quote builds a Redactor, its follower written from the
// parsed pattern rather than from the source, and its match is still redacted.
func TestPatternEndingInsideAQuoteBuildsARedactor(t *testing.T) {
	r := New(NewRedaction().Add(NewRule(Pattern(regexp.MustCompile(`\b\Qfoo`), nil), Marker("q"))))
	if got, want := r.Text("a foo b"), "a [REDACTED:q] b"; got != want {
		t.Errorf("Text = %q, want %q", got, want)
	}
}

// A name holding a match only its raw form shows, a pattern needing a tab that quoting escapes,
// fails closed to the marker even when another Rule rewrites part of that match in the JSON pass,
// so no part of the match, the label included, is returned.
func TestNameMatchQuotingHidesAndAnotherRuleRewritesFailsClosed(t *testing.T) {
	r := New(NewRedaction().Prefixes("ghp_").Pattern("pair", regexp.MustCompile(`label\tghp_[a-z]+`), nil))
	const in = "label\tghp_abcdefghij"
	got := r.Name(in)
	if got != marker("") {
		t.Errorf("Name(%q) = %q, want %q", in, got, marker(""))
	}
	if strings.Contains(got, "label") {
		t.Errorf("Name(%q) = %q, holds the label", in, got)
	}
}

// A pattern anchored to the whole name cannot match inside the line the JSON pass reads, so when
// another Rule rewrites part of the name there, the name fails closed to the marker rather than
// keeping the rest of the anchored match.
func TestNameAnchoredWholeNamePatternFailsClosed(t *testing.T) {
	tests := []struct {
		name string
		red  Redaction
		in   string
		kept string
	}{
		{
			name: "identity number inside an anchored pattern",
			red:  NewRedaction().Identity().Pattern("acct", regexp.MustCompile(`^AB12CD34EF56-\d{3}-\d{2}-\d{4}$`), nil),
			in:   "AB12CD34EF56-234-56-7890",
			kept: "AB12CD34EF56",
		},
		{
			name: "prefix token inside an anchored pattern",
			red:  NewRedaction().Prefixes("ghp_").Pattern("pair", regexp.MustCompile(`^private-label ghp_[a-z]+$`), nil),
			in:   "private-label ghp_abcdefghij",
			kept: "private-label",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := New(tt.red)
			got := r.Name(tt.in)
			if got != marker("") {
				t.Errorf("Name(%q) = %q, want %q", tt.in, got, marker(""))
			}
			if strings.Contains(got, tt.kept) {
				t.Errorf("Name(%q) = %q, holds %q", tt.in, got, tt.kept)
			}
		})
	}
}

// An escape before a match hides it from a pattern read over the escaped text, as the "n" of "\n"
// is a word character a \b does not separate from the digits; the string a decoder restores holds
// the match, so the whole string takes the marker, as a property name, as a value and as the whole
// text.
func TestJSONRedactsAMatchAnEscapeHides(t *testing.T) {
	r := New(NewRedaction().Identity())
	for _, in := range []string{`"\n123-45-6789"`, `{"\n123-45-6789":1}`, `{"k":"\n123-45-6789"}`, `{"k":"a\tb \u0031 \n123-45-6789"}`} {
		got := r.JSON(in)
		for _, part := range []string{"123", "45", "6789"} {
			if strings.Contains(got, part) {
				t.Errorf("JSON(%s) = %s, holds %q", in, got, part)
			}
		}
		if !json.Valid([]byte(got)) {
			t.Errorf("JSON(%s) = %s, not valid JSON", in, got)
		}
		if again := r.JSON(got); again != got {
			t.Errorf("JSON(%s) = %s, redacted again = %s", in, got, again)
		}
	}
	if in := `{"k":"\nplain"}`; r.JSON(in) != in {
		t.Errorf("JSON(%s) = %s, want it unchanged", in, r.JSON(in))
	}
}

// A string whose escapes do not decode is left as it is, while a string beside it whose decoded
// content a value pattern matches takes the marker, and a string with no escape, or with one but
// no match, is written as it is.
func TestJSONLeavesAStringWhoseEscapesDoNotDecode(t *testing.T) {
	r := New(NewRedaction().Payment())
	in := `{"a":"\q","b":"\n4111111111111111","c":"plain","d":"x\ny"}`
	want := `{"a":"\q","b":"[REDACTED:card]","c":"plain","d":"x\ny"}`
	if got := r.JSON(in); got != want {
		t.Errorf("JSON(%s) = %s, want %s", in, got, want)
	}
}

// The value of a key whose name holds an escape is rewritten by the key's Strategy when it is a whole
// string, and takes the key's marker when the string runs to the end of the text or its escapes do
// not decode.
func TestRewritingKeyWithAnEscapedNameRewritesOnlyAWholeString(t *testing.T) {
	r := New(NewRedaction().Add(NewRule(Name("password"), Mask("pw"))))
	for _, tt := range []struct{ in, want string }{
		{`{"pass\u0077ord":"abcdefgh"}`, `{"pass\u0077ord":"********"}`},
		{`{"pass\u0077ord":"abcdefgh`, `{"pass\u0077ord":"[REDACTED:pw]`},
		{`{"pass\u0077ord":"ab\qcdefgh"}`, `{"pass\u0077ord":"[REDACTED:pw]"}`},
	} {
		if got := r.JSON(tt.in); got != tt.want {
			t.Errorf("JSON(%s) = %s, want %s", tt.in, got, tt.want)
		}
	}
}

// A prefixed token outside every JSON string is not inside a property name, so a rewriting Strategy
// rewrites it.
func TestRewritingPrefixRuleTokenOutsideAJSONStringIsRewritten(t *testing.T) {
	r := New(NewRedaction().Add(NewRule(Prefix("ghp_"), Partial("gh"))))
	if got, want := r.JSON(`[ghp_abcdefghij]`), `[ghp_ab*******j]`; got != want {
		t.Errorf("JSON = %q, want %q", got, want)
	}
}

// jsonNames reads a position outside every string as neither in a string nor in a name, and one in
// a text that starts inside a string by the string it is in.
func TestJSONNamesRead(t *testing.T) {
	for _, tt := range []struct {
		s        string
		at       jsonString
		in, name bool
	}{
		{`x "ab":1`, jsonString{}, false, false},
		{`ab":1}`, jsonString{in: true}, true, true},
		{`ab",1]`, jsonString{in: true}, true, false},
	} {
		n := jsonNames{s: tt.s, state: tt.at}
		if in, name := n.read(0); in != tt.in || name != tt.name {
			t.Errorf("read(0) of %q = %v, %v, want %v, %v", tt.s, in, name, tt.in, tt.name)
		}
	}
}

// A chain of matches longer than the sweeps follow, of a pattern with no follower, is marked whole
// by the passes that redact the output again.
func TestRedactionChainOfAPatternWithNoFollowerIsMarkedWhole(t *testing.T) {
	r := New(NewRedaction().Add(NewRule(Pattern(regexp.MustCompile(`\b[xyz"]`), nil), Marker("n"))))
	if r.content[0].follow != nil {
		t.Fatalf("pattern has a follower, want none")
	}
	const mk = "[REDACTED:n]"
	if got, want := r.Text("a xyz b"), "a "+mk+mk+mk+" b"; got != want {
		t.Errorf("Text = %q, want %q", got, want)
	}
}

// followAt returns the match of the first Rule whose follower matches and whose pattern finds that
// match, with the index of that Rule, and no match when the pattern's validator rejects what the
// follower matched.
func TestFollowAt(t *testing.T) {
	reject := NewRule(Pattern(regexp.MustCompile(`\b\d`), func(string) bool { return false }), Marker("r"))
	accept := NewRule(Pattern(regexp.MustCompile(`\b\d`), nil), Marker("a"))
	r := New(NewRedaction().Add(reject).Add(accept))
	if m, ok := r.followAt([]int{0}, "1 x", shapeText, jsonString{}); ok {
		t.Errorf("followAt(rejecting) = %+v, true, want no match", m)
	}
	m, ok := r.followAt([]int{0, 1}, "1 x", shapeText, jsonString{})
	if !ok || m.start != 0 || m.end != 1 || m.rule != 1 {
		t.Errorf("followAt = %+v, %v, want [0, 1) of Rule 1", m, ok)
	}
}

// An extent overlaps the bytes [start, end) when it shares a byte with them; one that ends at start
// or starts at end only touches them.
func TestOverlapsExtentCountsSharedBytesOnly(t *testing.T) {
	extents := [][]valueMatch{nil, {{start: 2, end: 4}, {start: 10, end: 14}}}
	for _, tt := range []struct {
		start, end int
		want       bool
	}{
		{4, 10, false},
		{0, 2, false},
		{14, 20, false},
		{3, 5, true},
		{9, 11, true},
		{13, 14, true},
		{11, 12, true},
	} {
		if got := overlapsExtent(extents, tt.start, tt.end); got != tt.want {
			t.Errorf("overlapsExtent([%d, %d)) = %v, want %v", tt.start, tt.end, got, tt.want)
		}
	}
}

// sweepPatterns reports convergence when a sweep claims nothing, and not when the last sweep it
// runs still claims spans: with the "x" of "xyz" claimed, the marker before "y" gives \b[xyz] a
// match, and one Rule runs one sweep.
func TestSweepPatternsReportsWhetherASweepClaimedNothing(t *testing.T) {
	r := New(NewRedaction().Add(NewRule(Pattern(regexp.MustCompile(`\b[xyz]`), nil), Marker("n"))))
	const mk = "[REDACTED:n]"
	for _, tt := range []struct {
		s    string
		want bool
	}{
		{"x b", true},
		{"xyz b", false},
	} {
		spans := []valueMatch{{start: 0, end: 1, repl: mk, marker: mk}}
		_, converged := r.sweepPatterns(tt.s, shapeText, jsonString{}, modeMark, spans, make([][]valueMatch, 1), make([]int, 1), 1)
		if converged != tt.want {
			t.Errorf("sweepPatterns(%q) converged = %v, want %v", tt.s, converged, tt.want)
		}
	}
}
