package anthropic

import (
	"errors"
	"strconv"
	"time"

	"go.vipengele.org/ai/conversational/core"
	"go.vipengele.org/ai/core"
	"go.vipengele.org/httpclient"
)

// New returns the model a settings string describes, sending through client and authenticating with apiKey.
// The keys are model, temperature, max_tokens, thinking and cache_ttl, each the option of the With method of
// its name:
//
//	model=claude-haiku-5-5;max_tokens=1024;cache_ttl=1h
//
// thinking is an integer budget, 0 turning thinking off as WithThinking(0) does, or the word adaptive for
// WithAdaptiveThinking; without it the provider's default for the model applies.
//
// The API key is never part of the settings. An error names the key at fault and never its value.
func New(client *httpclient.Client, apiKey, settings string) (conversational.Model, error) {
	set, err := ai.ParseSettings(settings)
	if err != nil {
		return nil, err
	}
	b := NewBuilder(client, apiKey)
	if v, ok := set.Take("model"); ok {
		b = b.WithModel(v)
	}
	if v, ok := set.Take("temperature"); ok {
		f, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return nil, badValue("temperature", "a number")
		}
		b = b.WithTemperature(f)
	}
	if v, ok := set.Take("max_tokens"); ok {
		n, err := strconv.Atoi(v)
		if err != nil {
			return nil, badValue("max_tokens", "an integer")
		}
		b = b.WithMaxTokens(n)
	}
	if v, ok := set.Take("thinking"); ok {
		if v == "adaptive" {
			b = b.WithAdaptiveThinking()
		} else {
			n, err := strconv.Atoi(v)
			if err != nil {
				return nil, badValue("thinking", `an integer or "adaptive"`)
			}
			b = b.WithThinking(n)
		}
	}
	if v, ok := set.Take("cache_ttl"); ok {
		d, err := time.ParseDuration(v)
		if err != nil {
			return nil, badValue("cache_ttl", "a duration")
		}
		b = b.WithCacheTTL(d)
	}
	if err := set.Unused(); err != nil {
		return nil, err
	}
	return b.Build()
}

func badValue(key, want string) error {
	return errors.New("anthropic: setting " + strconv.Quote(key) + " is not " + want)
}
