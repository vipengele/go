package logging

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"go.vipengele.org/commons/redaction"
)

// stringer formats as a token-bearing string.
type stringer struct{}

func (stringer) String() string { return "via ghp_stringer" }

// valuer resolves to a group holding a token.
type valuer struct{}

func (valuer) LogValue() slog.Value {
	return slog.GroupValue(slog.String("inner", "ghp_valuer"), slog.String("cookie", "c=1"))
}

// plain is a struct whose %+v form carries a token.
type plain struct{ Token string }

// noTime drops the time of a record. Its digits can hold any short number, so a search of the output
// for a secret would find one there.
func noTime(groups []string, a slog.Attr) slog.Attr {
	if a.Key == slog.TimeKey && len(groups) == 0 {
		return slog.Attr{}
	}
	return a
}

// logJSON logs through a redacting handler over a JSON handler and returns the decoded record.
func logJSON(t *testing.T, red redaction.Redaction, use func(*slog.Logger)) (string, map[string]any) {
	t.Helper()
	var buf bytes.Buffer
	h := newRedactingHandler(slog.NewJSONHandler(&buf, &slog.HandlerOptions{ReplaceAttr: noTime}), newRedactor(red), FormatJSON)
	use(slog.New(h))
	out := buf.String()
	var rec map[string]any
	if err := json.Unmarshal(buf.Bytes(), &rec); err != nil {
		t.Fatalf("output %q is not one JSON record: %v", out, err)
	}
	return out, rec
}

func assertNoSecret(t *testing.T, out string) {
	t.Helper()
	for _, secret := range []string{"abc", "ghp_valuer", "ghp_stringer", "ghp_err", "ghp_plain", "c=1", "s3cret"} {
		if strings.Contains(out, secret) {
			t.Errorf("output %q leaks %q", out, secret)
		}
	}
}

func TestHandlerRedactsMessage(t *testing.T) {
	out, rec := logJSON(t, redaction.NewRedaction().HTTP().Prefixes("ghp_"), func(l *slog.Logger) {
		l.Info("calling with Bearer abc and ghp_abc")
	})
	assertNoSecret(t, out)
	if got, want := rec["msg"], "calling with Bearer [REDACTED:credential] and ghp_[REDACTED]"; got != want {
		t.Errorf("msg = %q, want %q", got, want)
	}
}

func TestHandlerRedactsAttributes(t *testing.T) {
	out, rec := logJSON(t, redaction.NewRedaction().HTTP().Prefixes("ghp_"), func(l *slog.Logger) {
		l.Info("m",
			slog.String("token", "ghp_abc"),
			slog.String("AUTHORIZATION", "s3cret"),
			slog.Int("count", 3),
			slog.String("note", "bare ghp_ stays"),
			slog.String("auth", "bearer abc"),
		)
	})
	assertNoSecret(t, out)
	for key, want := range map[string]any{
		"token":         "ghp_[REDACTED]",
		"AUTHORIZATION": "[REDACTED:credential]",
		"count":         float64(3),
		"note":          "bare ghp_ stays",
		"auth":          "bearer [REDACTED:credential]",
	} {
		if got := rec[key]; got != want {
			t.Errorf("%s = %v, want %v", key, got, want)
		}
	}
}

func TestHandlerIdentityRedactsWordKeyAttributes(t *testing.T) {
	out, rec := logJSON(t, redaction.NewRedaction().HTTP().Identity(), func(l *slog.Logger) {
		l.Info("bound to IP address: 10.0.0.1 by git@github.com: ok",
			slog.String("address", ":8080"),
			slog.String("phone", "555 0100"),
			slog.String("remote", "git@github.com:org/repo.git"),
		)
	})
	if strings.Contains(out, ":8080") || strings.Contains(out, "555 0100") {
		t.Errorf("output %q leaks a word key's value", out)
	}
	for key, want := range map[string]any{
		"msg":     "bound to IP address: 10.0.0.1 by git@github.com: ok",
		"address": "[REDACTED:address]",
		"phone":   "[REDACTED:phone]",
		"remote":  "git@github.com:org/repo.git",
	} {
		if got := rec[key]; got != want {
			t.Errorf("%s = %v, want %v", key, got, want)
		}
	}
}

func TestHandlerRedactsFormattedValues(t *testing.T) {
	out, rec := logJSON(t, redaction.NewRedaction().HTTP().Prefixes("ghp_"), func(l *slog.Logger) {
		l.Info("m",
			slog.Any("err", errors.New("failed with ghp_err")),
			slog.Any("str", stringer{}),
			slog.Any("val", valuer{}),
			slog.Any("plain", plain{Token: "ghp_plain"}),
			slog.Any("clean", plain{Token: "nothing"}),
		)
	})
	assertNoSecret(t, out)
	if got, want := rec["err"], "failed with ghp_[REDACTED]"; got != want {
		t.Errorf("err = %v, want %v", got, want)
	}
	// The JSON handler encodes a Stringer as JSON, not by its String method.
	if str, ok := rec["str"].(map[string]any); !ok || len(str) != 0 {
		t.Errorf("str = %v, want an empty object", rec["str"])
	}
	val, ok := rec["val"].(map[string]any)
	if !ok {
		t.Fatalf("val = %v, want a group", rec["val"])
	}
	if got, want := val["inner"], "ghp_[REDACTED]"; got != want {
		t.Errorf("val.inner = %v, want %v", got, want)
	}
	if got, want := val["cookie"], "[REDACTED:credential]"; got != want {
		t.Errorf("val.cookie = %v, want %v", got, want)
	}
	plainRec, ok := rec["plain"].(map[string]any)
	if !ok || plainRec["Token"] != "ghp_[REDACTED]" {
		t.Errorf("plain = %v, want an object with Token ghp_[REDACTED]", rec["plain"])
	}
	clean, ok := rec["clean"].(map[string]any)
	if !ok || clean["Token"] != "nothing" {
		t.Errorf("clean = %v, want the value unchanged", rec["clean"])
	}
}

