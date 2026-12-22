package anthropic

import (
	"strings"
	"testing"
	"time"

	"go.vipengele.org/ai/conversational/core"
)

func describe(t *testing.T, b *Builder) conversational.ModelDescription {
	t.Helper()
	m, err := b.Build()
	if err != nil {
		t.Fatal(err)
	}
	d, ok := conversational.Describe(m)
	if !ok {
		t.Fatal("model does not implement Describer")
	}
	return d
}

func TestDescribe(t *testing.T) {
	c, _ := scriptedClient(t, nil)
	base := NewBuilder(c, testKey).WithModel("m").WithMaxTokens(2048)

	got := describe(t, base.WithTemperature(0.5).WithCacheTTL(time.Hour))
	want := conversational.ModelDescription{Provider: "anthropic", ID: "m", Settings: "cache_ttl=1h;max_tokens=2048;temperature=0.5"}
	if got != want {
		t.Errorf("description = %+v, want %+v", got, want)
	}
	if a, b := describe(t, base), describe(t, NewBuilder(c, testKey).WithModel("m").WithMaxTokens(2048)); a != b {
		t.Errorf("same settings described %+v and %+v", a, b)
	}
	for name, b := range map[string]*Builder{
		"model":       base.WithModel("n"),
		"max tokens":  base.WithMaxTokens(4096),
		"temperature": base.WithTemperature(0.2),
		"thinking":    base.WithThinking(1024),
		"adaptive":    base.WithAdaptiveThinking(),
		"thinking 0":  base.WithThinking(0),
		"cache ttl":   base.WithCacheTTL(time.Hour),
	} {
		if describe(t, b) == describe(t, base) {
			t.Errorf("%s: description equals the base's", name)
		}
	}
}

func TestDescribeOmitsAPIKey(t *testing.T) {
	c, _ := scriptedClient(t, nil)
	d := describe(t, NewBuilder(c, "sk-ant-recognisable-secret").WithModel("m").WithMaxTokens(1))
	for _, s := range []string{d.Provider, d.ID, d.Settings} {
		if strings.Contains(s, "recognisable") {
			t.Errorf("description %q contains the API key", s)
		}
	}
}
