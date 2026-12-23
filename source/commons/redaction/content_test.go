package redaction

import (
	"bytes"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// contentRules are a path Rule and the Rules of every kind that reads text.
func contentRules() Redaction {
	return NewRedaction().Add(NewRule(Path("$*.patient.*.name"), Partial("name"))).
		HTTP().Identity().Keys("password").Prefixes("ghp_")
}

// TestContentRedactsSupportedTypes pins that every Rule reads each supported media type, that
// parameters and letter case do not change the reading, and that a second pass over the output reports
// nothing replaced.
func TestContentRedactsSupportedTypes(t *testing.T) {
	const (
		jsonIn  = `{ "patient":{"name":"Ada Lovelace"}, "password":"p", "n":1.50, "t":"ghp_abc" }`
		jsonOut = `{ "patient":{"name":"Ad*********e"}, "password":"[REDACTED]", "n":1.50, "t":"ghp_[REDACTED]" }`
	)
	r := New(contentRules())
	tests := []struct{ mediaType, in, want string }{
		{"application/json", jsonIn, jsonOut},
		{"application/json; charset=utf-8", jsonIn, jsonOut},
		{`Application/JSON ; Charset="UTF-8"; profile=x`, jsonIn, jsonOut},
		{"application/problem+json", jsonIn, jsonOut},
		{"application/fhir+json; fhirVersion=4.0; charset=UTF-8", jsonIn, jsonOut},
	}
	for _, tt := range tests {
		in := []byte(tt.in)
		out, redacted, err := r.Content(tt.mediaType, in)
		if err != nil || !redacted || string(out) != tt.want {
			t.Errorf("Content(%q, %q) = %q, %v, %v, want %q, true", tt.mediaType, tt.in, out, redacted, err, tt.want)
			continue
		}
		if string(in) != tt.in {
			t.Errorf("Content(%q) changed its input to %q", tt.mediaType, in)
		}
		again, redacted, err := r.Content(tt.mediaType, out)
		if err != nil || redacted || !bytes.Equal(again, out) {
			t.Errorf("second Content(%q, %q) = %q, %v, %v, want it unchanged", tt.mediaType, out, again, redacted, err)
		}
	}
}

// TestContentWithNothingToRedact pins that content holding no secret comes back as it is, with
// nothing reported replaced.
func TestContentWithNothingToRedact(t *testing.T) {
	r := New(contentRules())
	for _, tt := range []struct{ mediaType, in string }{
		{"application/json", `{"patients":{"name":"Ada"},"e":"\u00e9"}`},
		{"application/problem+json", `"all is well: ok é"`},
	} {
		out, redacted, err := r.Content(tt.mediaType, []byte(tt.in))
		if err != nil || redacted || string(out) != tt.in {
			t.Errorf("Content(%q, %q) = %q, %v, %v, want it unchanged", tt.mediaType, tt.in, out, redacted, err)
		}
	}
}

// TestContentRefusesWhatItCannotJudge pins that a refusal returns no content, wraps
// [ErrCannotRedact] and does not quote the content.
func TestContentRefusesWhatItCannotJudge(t *testing.T) {
	const secret = `{"password":"hunter2"}`
	r := New(contentRules())
	tests := []struct{ name, mediaType, in string }{
		{"no type", "", secret},
		{"no subtype", "text/", secret},
		{"malformed parameter", "application/json; charset", secret},
		{"repeated parameter", "application/json; charset=utf-8; charset=utf-16", secret},
		{"form", "application/x-www-form-urlencoded", "password=hunter2"},
		{"multipart", "multipart/form-data; boundary=x", secret},
		{"xml", "application/xml", "<password>hunter2</password>"},
		{"xml suffix", "application/soap+xml", "<password>hunter2</password>"},
		{"form as text", "text/plain", "password=hunter2\r\n"},
		{"xml as text", "text/plain", "<password>hunter2</password>"},
		{"JSON as text", "text/plain; charset=utf-8", secret},
		{"named value in text", "TEXT/Plain; format=flowed", "password: hunter2\n"},
		{"empty text", "text/plain", ""},
		{"xml text", "text/xml", "<password>hunter2</password>"},
		{"html", "text/html; charset=utf-8", "<dt>password</dt><dd>hunter2</dd>"},
		{"csv", "text/csv", "user,password\nbob,hunter2\n"},
		{"binary", "application/octet-stream", secret},
		{"JSON lines", "application/x-ndjson", secret},
		{"JSON sequence", "application/json-seq", secret},
		{"JSON sequence suffix", "application/geo+json-seq", secret},
		{"bare text", "text", secret},
		{"JSON in another charset", "application/json; charset=utf-16", secret},
		{"empty charset", `application/json; charset=""`, secret},
		{"UTF-16 JSON with no charset", "application/json", "\xff\xfe{\x00}\x00"},
		{"invalid UTF-8 in JSON", "application/json", "{\"a\":\"hunter2 \xe9\"}"},
		{"cut-off JSON", "application/json", `{"a":"hunter2`},
		{"JSON of two documents", "application/problem+json", secret + secret},
		{"empty JSON", "application/json", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, redacted, err := r.Content(tt.mediaType, []byte(tt.in))
			if !errors.Is(err, ErrCannotRedact) || out != nil || redacted {
				t.Fatalf("Content(%q, %q) = %q, %v, %v, want a refusal", tt.mediaType, tt.in, out, redacted, err)
			}
			if strings.Contains(err.Error(), "hunter2") {
				t.Errorf("the refusal %q quotes the content", err)
			}
		})
	}
}

