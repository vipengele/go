package anthropic

import (
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"go.vipengele.org/httpclient"
)

func TestBuilderOptions(t *testing.T) {
	c, _ := scriptedClient(t, nil)
	base := NewBuilder(c, testKey).WithModel("m").WithMaxTokens(2048)
	temp := 0.5
	tests := []struct {
		name string
		b    *Builder
		want settings
	}{
		{"model", base, settings{model: "m", maxTokens: 2048, cacheTTL: cacheTTL5m}},
		{"temperature", base.WithTemperature(temp), settings{model: "m", maxTokens: 2048, temperature: &temp, cacheTTL: cacheTTL5m}},
		{"thinking", base.WithThinking(1024), settings{model: "m", maxTokens: 2048, thinking: thinkingBudget, budget: 1024, cacheTTL: cacheTTL5m}},
		{"thinking off", base.WithThinking(0), settings{model: "m", maxTokens: 2048, thinking: thinkingOff, cacheTTL: cacheTTL5m}},
		{"thinking off with temperature", base.WithThinking(0).WithTemperature(temp), settings{model: "m", maxTokens: 2048, thinking: thinkingOff, temperature: &temp, cacheTTL: cacheTTL5m}},
		{"adaptive thinking", base.WithAdaptiveThinking(), settings{model: "m", maxTokens: 2048, thinking: thinkingAdaptive, cacheTTL: cacheTTL5m}},
		{"adaptive replaces a budget", base.WithThinking(1024).WithAdaptiveThinking(), settings{model: "m", maxTokens: 2048, thinking: thinkingAdaptive, cacheTTL: cacheTTL5m}},
		{"cache ttl", base.WithCacheTTL(time.Hour), settings{model: "m", maxTokens: 2048, cacheTTL: time.Hour}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m, err := tt.b.Build()
			if err != nil {
				t.Fatal(err)
			}
			got := m.(*anthropicModel).settings
			if got.model != tt.want.model || got.maxTokens != tt.want.maxTokens || got.thinking != tt.want.thinking ||
				got.budget != tt.want.budget ||
				got.cacheTTL != tt.want.cacheTTL || (got.temperature == nil) != (tt.want.temperature == nil) ||
				(got.temperature != nil && *got.temperature != *tt.want.temperature) {
				t.Errorf("settings = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestBuilderIsImmutable(t *testing.T) {
	c, _ := scriptedClient(t, nil)
	base := NewBuilder(c, testKey).WithModel("a").WithMaxTokens(100)
	other := base.WithModel("b").WithMaxTokens(200)
	m1, err := base.Build()
	if err != nil {
		t.Fatal(err)
	}
	m2, err := other.Build()
	if err != nil {
		t.Fatal(err)
	}
	if s := m1.(*anthropicModel).settings; s.model != "a" || s.maxTokens != 100 {
		t.Errorf("base changed: %+v", s)
	}
	if s := m2.(*anthropicModel).settings; s.model != "b" || s.maxTokens != 200 {
		t.Errorf("derived: %+v", s)
	}

	budget := base.WithMaxTokens(4096).WithThinking(1024)
	adaptive := budget.WithAdaptiveThinking()
	m3, err := budget.Build()
	if err != nil {
		t.Fatal(err)
	}
	m4, err := adaptive.Build()
	if err != nil {
		t.Fatal(err)
	}
	if s := m1.(*anthropicModel).settings; s.thinking != thinkingUnset {
		t.Errorf("base changed: %+v", s)
	}
	if s := m3.(*anthropicModel).settings; s.thinking != thinkingBudget || s.budget != 1024 {
		t.Errorf("budget changed: %+v", s)
	}
	if s := m4.(*anthropicModel).settings; s.thinking != thinkingAdaptive || s.budget != 0 {
		t.Errorf("adaptive: %+v", s)
	}
}

func TestBuildErrors(t *testing.T) {
	c, _ := scriptedClient(t, nil)
	ok := func() *Builder { return NewBuilder(c, testKey).WithModel("m").WithMaxTokens(2048) }
	tests := []struct {
		name string
		b    *Builder
		want string
	}{
		{"nil client", NewBuilder((*httpclient.Client)(nil), testKey), "client"},
		{"empty key", NewBuilder(c, "").WithModel("m").WithMaxTokens(1), "API key"},
		{"no model", NewBuilder(c, testKey).WithMaxTokens(1), `"model"`},
		{"no max tokens", NewBuilder(c, testKey).WithModel("m"), `"max_tokens"`},
		{"thinking with temperature", ok().WithThinking(1024).WithTemperature(1), `"temperature"`},
		{"adaptive thinking with temperature", ok().WithAdaptiveThinking().WithTemperature(1), `"temperature"`},
		{"thinking too small", ok().WithThinking(1023), `"thinking"`},
		{"thinking negative", ok().WithThinking(-1), `"thinking"`},
		{"thinking not below max tokens", ok().WithThinking(2048), `"thinking"`},
		{"cache ttl", ok().WithCacheTTL(time.Minute), `"cache_ttl"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := tt.b.Build()
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want it to contain %s", err, tt.want)
			}
		})
	}
}

func TestStringsOmitTheKey(t *testing.T) {
	c, _ := scriptedClient(t, nil)
	b := NewBuilder(c, testKey).WithModel("m").WithMaxTokens(1)
	m, err := b.Build()
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{b.String(), (*b).String(), m.(*anthropicModel).String()} {
		if strings.Contains(s, testKey) {
			t.Errorf("%q contains the key", s)
		}
	}
	for _, v := range []any{b, *b, m} {
		for _, verb := range []string{"%v", "%+v", "%#v"} {
			if s := fmt.Sprintf(verb, v); strings.Contains(s, testKey) {
				t.Errorf("Sprintf(%q, %T) = %q contains the key", verb, v, s)
			}
		}
	}
}

func TestTemperatureRange(t *testing.T) {
	c, _ := scriptedClient(t, nil)
	base := NewBuilder(c, testKey).WithModel("m").WithMaxTokens(1)
	for _, temp := range []float64{math.NaN(), math.Inf(1), math.Inf(-1), -0.1, 1.5} {
		_, err := base.WithTemperature(temp).Build()
		if err == nil || err.Error() != `anthropic: setting "temperature" must be between 0 and 1` {
			t.Errorf("temperature %v: err = %v", temp, err)
		}
	}
	for _, temp := range []float64{0, 1} {
		if _, err := base.WithTemperature(temp).Build(); err != nil {
			t.Errorf("temperature %v: %v", temp, err)
		}
	}
}
