package redaction

import (
	"bytes"
	"regexp"
	"strings"
	"testing"
)

// writerText returns in written through a Writer of r as one line, its newline removed.
func writerText(t *testing.T, r *Redactor, in string) string {
	t.Helper()
	var buf bytes.Buffer
	w := NewWriter(&buf, r)
	if _, err := w.Write([]byte(in + "\n")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return strings.TrimSuffix(buf.String(), "\n")
}

// A credential written as the tag of a marker-shaped string in the input is still a credential:
// the prefix or pattern that recognises it redacts it, and redacting the output again changes
// nothing.
func TestTokenInsideAMarkerShapedInputIsRedacted(t *testing.T) {
	const secret = "ghp_abcdefghijklmnop"
	reds := map[string]struct {
		red  Redaction
		want string
	}{
		"prefix":  {NewRedaction().Prefixes("ghp_"), "[REDACTED:ghp_[REDACTED]]"},
		"pattern": {NewRedaction().Pattern("github", regexp.MustCompile(`ghp_[a-z]{16}`), nil), "[REDACTED:[REDACTED:github]]"},
	}
	inputs := []string{
		"error: [REDACTED:" + secret + "]",
		"[REDACTED:" + secret + "]",
		"x [REDACTED:" + secret + "] y",
		`{"msg":"[REDACTED:` + secret + `]"}`,
		"[" + secret + "]",
		"[REDACTED:" + secret + "] then " + secret,
	}
	for name, tc := range reds {
		r := New(tc.red)
		if got := r.Text("[REDACTED:" + secret + "]"); got != tc.want {
			t.Errorf("%s: Text(marker of the credential) = %q, want %q", name, got, tc.want)
		}
		for _, in := range inputs {
			for via, got := range map[string]string{"Text": r.Text(in), "Writer": writerText(t, r, in)} {
				if strings.Contains(got, secret) {
					t.Errorf("%s: %s(%q) = %q, holds the credential", name, via, in, got)
				}
				if again := r.Text(got); again != got {
					t.Errorf("%s: %s(%q) = %q, redacted again %q", name, via, in, got, again)
				}
			}
		}
	}
}

// A marker the Redactor writes itself, "[REDACTED]" or one with the tag of one of its Rules, is
// left as it is, by Text and by a Writer, though a pattern Rule matches the text inside it.
func TestOwnMarkerInTheInputIsLeftAlone(t *testing.T) {
	r := New(NewRedaction().Payment().Pattern("upper", regexp.MustCompile(`[A-Z]{4,}`), nil))
	for _, in := range []string{
		"paid with [REDACTED:card] today",
		"token [REDACTED] here",
		`{"msg":"[REDACTED:card] and [REDACTED]"}`,
	} {
		if got := r.Text(in); got != in {
			t.Errorf("Text(%q) = %q, want it unchanged", in, got)
		}
		if got := writerText(t, r, in); got != in {
			t.Errorf("Writer(%q) = %q, want it unchanged", in, got)
		}
	}
}