// TestContentAppliesPathsToObjectsAndMaps pins that a wildcard path claims the node wherever it
// occurs, in a fixed object, in a map whose keys are data and in an array, each path with the
// Strategy it carries, and that a decoded map of the same shape is redacted alike.
func TestContentAppliesPathsToObjectsAndMaps(t *testing.T) {
	r := New(NewRedaction().
		Add(NewRule(Path("$*.patient.*.name"), Partial("name"))).
		Add(NewRule(Path("$.visits.*.notes"), Mask("notes"))).
		Add(NewRule(Path("$.contacts"), Marker("contacts"))))
	const (
		in = `{"patient":{"name":"abcdefghij","kin":{"name":"abc"}},` +
			`"visits":{"v-1":{"patient":{"name":"abcdefg"},"notes":"flu"},"v-2":{"patient":[{"name":"abcd"}],"notes":"ok"}},` +
			`"contacts":{"a":{"tel":"1"}},"patients":{"name":"kept"},"name":"kept"}`
		want = `{"patient":{"name":"ab*******j","kin":{"name":"***"}},` +
			`"visits":{"v-1":{"patient":{"name":"ab*****"},"notes":"***"},"v-2":{"patient":[{"name":"a***"}],"notes":"**"}},` +
			`"contacts":"[REDACTED:contacts]","patients":{"name":"kept"},"name":"kept"}`
	)
	out, redacted, err := r.Content("application/json", []byte(in))
	if err != nil || !redacted || string(out) != want {
		t.Fatalf("Content = %s, %v, %v, want %s", out, redacted, err, want)
	}
	if again, redacted, err := r.Content("application/json", out); err != nil || redacted || string(again) != want {
		t.Errorf("second Content = %s, %v, %v, want it unchanged", again, redacted, err)
	}

	decoded, err := decodeJSON([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	wantDecoded, err := decodeJSON([]byte(want))
	if err != nil {
		t.Fatal(err)
	}
	got, err := r.Value(decoded)
	if err != nil || !got.Redacted || !reflect.DeepEqual(got.Value, wantDecoded) {
		t.Errorf("Value = %v, %v, want %v", got, err, wantDecoded)
	}
}

// TestPartialInContentAndString pins what [Partial] keeps of a value of each length, in JSON content
// under a path and in a string under a name, and that at least 70% of the runes are replaced.
func TestPartialInContentAndString(t *testing.T) {
	r := New(NewRedaction().
		Add(NewRule(Path("$*.patient.*.name"), Partial("name"))).
		Add(NewRule(Name("password"), Partial("password"))))
	for _, tt := range partialCases() {
		if tt.n == 0 {
			continue
		}
		if masked := strings.Count(tt.out, "*"); masked*10 < tt.n*7 {
			t.Errorf("%q replaces %d of %d runes, want at least 70%%", tt.out, masked, tt.n)
		}
		doc, wantDoc := `{"patient":{"name":"`+tt.in+`"}}`, `{"patient":{"name":"`+tt.out+`"}}`
		for _, in := range []string{doc, wantDoc} {
			out, redacted, err := r.Content("application/json", []byte(in))
			if err != nil || string(out) != wantDoc || redacted != (in != wantDoc) {
				t.Errorf("Content(%q) = %q, %v, %v, want %q", in, out, redacted, err, wantDoc)
			}
		}
		text, wantText := "password: "+tt.in, "password: "+tt.out
		for _, in := range []string{text, wantText} {
			if got := r.String(in); got.Value != wantText || got.Redacted != (in != wantText) {
				t.Errorf("String(%q) = %+v, want %q", in, got, wantText)
			}
		}
	}
}

// TestStringReadsTextRules pins that the name, prefix and pattern Rules read a text of several
// lines, that a path Rule finds nothing in a text that is JSON, and that a second pass reports nothing
// replaced.
func TestStringReadsTextRules(t *testing.T) {
	r := New(contentRules())
	for _, tt := range []struct{ in, want string }{
		{
			"[INFO] hello\npassword: hunter two\ntoken ghp_abc, ssn 123-45-6789\n",
			"[INFO] hello\npassword: [REDACTED]\ntoken ghp_[REDACTED], ssn [REDACTED:ssn]\n",
		},
		{`{"patient":{"name":"Ada"},"password":"p"}`, `{"patient":{"name":"Ada"},"password":"[REDACTED]"}`},
	} {
		if got := r.String(tt.in); got.Value != tt.want || !got.Redacted {
			t.Errorf("String(%q) = %+v, want %q", tt.in, got, tt.want)
		}
		if again := r.String(tt.want); again.Value != tt.want || again.Redacted {
			t.Errorf("second String(%q) = %+v, want it unchanged", tt.want, again)
		}
	}
	for _, in := range []string{"all is well: ok é", ""} {
		if got := r.String(in); got.Value != in || got.Redacted {
			t.Errorf("String(%q) = %+v, want it unchanged", in, got)
		}
	}
}

// TestStringAndStrings pins that a string and each element of a list are redacted as text, that the
// list passed in is not changed, and that a second pass reports nothing replaced.
func TestStringAndStrings(t *testing.T) {
	r := New(contentRules())
	if got := r.String("use ghp_abc"); got.Value != "use ghp_[REDACTED]" || !got.Redacted {
		t.Errorf("String = %+v", got)
	}
	if got := r.String("fine"); got.Value != "fine" || got.Redacted {
		t.Errorf("String(fine) = %+v, want it unchanged", got)
	}

	in := []string{"Bearer abc", "fine", "password: x"}
	want := []string{"Bearer [REDACTED:credential]", "fine", "password: [REDACTED]"}
	got := r.Strings(in)
	if !slices.Equal(got.Value, want) || !got.Redacted {
		t.Errorf("Strings(%q) = %+v, want %q", in, got, want)
	}
	if in[0] != "Bearer abc" {
		t.Errorf("Strings changed its input to %q", in)
	}
	if again := r.Strings(got.Value); !slices.Equal(again.Value, want) || again.Redacted {
		t.Errorf("second Strings = %+v, want it unchanged", again)
	}
	if got := r.Strings(nil); got.Value != nil || got.Redacted {
		t.Errorf("Strings(nil) = %+v, want nil", got)
	}
	if got := r.Strings([]string{}); got.Value == nil || got.Redacted {
		t.Errorf("Strings of an empty list = %+v, want it empty", got)
	}
}
