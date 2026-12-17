package conversational

import (
	"errors"
	"strings"
	"testing"
)

func TestParseSettingsValues(t *testing.T) {
	st, err := ParseSettings(" a = 1 ; b=x=y;c=;d=2;; ")
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{"a": "1", "b": "x=y", "c": "", "d": "2"} {
		if got, ok := st.Take(key); !ok || got != want {
			t.Errorf("Take(%q) = %q, %v; want %q, true", key, got, ok, want)
		}
	}
	if _, ok := st.Take("missing"); ok {
		t.Error("Take of an absent key reported true")
	}
	if err := st.Unused(); err != nil {
		t.Errorf("Unused = %v; want nil", err)
	}
}

func TestParseSettingsEmpty(t *testing.T) {
	for _, s := range []string{"", ";", " ; ;"} {
		st, err := ParseSettings(s)
		if err != nil {
			t.Fatalf("ParseSettings(%q): %v", s, err)
		}
		if err := st.Unused(); err != nil {
			t.Errorf("ParseSettings(%q).Unused = %v", s, err)
		}
	}
}

func TestSettingsUnusedNamesSortedKeys(t *testing.T) {
	st, err := ParseSettings("z=1;a=2;m=3;taken=4")
	if err != nil {
		t.Fatal(err)
	}
	st.Take("taken")
	err = st.Unused()
	if err == nil {
		t.Fatal("Unused = nil")
	}
	if want := `"a", "m", "z"`; !strings.Contains(err.Error(), want) {
		t.Errorf("Unused = %q; want it to contain %s", err, want)
	}
	if strings.Contains(err.Error(), "taken") {
		t.Errorf("Unused = %q names a taken key", err)
	}
}

func TestParseSettingsErrors(t *testing.T) {
	const secret = "s3cr3t"
	for name, tc := range map[string]struct{ in, key string }{
		"duplicate key":      {"k=" + secret + ";k=" + secret, `"k"`},
		"empty key":          {"=" + secret, ""},
		"blank key":          {"a=1; =" + secret, ""},
		"key without =":      {"k", "segment 1 has no '='"},
		"fragment without =": {"a=1;;" + secret, "segment 2 has no '='"},
		"value with ;":       {"a=1;" + secret, "segment 2 has no '='"},
		"duplicate, later":   {"a=1;b=" + secret + ";a=2", `"a"`},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ParseSettings(tc.in)
			var e *Error
			if !errors.As(err, &e) || e.Kind != InvalidRequest {
				t.Fatalf("err = %v; want *Error of Kind InvalidRequest", err)
			}
			if strings.Contains(err.Error(), secret) {
				t.Errorf("error %q contains the value", err)
			}
			if !strings.Contains(err.Error(), tc.key) {
				t.Errorf("error %q does not name the key %s", err, tc.key)
			}
		})
	}
}

func TestSettingsUnusedErrorHoldsNoValue(t *testing.T) {
	st, err := ParseSettings("k=s3cr3t")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Unused(); err == nil || strings.Contains(err.Error(), "s3cr3t") {
		t.Errorf("Unused = %v; want an error without the value", err)
	}
}

func TestSettingsErrorsEscapeKeys(t *testing.T) {
	_, err := ParseSettings("a\nb=1;a\nb=2")
	if err == nil || strings.Contains(err.Error(), "\n") || !strings.Contains(err.Error(), `"a\nb"`) {
		t.Errorf("duplicate key error = %q; want the key escaped", err)
	}
	st, err := ParseSettings("a\nb=1")
	if err != nil {
		t.Fatal(err)
	}
	err = st.Unused()
	if err == nil || strings.Contains(err.Error(), "\n") || !strings.Contains(err.Error(), `"a\nb"`) {
		t.Errorf("Unused = %q; want the key escaped", err)
	}
}