func TestHandlerRedactsGroupedAttributes(t *testing.T) {
	out, rec := logJSON(t, redaction.NewRedaction().HTTP().Prefixes("ghp_"), func(l *slog.Logger) {
		l.Info("m", slog.Group("req",
			slog.Group("headers", slog.String("Set-Cookie", "abc"), slog.String("Accept", "*/*")),
			slog.String("url", "https://x/?t=ghp_abc"),
		))
	})
	assertNoSecret(t, out)
	req, _ := rec["req"].(map[string]any)
	headers, _ := req["headers"].(map[string]any)
	if got, want := headers["Set-Cookie"], "[REDACTED:credential]"; got != want {
		t.Errorf("req.headers.Set-Cookie = %v, want %v", got, want)
	}
	if got, want := headers["Accept"], "*/*"; got != want {
		t.Errorf("req.headers.Accept = %v, want %v", got, want)
	}
	if got, want := req["url"], "https://x/?t=ghp_[REDACTED]"; got != want {
		t.Errorf("req.url = %v, want %v", got, want)
	}
}

func TestHandlerWithAttrsAndWithGroup(t *testing.T) {
	out, rec := logJSON(t, redaction.NewRedaction().HTTP().Prefixes("ghp_"), func(l *slog.Logger) {
		l.With(slog.String("early", "ghp_abc"), slog.String("cookie", "abc")).
			WithGroup("g").
			With(slog.String("mid", "Bearer abc")).
			Info("m", slog.String("late", "ghp_abc"))
	})
	assertNoSecret(t, out)
	if got, want := rec["early"], "ghp_[REDACTED]"; got != want {
		t.Errorf("early = %v, want %v", got, want)
	}
	if got, want := rec["cookie"], "[REDACTED:credential]"; got != want {
		t.Errorf("cookie = %v, want %v", got, want)
	}
	g, ok := rec["g"].(map[string]any)
	if !ok {
		t.Fatalf("g = %v, want a group", rec["g"])
	}
	if got, want := g["mid"], "Bearer [REDACTED:credential]"; got != want {
		t.Errorf("g.mid = %v, want %v", got, want)
	}
	if got, want := g["late"], "ghp_[REDACTED]"; got != want {
		t.Errorf("g.late = %v, want %v", got, want)
	}
}

func TestHandlerEnabledDelegates(t *testing.T) {
	next := slog.NewTextHandler(&bytes.Buffer{}, &slog.HandlerOptions{Level: slog.LevelWarn})
	h := newRedactingHandler(next, newRedactor(redaction.NewRedaction().HTTP()), FormatText)
	if h.Enabled(context.Background(), slog.LevelInfo) {
		t.Error("Enabled(info) = true under a warn handler, want false")
	}
	if !h.Enabled(context.Background(), slog.LevelError) {
		t.Error("Enabled(error) = false under a warn handler, want true")
	}
}

func TestHandlerTextOutput(t *testing.T) {
	var buf bytes.Buffer
	h := newRedactingHandler(slog.NewTextHandler(&buf, nil), newRedactor(redaction.NewRedaction().HTTP()), FormatText)
	slog.New(h).Info("m", slog.String("Cookie", "abc"), slog.String("auth", "Basic abc"))
	out := buf.String()
	assertNoSecret(t, out)
	if !strings.Contains(out, "Cookie=[REDACTED:credential]") || !strings.Contains(out, `auth="Basic [REDACTED:credential]"`) {
		t.Errorf("output %q does not carry the redacted attributes", out)
	}
}

func TestHandlerRedactsACardBesideOtherDigits(t *testing.T) {
	out, rec := logJSON(t, redaction.NewRedaction().Payment(), func(l *slog.Logger) {
		l.Info("charge card 4111 1111 1111 1111 123", "ref", "ref 12 4111111111111111", "n", "4111111111111111 123")
	})
	if strings.Contains(out, "4111") {
		t.Errorf("JSON output %q leaks the card", out)
	}
	for key, want := range map[string]string{
		"msg": "charge card [REDACTED:card] 123", "ref": "ref 12 [REDACTED:card]", "n": "[REDACTED:card] 123",
	} {
		if got := rec[key]; got != want {
			t.Errorf("%s = %v, want %q", key, got, want)
		}
	}

	var buf bytes.Buffer
	h := newRedactingHandler(slog.NewTextHandler(&buf, nil), newRedactor(redaction.NewRedaction().Payment()), FormatText)
	slog.New(h).Info("charge card 4111 1111 1111 1111 123", "ref", "ref 12 4111111111111111")
	if text := buf.String(); strings.Contains(text, "4111") ||
		!strings.Contains(text, `msg="charge card [REDACTED:card] 123"`) || !strings.Contains(text, `ref="ref 12 [REDACTED:card]"`) {
		t.Errorf("text output %q does not carry the redacted card", text)
	}
}

// headers nests a header map behind a pointer, which %+v prints as an address and the JSON
// encoder follows.
type headers struct {
	In *struct{ H map[string][]string }
}

// textToken writes a token through MarshalText that its %+v form does not show.
type textToken struct{ id int }

func (textToken) MarshalText() ([]byte, error) { return []byte("ghp_text"), nil }

// failingText fails MarshalText with a token in the error.
type failingText struct{}

func (failingText) MarshalText() ([]byte, error) { return nil, errors.New("bad ghp_fail") }

// appendToken writes a token through AppendText that its %+v form does not show.
type appendToken struct{}

func (appendToken) AppendText(b []byte) ([]byte, error) { return append(b, "ghp_append"...), nil }

// failingAppend fails AppendText with a token in the error.
type failingAppend struct{}

func (failingAppend) AppendText([]byte) ([]byte, error) { return nil, errors.New("bad ghp_afail") }

// cleanFailingText fails MarshalText with an error that holds no secret.
type cleanFailingText struct{}

func (cleanFailingText) MarshalText() ([]byte, error) { return nil, errors.New("clean failure") }

// panickingText panics in MarshalText.
type panickingText struct{}

func (panickingText) MarshalText() ([]byte, error) { panic("marshal blew up") }

