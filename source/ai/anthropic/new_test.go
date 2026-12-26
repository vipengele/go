package anthropic

import (
	"strings"
	"testing"
	"time"
)

func TestNew(t *testing.T) {
	c, _ := scriptedClient(t, nil)
	m, err := New(c, testKey, "model=claude-haiku-5-5;max_tokens=1024;cache_ttl=1h")
	if err != nil {
		t.Fatal(err)
	}
	s := m.(*anthropicModel).settings
	if s.model != "claude-haiku-5-5" || s.maxTokens != 1024 || s.cacheTTL != time.Hour {
		t.Errorf("settings = %+v", s)
	}

	m, err = New(c, testKey, "model=m;max_tokens=4096;thinking=2048")
	if err != nil {
		t.Fatal(err)
	}
	if s := m.(*anthropicModel).settings; s.thinking != thinkingBudget || s.budget != 2048 || s.cacheTTL != cacheTTL5m {
		t.Errorf("settings = %+v", s)
	}

	m, err = New(c, testKey, "model=m;max_tokens=4096;thinking=adaptive")
	if err != nil {
		t.Fatal(err)
	}
	if s := m.(*anthropicModel).settings; s.thinking != thinkingAdaptive {
		t.Errorf("settings = %+v", s)
	}

	m, err = New(c, testKey, "model=m;max_tokens=4096;thinking=0;temperature=0.5")
	if err != nil {
		t.Fatal(err)
	}
	if s := m.(*anthropicModel).settings; s.thinking != thinkingOff {
		t.Errorf("settings = %+v", s)
	}

	m, err = New(c, testKey, "model=m;max_tokens=4096")
	if err != nil {
		t.Fatal(err)
	}
	if s := m.(*anthropicModel).settings; s.thinking != thinkingUnset {
		t.Errorf("settings = %+v", s)
	}

	m, err = New(c, testKey, "model=m;max_tokens=10;temperature=0.25")
	if err != nil {
		t.Fatal(err)
	}
	if s := m.(*anthropicModel).settings; s.temperature == nil || *s.temperature != 0.25 {
		t.Errorf("settings = %+v", s)
	}
}

func TestNewErrors(t *testing.T) {
	c, _ := scriptedClient(t, nil)
	const secret = "s3cr3t-value"
	tests := []struct {
		name     string
		key      string
		settings string
		want     string
	}{
		{"unknown key", testKey, "model=m;max_tokens=1;bogus=" + secret, `"bogus"`},
		{"duplicate key", testKey, "model=m;model=" + secret + ";max_tokens=1", `"model"`},
		{"bad temperature", testKey, "model=m;max_tokens=1;temperature=" + secret, `"temperature"`},
		{"nan temperature", testKey, "model=m;max_tokens=1;temperature=NaN", `"temperature"`},
		{"infinite temperature", testKey, "model=m;max_tokens=1;temperature=+Inf", `"temperature"`},
		{"negative temperature", testKey, "model=m;max_tokens=1;temperature=-0.1", `"temperature"`},
		{"high temperature", testKey, "model=m;max_tokens=1;temperature=1.5", `"temperature"`},
		{"bad max tokens", testKey, "model=m;max_tokens=" + secret, `"max_tokens"`},
		{"bad thinking", testKey, "model=m;max_tokens=1;thinking=" + secret, `"thinking"`},
		{"thinking word", testKey, "model=m;max_tokens=1;thinking=" + secret + "adaptive", `"thinking"`},
		{"duplicate thinking", testKey, "model=m;max_tokens=4096;thinking=adaptive;thinking=" + secret, `"thinking"`},
		{"adaptive thinking and temperature", testKey, "model=" + secret + ";max_tokens=2048;thinking=adaptive;temperature=1", `"temperature"`},
		{"bad cache ttl", testKey, "model=m;max_tokens=1;cache_ttl=" + secret, `"cache_ttl"`},
		{"cache ttl not allowed", testKey, "model=m;max_tokens=1;cache_ttl=" + secret + "s", `"cache_ttl"`},
		{"missing model", testKey, "max_tokens=1", `"model"`},
		{"missing max tokens", testKey, "model=" + secret, `"max_tokens"`},
		{"empty key", "", "model=" + secret + ";max_tokens=1", "API key"},
		{"thinking and temperature", testKey, "model=" + secret + ";max_tokens=2048;thinking=1024;temperature=1", `"temperature"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := New(c, tt.key, tt.settings)
			if err == nil {
				t.Fatal("no error")
			}
			msg := err.Error()
			if !strings.Contains(msg, tt.want) {
				t.Errorf("err = %q, want it to contain %s", msg, tt.want)
			}
			if strings.Contains(msg, secret) || strings.Contains(msg, testKey) {
				t.Errorf("err = %q leaks a value", msg)
			}
		})
	}
}

// A settings error is printed in full, so a caller reads which key is at fault.
func TestNewSettingsErrorText(t *testing.T) {
	c, _ := scriptedClient(t, nil)
	_, err := New(c, testKey, "model=m;max_tokens=10;nope=1")
	if want := `ai: invalid_request: settings: unknown keys "nope"`; err == nil || err.Error() != want {
		t.Fatalf("New() = %v, want %q", err, want)
	}
}