// nilErr panics in Error on a nil receiver.
type nilErr struct{ msg string }

func (e *nilErr) Error() string { return e.msg }

func TestHandlerJSONRedactsTheEncodedForm(t *testing.T) {
	out, rec := logJSON(t, redaction.NewRedaction().HTTP().Prefixes("ghp_"), func(l *slog.Logger) {
		l.Info("m",
			slog.Any("req", headers{In: &struct{ H map[string][]string }{H: map[string][]string{"Cookie": {"abc"}}}}),
			slog.Any("text", textToken{}),
			slog.Any("fail", failingText{}),
		)
	})
	assertNoSecret(t, out)
	for _, s := range []string{"ghp_text", "ghp_fail"} {
		if strings.Contains(out, s) {
			t.Errorf("output %q leaks %q", out, s)
		}
	}
	req, _ := rec["req"].(map[string]any)
	in, _ := req["In"].(map[string]any)
	h, _ := in["H"].(map[string]any)
	if h["Cookie"] != "[REDACTED:credential]" {
		t.Errorf("req = %v, want In.H.Cookie redacted", rec["req"])
	}
	if got, want := rec["text"], "ghp_[REDACTED]"; got != want {
		t.Errorf("text = %v, want %v", got, want)
	}
}

// marshalingError is an error that is also a json.Marshaler, which the JSON handler writes by its
// MarshalJSON and not by its Error text.
type marshalingError struct{ body string }

func (marshalingError) Error() string { return "marshaling failure text" }

func (e marshalingError) MarshalJSON() ([]byte, error) { return []byte(e.body), nil }

// TestHandlerJSONRedactsTheMarshalingOfAnError pins that an error that is a json.Marshaler keeps
// the JSON object its MarshalJSON writes, redacted, and is not replaced by its Error text.
func TestHandlerJSONRedactsTheMarshalingOfAnError(t *testing.T) {
	out, rec := logJSON(t, redaction.NewRedaction().HTTP().Prefixes("ghp_"), func(l *slog.Logger) {
		l.Info("m", slog.Any("err", marshalingError{body: `{"code":7,"token":"ghp_abc","Cookie":"abc"}`}))
	})
	assertNoSecret(t, out)
	if strings.Contains(out, "marshaling failure text") {
		t.Errorf("output %q carries the Error text, want the MarshalJSON object", out)
	}
	errRec, ok := rec["err"].(map[string]any)
	if !ok {
		t.Fatalf("err = %v, want the object MarshalJSON writes", rec["err"])
	}
	if got, want := errRec["code"], float64(7); got != want {
		t.Errorf("err.code = %v, want %v", got, want)
	}
	if got, want := errRec["token"], "ghp_[REDACTED]"; got != want {
		t.Errorf("err.token = %v, want %v", got, want)
	}
	if got, want := errRec["Cookie"], "[REDACTED:credential]"; got != want {
		t.Errorf("err.Cookie = %v, want %v", got, want)
	}
}

// namedBytes is a type whose underlying type is a byte slice, which the text handler writes as
// the quoted bytes.
type namedBytes []byte

func TestHandlerTextRedactsTheWrittenForm(t *testing.T) {
	var buf bytes.Buffer
	h := newRedactingHandler(slog.NewTextHandler(&buf, nil), newRedactor(redaction.NewRedaction().HTTP().Prefixes("ghp_")), FormatText)
	slog.New(h).Info("m",
		slog.Any("text", textToken{}),
		slog.Any("bytes", []byte("Bearer abc")),
		slog.Any("named", namedBytes("Bearer abc")),
		slog.Any("plain", plain{Token: "ghp_plain"}),
		slog.Any("fail", failingText{}),
		slog.Any("appended", appendToken{}),
		slog.Any("appendfail", failingAppend{}),
	)
	out := buf.String()
	for _, s := range []string{"ghp_text", "abc", "ghp_plain", "ghp_fail", "ghp_append", "ghp_afail"} {
		if strings.Contains(out, s) {
			t.Errorf("output %q leaks %q", out, s)
		}
	}
	for _, want := range []string{
		"text=ghp_[REDACTED]", `bytes="Bearer [REDACTED:credential]"`, `named="Bearer [REDACTED:credential]"`,
		"plain={Token:ghp_[REDACTED]}", "appended=ghp_[REDACTED]", `appendfail="!ERROR:bad ghp_[REDACTED]"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output %q lacks %q", out, want)
		}
	}
}

// TestHandlerJSONHandsOnAnInvalidRedactionAsAString pins that a value whose redacted encoding is
// not valid JSON, here a prefix matched inside a number, is written as a string, so the record
// stays valid JSON and carries the redacted text.
func TestHandlerJSONHandsOnAnInvalidRedactionAsAString(t *testing.T) {
	_, rec := logJSON(t, redaction.NewRedaction().HTTP().Prefixes("1."), func(l *slog.Logger) {
		l.Info("m", slog.Any("v", map[string]float64{"n": 1.5}))
	})
	if got, want := rec["v"], `{"n":1.[REDACTED]}`; got != want {
		t.Errorf("v = %v, want %q", got, want)
	}
}

// TestHandlerKeepsCleanValuesAsWritten pins that a value with no secret is written by the
// redacting handler exactly as the handler beneath it writes it alone.
func TestHandlerKeepsCleanValuesAsWritten(t *testing.T) {
	attrs := []any{
		slog.Any("struct", plain{Token: "x <&> y"}),
		slog.Any("ptr", &plain{Token: "p"}),
		slog.Any("map", map[string]any{"b": []int{1, 2}, "a": nil}),
		slog.Any("err", errors.New("plain failure")),
		slog.Any("nilerr", (*nilErr)(nil)),
		slog.Any("marshalerr", marshalingError{body: `{"code": 7, "msg": "x <&> y"}`}),
		slog.Any("str", stringer{}),
		slog.Any("bytes", []byte("raw bytes")),
		slog.Any("named", namedBytes("named bytes")),
		slog.Any("body", struct{ Body []byte }{Body: []byte("clean body")}),
		slog.Any("nested", &struct {
			M map[string]namedBytes
			A [4]byte
			X any
			s []struct{ B []byte }
		}{M: map[string]namedBytes{"k": namedBytes("v")}, A: [4]byte{1, 2, 3, 4}, X: []byte("x"), s: []struct{ B []byte }{{B: []byte("b")}}}),
		slog.Any("array", [3]byte{'a', 'b', 'c'}),
		slog.Any("arrays", &struct {
			K [10]byte
			P *[3]byte
			M map[string][2]byte
			X any
		}{K: [10]byte{'k'}, P: &[3]byte{1, 2, 3}, M: map[string][2]byte{"m": {4, 5}}, X: [1]byte{6}}),
		slog.Any("raw", json.RawMessage(`{"k": [1, 2]}`)),
		slog.Any("nil", nil),
		slog.Any("text", textToken{id: 1}),
		slog.Any("cleanfail", cleanFailingText{}),
		slog.Any("panics", panickingText{}),
	}
	assertWrittenAsAlone(t, redaction.NewRedaction().HTTP().Prefixes("zzz_"), attrs...)
}

// TestHandlerHandsOnAPanickingValue pins that a value whose rendering panics is handed on
// unchanged, so the handler beneath writes its own panic text, even when a prefix of the
// redactor matches the text of the failure.
func TestHandlerHandsOnAPanickingValue(t *testing.T) {
	assertWrittenAsAlone(t, redaction.NewRedaction().HTTP().Prefixes("render"),
		slog.Any("panics", panickingText{}))
}

// assertWrittenAsAlone fails t unless a record of attrs is written by a redacting handler with the
// redactor of red exactly as the handler beneath it writes it alone, under each format.
func assertWrittenAsAlone(t *testing.T, red redaction.Redaction, attrs ...any) {
	t.Helper()
	for _, tt := range []struct {
		format Format
		next   func(*bytes.Buffer) slog.Handler
	}{
		{FormatJSON, func(b *bytes.Buffer) slog.Handler {
			return slog.NewJSONHandler(b, &slog.HandlerOptions{ReplaceAttr: noTime})
		}},
		{FormatText, func(b *bytes.Buffer) slog.Handler {
			return slog.NewTextHandler(b, &slog.HandlerOptions{ReplaceAttr: noTime})
		}},
	} {
		t.Run(tt.format.String(), func(t *testing.T) {
			var plainOut, redactedOut bytes.Buffer
			slog.New(tt.next(&plainOut)).Info("m", attrs...)
			slog.New(newRedactingHandler(tt.next(&redactedOut), newRedactor(red), tt.format)).Info("m", attrs...)
			if got, want := redactedOut.String(), plainOut.String(); got != want {
				t.Errorf("redacting handler wrote\n%s\nwant\n%s", got, want)
			}
		})
	}
}

// arrayCodes is a byte array whose elements are of a named byte type with no methods, which the
// JSON encoder writes as decimal byte values.
type arrayCodes [10]octet

type octet byte

// textOctet is a byte type with MarshalText, which the JSON encoder writes element by element.
type textOctet byte

func (textOctet) MarshalText() ([]byte, error) { return []byte("o"), nil }

// ptrOctet is a byte type with MarshalText on its pointer, which the JSON encoder uses only for
// an addressable element.
type ptrOctet byte

func (*ptrOctet) MarshalText() ([]byte, error) { return []byte("o"), nil }

// ptrArray is a byte array with MarshalText on its pointer, which the JSON encoder uses only for
// an addressable array.
type ptrArray [10]byte

func (*ptrArray) MarshalText() ([]byte, error) { return []byte("ptr-array"), nil }

// valueArray is a byte array with MarshalJSON, which the JSON encoder writes by that method.
type valueArray [10]byte

func (valueArray) MarshalJSON() ([]byte, error) { return []byte(`"value-array"`), nil }

// arrayField holds a byte array behind an exported field.
type arrayField struct{ A [10]byte }

// marshalsArrays holds a byte array the JSON encoder never reads, as MarshalJSON writes the value.
type marshalsArrays struct{ A [10]byte }

func (marshalsArrays) MarshalJSON() ([]byte, error) { return []byte(`"own"`), nil }

// ptrMarshalsArrays is marshalsArrays with MarshalJSON on its pointer. A struct that embeds it has
// the method on its own pointer, and the JSON encoder writes the embedded fields of a value that
// is not addressable.
type ptrMarshalsArrays struct{ A [10]byte }

func (*ptrMarshalsArrays) MarshalJSON() ([]byte, error) { return []byte(`"own"`), nil }

type embedsPtrMarshalsArrays struct{ ptrMarshalsArrays }

// unexportedArray is a byte array type of an unexported name, which the JSON encoder skips when it
// is embedded, as it is not a struct.
type unexportedArray [10]byte

// selfEmbed embeds a pointer to its own type, whose fields the JSON encoder drops as the shallower
// field A shares their names, so a value that holds itself through it still encodes.
type selfEmbed struct {
	*selfEmbed
	A [10]byte
}

// shadowed is embedded by shadows, whose field X hides shadowed's X from the JSON encoder.
type shadowed struct{ X any }

type shadows struct {
	shadowed
	X int
	A [10]byte
}

// firstField and holdsFirst share an address: a pointer to a holdsFirst and one to its first field.
type firstField struct{ A [10]byte }

type holdsFirst struct {
	F firstField
	B [10]byte
}

// TestRedactorJSONBytes pins which byte arrays the walk of a value finds holding a secret: those
// the JSON encoder writes as decimal byte values, through the fields, elements, map values,
// pointers and interfaces it reads, and none it writes through a method, in base64 or not at all.
// The encoded value holds the decimal form exactly when the walk finds it.
func TestRedactorJSONBytes(t *testing.T) {
	r := newRedactor(redaction.NewRedaction().HTTP())
	secret := [10]byte([]byte("Bearer tok"))
	codes := "[66,101,97,114,101,114,32,116,111,107]"
	var octets arrayCodes
	var ptrOctets [10]ptrOctet
	var textOctets [10]textOctet
	for i, c := range secret {
		octets[i], ptrOctets[i], textOctets[i] = octet(c), ptrOctet(c), textOctet(c)
	}
	self := &selfEmbed{A: secret}
	self.selfEmbed = self
	selfMap := map[string]any{}
	selfMap["m"] = selfMap
	selfSlice := []any{nil}
	selfSlice[0] = selfSlice
	shared := make([][10]byte, 2)
	shared[1] = secret
	holder := &holdsFirst{B: secret}
	tests := []struct {
		name  string
		value any
		found int
	}{
		{"array", secret, 1},
		{"clean array", [10]byte{1, 2}, 0},
		{"named element type", octets, 1},
		{"element with pointer method, not addressable", ptrOctets, 1},
		{"element with pointer method, addressable", &ptrOctets, 0},
		{"element with value method", textOctets, 0},
		{"array with pointer method, not addressable", ptrArray(secret), 1},
		{"array with pointer method, addressable", new(ptrArray(secret)), 0},
		{"array with value method", valueArray(secret), 0},
		{"byte slice", secret[:], 0},
		{"struct field", arrayField{A: secret}, 1},
		{"unexported field", struct{ a [10]byte }{a: secret}, 0},
		{"field tagged -", struct {
			A [10]byte `json:"-"`
		}{A: secret}, 0},
		{"embedded unexported struct", struct{ firstField }{firstField{A: secret}}, 1},
		{"embedded unexported pointer to struct", struct{ *firstField }{&firstField{A: secret}}, 1},
		{"embedded unexported array type", struct{ unexportedArray }{unexportedArray(secret)}, 0},
		{"struct with value method", marshalsArrays{A: secret}, 0},
		{"embedded pointer method, not addressable", embedsPtrMarshalsArrays{ptrMarshalsArrays{A: secret}}, 1},
		{"embedded pointer method, addressable", &embedsPtrMarshalsArrays{ptrMarshalsArrays{A: secret}}, 0},
		{"map value", map[string][10]byte{"a": secret, "b": {}}, 1},
		{"map value with pointer method", map[string]ptrArray{"a": ptrArray(secret)}, 1},
		{"slice of structs", []arrayField{{}, {A: secret}}, 1},
		{"interface", struct{ X any }{X: secret}, 1},
		{"pointer below the top", struct{ P *[10]byte }{P: &secret}, 1},
		{"nil pointer", (*arrayField)(nil), 0},
		{"nil interface", struct{ X any }{}, 0},
		{"value holding itself through an embedded pointer", self, 1},
		{"map holding itself in a shadowed field", shadows{shadowed: shadowed{X: selfMap}, A: secret}, 1},
		{"slice holding itself in a shadowed field", shadows{shadowed: shadowed{X: selfSlice}, A: secret}, 1},
		{"shorter slice of one array first", struct{ A, B [][10]byte }{A: shared[:1], B: shared}, 1},
		{"pointer to the first field first", struct {
			F *firstField
			H *holdsFirst
		}{F: &holder.F, H: holder}, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			encoded, err := encodeJSON(tt.value)
			if err != nil {
				t.Fatalf("encode %#v: %v", tt.value, err)
			}
			if written := strings.Contains(encoded, codes); written != (tt.found > 0) {
				t.Fatalf("encoded %s, want the decimal form written %v", encoded, tt.found > 0)
			}
			subs := r.jsonBytes(tt.value)
			if len(subs) != tt.found {
				t.Fatalf("jsonBytes(%#v) = %v, want %d", tt.value, subs, tt.found)
			}
			for _, sub := range subs {
				if sub.form != codes || sub.clean != `"Bearer [REDACTED:credential]"` {
					t.Errorf("sub = %+v, want form %s and clean %q", sub, codes, `"Bearer [REDACTED:credential]"`)
				}
			}
		})
	}
}

// TestReplaceOutsideStrings pins that only an occurrence starting outside a JSON string is
// replaced, whatever escapes the strings before it hold.
func TestReplaceOutsideStrings(t *testing.T) {
	tests := []struct {
		name, in, want string
	}{
		{"value", `[1,2]`, `"x"`},
		{"each value", `{"a":[1,2],"b":[[1,2],3]}`, `{"a":"x","b":["x",3]}`},
		{"inside a string", `{"a":"[1,2]"}`, `{"a":"[1,2]"}`},
		{"after an escaped quote", `{"a":"\"[1,2]"}`, `{"a":"\"[1,2]"}`},
		{"after an escaped backslash", `{"a":"\\","b":[1,2]}`, `{"a":"\\","b":"x"}`},
		{"longer array", `[1,2,3]`, `[1,2,3]`},
		{"at the end after text", `{"a":[1,2]}`, `{"a":"x"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := replaceOutsideStrings(tt.in, "[1,2]", `"x"`); got != tt.want {
				t.Errorf("replaceOutsideStrings(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

// TestEncodeJSONError pins that a value json cannot encode yields no text alongside the error.
func TestEncodeJSONError(t *testing.T) {
	tests := []struct {
		name  string
		value any
	}{
		{"channel", make(chan int)},
		{"func", func() {}},
		{"channel below the top", map[string]any{"a": make(chan int)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, err := encodeJSON(tt.value)
			if err == nil {
				t.Fatalf("encodeJSON(%T) = %q, want an error", tt.value, s)
			}
			if s != "" {
				t.Errorf("encodeJSON(%T) = %q with an error, want no text", tt.value, s)
			}
		})
	}
}

type captureHandler struct{ attrs *[]slog.Attr }

func (captureHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h captureHandler) Handle(_ context.Context, r slog.Record) error {
	r.Attrs(func(a slog.Attr) bool {
		*h.attrs = append(*h.attrs, a)
		return true
	})
	return nil
}

func (h captureHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h captureHandler) WithGroup(string) slog.Handler      { return h }

func TestRedactorIntegerValuesHoldingACardNumber(t *testing.T) {
	var got []slog.Attr
	l := Wrap(slog.DiscardHandler, HandlerOptions{
		Redaction:  redaction.NewRedaction().Payment(),
		Downstream: []slog.Handler{captureHandler{&got}},
	})
	l.InfoContext(t.Context(), "m", "card", int64(4111111111111111), "ucard", uint64(4111111111111111), "n", int64(42), "u", uint64(7),
		"fcard", float64(4111111111111111), "f", 42.5)
	want := map[string]slog.Kind{
		"card": slog.KindString, "ucard": slog.KindString, "n": slog.KindInt64, "u": slog.KindUint64,
		"fcard": slog.KindString, "f": slog.KindFloat64,
	}
	if len(got) != len(want) {
		t.Fatalf("got %d attributes, want %d", len(got), len(want))
	}
	for _, a := range got {
		if a.Value.Kind() != want[a.Key] {
			t.Errorf("%s: kind %v, want %v", a.Key, a.Value.Kind(), want[a.Key])
		}
		if want[a.Key] == slog.KindString && a.Value.String() != "[REDACTED:card]" {
			t.Errorf("%s: got %q, want [REDACTED:card]", a.Key, a.Value.String())
		}
	}
}

func TestRedactionIdentityRedactsAWordKeyAfterALineBreakInAStringAttribute(t *testing.T) {
	_, rec := logJSON(t, redaction.NewRedaction().Identity(), func(l *slog.Logger) {
		l.Info("m", "v", "shipping details\naddress: 1 Main St", "w", "ok\nIP address: 10.0.0.1")
	})
	if rec["v"] != "shipping details\naddress: [REDACTED:address]" || rec["w"] != "ok\nIP address: 10.0.0.1" {
		t.Errorf("v = %q, w = %q", rec["v"], rec["w"])
	}
}

func TestHandlerRedactsAFloatHoldingAnInteger(t *testing.T) {
	zero := regexp.MustCompile(`^0$`)
	huge := regexp.MustCompile(`^\d{20}$`)
	red := redaction.NewRedaction().Pattern("zero", zero, nil).Pattern("huge", huge, nil)
	tests := []struct {
		name string
		in   float64
		want any
	}{
		{"zero", 0, "[REDACTED:zero]"},
		{"1e19", 1e19, 1e19},
		{"negative", -1, -1.0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, rec := logJSON(t, red, func(l *slog.Logger) { l.Info("m", "v", tt.in) })
			if rec["v"] != tt.want {
				t.Errorf("v = %v, want %v", rec["v"], tt.want)
			}
		})
	}
}

func TestRedactionAttributes(t *testing.T) {
	red := redaction.NewRedaction().Identity().Payment().Health()
	out, rec := logJSON(t, red, func(l *slog.Logger) {
		l.Info("mail alice@example.com",
			"dateOfBirth", "1990-01-01",
			slog.Group("patient", "Patient_Name", "Ann Lee", "note", "card 4111 1111 1111 1111"),
			"balance", 12.5,
			"msg2", "iban GB82WEST12345698765432",
			"order", "1234567812345678",
		)
	})
	if rec["msg"] != "mail [REDACTED:email]" {
		t.Errorf("msg = %v", rec["msg"])
	}
	if rec["dateOfBirth"] != "[REDACTED:dob]" || rec["balance"] != "[REDACTED:balance]" {
		t.Errorf("record = %v", rec)
	}
	if rec["patient"] != "[REDACTED:patient]" {
		t.Errorf("patient = %v, want the group redacted under its key", rec["patient"])
	}
	if rec["msg2"] != "iban [REDACTED:iban]" || rec["order"] != "1234567812345678" {
		t.Errorf("record = %v", rec)
	}
	for _, secret := range []string{"alice", "1990", "Ann", "4111", "GB82"} {
		if strings.Contains(out, secret) {
			t.Errorf("output %q leaks %q", out, secret)
		}
	}
}

func TestRedactionAttributeGroupKeys(t *testing.T) {
	_, rec := logJSON(t, redaction.NewRedaction().Payment(), func(l *slog.Logger) {
		l.Info("m", slog.Group("pay", "CVV", 123, "note", "4111111111111111"), "v", struct{ IBAN string }{"x"})
	})
	pay, _ := rec["pay"].(map[string]any)
	if pay["CVV"] != "[REDACTED:cvv]" || pay["note"] != "[REDACTED:card]" {
		t.Errorf("pay = %v", pay)
	}
	v, _ := rec["v"].(map[string]any)
	if v["IBAN"] != "[REDACTED:iban]" {
		t.Errorf("v = %v", v)
	}
}

func TestRedactionTextHandler(t *testing.T) {
	var buf bytes.Buffer
	h := newRedactingHandler(slog.NewTextHandler(&buf, nil), newRedactor(redaction.NewRedaction().Identity()), FormatText)
	slog.New(h).Info("ssn 123-45-6789", "email_address", "a@b.co", "v", struct{ Mail string }{"bob@example.org"})
	out := buf.String()
	for _, want := range []string{`msg="ssn [REDACTED:ssn]"`, `email_address=[REDACTED:email]`, `v={Mail:[REDACTED:email]}`} {
		if !strings.Contains(out, want) {
			t.Errorf("output %q lacks %q", out, want)
		}
	}
}

// randomCardLine returns a line of words and runs of 1 to 19 digit groups, joined by a space or a
// dash, whose groups are often cut from valid card numbers so that runs hold valid windows.
func randomCardLine(rng *rand.Rand) string {
	cards := []string{"4111111111111111", "5555555555554444", "378282246310005", "4111111111111", "6011111111111117"}
	var b strings.Builder
	b.WriteString("ref")
	for range 1 + rng.IntN(4) {
		b.WriteString(" ")
		for g := range 1 + rng.IntN(8) {
			if g > 0 {
				b.WriteString([]string{" ", "-"}[rng.IntN(2)])
			}
			n := 1 + rng.IntN(19)
			if rng.IntN(2) == 0 {
				stream := strings.Repeat(cards[rng.IntN(len(cards))], 2)
				at := rng.IntN(len(stream) - n + 1)
				b.WriteString(stream[at : at+n])
				continue
			}
			for range n {
				b.WriteByte(byte('0' + rng.IntN(10)))
			}
		}
		b.WriteString([]string{" x", " pay", " end"}[rng.IntN(3)])
	}
	return b.String()
}

func TestRedactionRandomCardRunsAreIdempotentThroughTheHandler(t *testing.T) {
	red := redaction.NewRedaction().Payment()
	rng := rand.New(rand.NewPCG(397, 1))
	for range 2000 {
		in := randomCardLine(rng)
		_, rec := logJSON(t, red, func(l *slog.Logger) { l.Info("m", "v", in) })
		v, _ := rec["v"].(string)
		if _, rec := logJSON(t, red, func(l *slog.Logger) { l.Info("m", "v", v) }); rec["v"] != v {
			t.Errorf("handler: %q redacts to %q, and again to %q", in, v, rec["v"])
		}
	}
}

// longDigitRun returns a run of n one-digit groups, which holds no card number.
func longDigitRun(n int) string { return "x " + strings.Repeat("1 ", n) }

// bestOf3 returns the shortest of three timed runs of f, which damps scheduler noise.
func bestOf3(f func()) time.Duration {
	best := time.Duration(1<<63 - 1)
	for range 3 {
		begin := time.Now()
		f()
		best = min(best, time.Since(begin))
	}
	return best
}

// requireLinear fails when f over 4n units takes more than 10 times as long as over n: a linear
// pass takes about 4 times as long and a quadratic one about 16. The smaller time is floored at
// 5ms so timer resolution does not decide the ratio, and 30s is a ceiling against a hang. The
// bound is a ratio, so it does not depend on how fast the machine is.
func requireLinear(t *testing.T, what string, n int, f func(n int)) {
	t.Helper()
	small := max(bestOf3(func() { f(n) }), 5*time.Millisecond)
	large := bestOf3(func() { f(4 * n) })
	if large > 30*time.Second || large > 10*small {
		t.Errorf("%s took %v over %d units and %v over %d: not linear", what, small, n, large, 4*n)
	}
}

func TestRedactionLongDigitRunTakesLinearTimeThroughTheHandler(t *testing.T) {
	red := redaction.NewRedaction().Payment()
	run := longDigitRun(32000)

	out, _ := logJSON(t, red, func(l *slog.Logger) { l.Info("m", "v", run) })
	if !strings.Contains(out, run) {
		t.Error("the handler changed a run that holds no card number")
	}

	requireLinear(t, "the handler over a long digit run", 8000, func(n int) {
		v := longDigitRun(n)
		logJSON(t, red, func(l *slog.Logger) { l.Info("m", "v", v) })
	})
}

func TestRedactionConcurrentUse(t *testing.T) {
	base := redaction.NewRedaction().HTTP().Identity()
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			red := base.Keys(fmt.Sprintf("k%d", i)).Payment()
			var out syncBuf
			l, err := New(Options{Writer: &out, Format: FormatJSON, Redaction: red})
			if err != nil {
				t.Error(err)
				return
			}
			for range 20 {
				l.InfoContext(t.Context(), "ssn 123-45-6789", fmt.Sprintf("k%d", i), "v", "Authorization", "x")
			}
			if strings.Contains(out.String(), "123-45-6789") || strings.Contains(out.String(), `"v"`) {
				t.Errorf("output leaks: %s", out.String())
			}
		})
	}
	wg.Wait()
	if got := redaction.New(base).Text("k3: v"); got != "k3: v" {
		t.Errorf("base gained a key: %q", got)
	}
}

// syncBuf is a bytes.Buffer safe for concurrent use.
type syncBuf struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// A following handler replays its derivations at each record, and a group among them whose name, as
// written, is a key of the redactor has the value of every attribute under it replaced by that
// key's marker: those of a later WithAttrs and those of the record.
func TestFollowingHandlerReplacesEveryValueUnderAGroupWhoseNameIsAKey(t *testing.T) {
	prev := slog.Default()
	t.Cleanup(func() { slog.SetDefault(prev) })
	var buf bytes.Buffer
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
	red := redaction.NewRedaction().HTTP().Pattern("auth", regexp.MustCompile(`Authorization`), nil)
	h := newFollowingHandler(newFanout(nil, &downstreams{}), newRedactor(red))
	slog.New(h).With("before", "kept").WithGroup("Authorization").With("scheme", "opaque-with").
		Info("m", "value", "opaque-cred")
	out := buf.String()
	for _, secret := range []string{"opaque-with", "opaque-cred", "Authorization"} {
		if strings.Contains(out, secret) {
			t.Errorf("output holds %q:\n%s", secret, out)
		}
	}
	for _, field := range []string{`"before":"kept"`, `"value":"[REDACTED:credential]"`, `"scheme":"[REDACTED:credential]"`} {
		if !strings.Contains(out, field) {
			t.Errorf("output lacks %s:\n%s", field, out)
		}
	}
}

// A group whose name a redactor rewrites, though no key of it, has the value of every attribute
// under it replaced by the marker "[REDACTED]": a handler beneath sees only the rewritten name, so a
// key Rule it holds for the name as written cannot scope the members itself.
func TestOuterHandlerScopesAGroupWhoseNameItRewrites(t *testing.T) {
	var out, down bytes.Buffer
	inner, err := New(Options{Format: FormatJSON, Writer: &out, Redaction: redaction.NewRedaction().HTTP(),
		Downstream: []slog.Handler{slog.NewJSONHandler(&down, nil)}})
	if err != nil {
		t.Fatal(err)
	}
	outer := Wrap(inner.Handler(), HandlerOptions{Format: FormatJSON,
		Redaction: redaction.NewRedaction().Pattern("auth", regexp.MustCompile(`^Authorization$`), nil)})
	outer.WithGroup("Authorization").InfoContext(t.Context(), "m", "value", "opaque-cred")
	for name, got := range map[string]string{"output": out.String(), "downstream": down.String()} {
		if strings.Contains(got, "opaque-cred") {
			t.Errorf("%s holds the credential:\n%s", name, got)
		}
		if want := `"value":"[REDACTED]"`; !strings.Contains(got, want) {
			t.Errorf("%s lacks %s:\n%s", name, want, got)
		}
	}
}

// An attribute under a group whose name is a key is dropped, as a slog handler drops it, when its
// value resolves to nil under an empty key or to an empty group.
func TestHandlerDropsAttributesThatResolveToNothingUnderAGroupWhoseNameIsAKey(t *testing.T) {
	var buf bytes.Buffer
	h := newRedactingHandler(slog.NewJSONHandler(&buf, nil), newRedactor(redaction.NewRedaction().HTTP()), FormatJSON)
	slog.New(h).WithGroup("Authorization").Info("m", "kept", "opaque",
		slog.Any("", valuerOf(slog.AnyValue(nil))), slog.Any("empty", valuerOf(slog.GroupValue())))
	out := buf.String()
	if want := `"kept":"[REDACTED:credential]"}`; !strings.Contains(out, want) {
		t.Errorf("output lacks %s:\n%s", want, out)
	}
	for _, key := range []string{`"":`, `"empty"`} {
		if strings.Contains(out, key) {
			t.Errorf("output holds %s:\n%s", key, out)
		}
	}
}

// valuerOf is a slog.LogValuer resolving to its value.
type valuerOf slog.Value

func (v valuerOf) LogValue() slog.Value { return slog.Value(v) }

// A map value's property name or string value holding a match behind an escape, which the encoder
// writes, is redacted, as the decoded line holds the match.
func TestHandlerRedactsAMatchAnEscapeHidesInAMapValue(t *testing.T) {
	var buf bytes.Buffer
	h := newRedactingHandler(slog.NewJSONHandler(&buf, &slog.HandlerOptions{ReplaceAttr: noTime}), newRedactor(redaction.NewRedaction().Identity()), FormatJSON)
	slog.New(h).Info("m", "names", map[string]any{"\n123-45-6789": 1}, "values", map[string]any{"k": "\n123-45-6789"})
	if out := buf.String(); strings.Contains(out, "6789") {
		t.Errorf("output holds the number:\n%s", out)
	}
}

// A slog.Group attribute whose name an outer handler rewrites is replaced whole, so an inner
// handler that sees only the rewritten name does not write members it would withhold under the
// name as written.
func TestOuterHandlerReplacesAGroupAttributeWhoseNameItRewrites(t *testing.T) {
	var out, down bytes.Buffer
	inner, err := New(Options{Format: FormatJSON, Writer: &out, Redaction: redaction.NewRedaction().HTTP(),
		Downstream: []slog.Handler{slog.NewJSONHandler(&down, nil)}})
	if err != nil {
		t.Fatal(err)
	}
	outer := Wrap(inner.Handler(), HandlerOptions{Format: FormatJSON,
		Redaction: redaction.NewRedaction().Pattern("auth", regexp.MustCompile(`^Authorization$`), nil)})
	outer.InfoContext(t.Context(), "m", slog.Group("Authorization", "value", "opaque-cred"))
	for name, got := range map[string]string{"output": out.String(), "downstream": down.String()} {
		if strings.Contains(got, "opaque-cred") {
			t.Errorf("%s holds the credential:\n%s", name, got)
		}
		if want := `"[REDACTED]":"[REDACTED]"`; !strings.Contains(got, want) {
			t.Errorf("%s lacks %s:\n%s", name, want, got)
		}
	}
}

// emptyGroup resolves to a group with no attributes, which slog.Group and slog.GroupValue would drop
// before a handler sees it.
type emptyGroup struct{}

func (emptyGroup) LogValue() slog.Value { return slog.GroupValue() }

// An attribute whose name the handler rewrites and whose value resolves to an empty group is left
// empty, so it is dropped as slog drops every empty group, and its rewritten name is not written
// with a marker.
func TestHandlerDropsAnEmptyGroupAttributeWhoseNameItRewrites(t *testing.T) {
	var out bytes.Buffer
	l := Wrap(slog.NewJSONHandler(&out, nil), HandlerOptions{Format: FormatJSON,
		Redaction: redaction.NewRedaction().Pattern("auth", regexp.MustCompile(`^Authorization$`), nil)})
	l.InfoContext(t.Context(), "m", slog.Any("Authorization", emptyGroup{}))
	if got := out.String(); strings.Contains(got, "REDACTED") {
		t.Errorf("output writes the empty group:\n%s", got)
	}
}

// plainText writes its text through MarshalText, so the JSON handler encodes it as a JSON string.
type plainText string

func (p plainText) MarshalText() ([]byte, error) { return []byte(p), nil }

// A structured value under a key whose Strategy rewrites text is rewritten from its JSON form for
// FormatJSON: one that encodes as a JSON string is handed on as a string, an array as JSON, and an
// object as the key's marker. For FormatText it takes the key's marker.
func TestRedactorRewritesAStructuredValueUnderARewritingKey(t *testing.T) {
	r := newRedactor(redaction.NewRedaction().Add(redaction.NewRule(redaction.Name("authorization"), redaction.Partial("secret"))))
	for _, tt := range []struct {
		name   string
		v      any
		format Format
		kind   slog.Kind
		want   string
	}{
		{"string form", plainText("abcdefghij"), FormatJSON, slog.KindString, "ab*******j"},
		{"array form", []string{"abcdefghij"}, FormatJSON, slog.KindAny, `["ab*******j"]`},
		{"object form", map[string]string{"k": "abcdefghij"}, FormatJSON, slog.KindString, "[REDACTED:secret]"},
		{"text format", []string{"abcdefghij"}, FormatText, slog.KindString, "[REDACTED:secret]"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := r.attr(nil, slog.Any("authorization", tt.v), tt.format).Value
			if got.Kind() != tt.kind {
				t.Errorf("kind = %v, want %v", got.Kind(), tt.kind)
			}
			s := got.String()
			if raw, ok := got.Any().(json.RawMessage); ok {
				s = string(raw)
			}
			if s != tt.want {
				t.Errorf("value = %q, want %q", s, tt.want)
			}
		})
	}
}
