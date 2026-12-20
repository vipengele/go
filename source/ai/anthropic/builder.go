package anthropic

import (
	"errors"
	"fmt"
	"time"

	sdk "github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
	"go.vipengele.org/ai/conversational/core"
	"go.vipengele.org/httpclient"
)

// The cache TTLs the Messages API accepts for a cache breakpoint.
const (
	cacheTTL5m = 5 * time.Minute
	cacheTTL1h = time.Hour
)

// minThinkingBudget is the smallest thinking budget the API accepts, in tokens.
const minThinkingBudget = 1024

// thinkingMode is how a request asks for extended thinking.
type thinkingMode int

const (
	// thinkingUnset sends no thinking field, so the model's own default applies.
	thinkingUnset thinkingMode = iota
	// thinkingOff sends thinking disabled.
	thinkingOff
	// thinkingBudget sends thinking enabled with the budget of settings.budget.
	thinkingBudget
	// thinkingAdaptive sends adaptive thinking: the model decides how much to think.
	thinkingAdaptive
)

// settings are the options of a model.
type settings struct {
	model       string
	temperature *float64
	maxTokens   int
	thinking    thinkingMode
	budget      int
	cacheTTL    time.Duration
}

// Builder holds the options of a model. It is immutable: each With method returns a new Builder and leaves
// the receiver as it was, so one base builds several models. The zero value is not usable; NewBuilder makes
// one.
type Builder struct {
	client *httpclient.Client
	apiKey string
	s      settings
}

// NewBuilder returns a Builder that sends through client and authenticates with apiKey. Build reports a nil
// client or an empty key.
func NewBuilder(client *httpclient.Client, apiKey string) *Builder {
	return &Builder{client: client, apiKey: apiKey}
}

// String lists the options and leaves out the API key.
func (b Builder) String() string {
	return fmt.Sprintf("anthropic.Builder(model=%q max_tokens=%d)", b.s.model, b.s.maxTokens)
}

// GoString is String, so %#v leaves out the API key too.
func (b Builder) GoString() string { return b.String() }

// WithModel sets the provider's model id, used verbatim.
func (b *Builder) WithModel(model string) *Builder {
	return b.with(func(s *settings) { s.model = model })
}

// WithTemperature sets the sampling temperature. It cannot be combined with a thinking budget or adaptive
// thinking.
func (b *Builder) WithTemperature(t float64) *Builder {
	return b.with(func(s *settings) { s.temperature = &t })
}

// WithMaxTokens sets the limit of generated tokens, thinking included.
func (b *Builder) WithMaxTokens(n int) *Builder { return b.with(func(s *settings) { s.maxTokens = n }) }

// WithThinking enables extended thinking with a budget of tokens. The budget is at least 1024 and below the
// max tokens. A budget of 0 turns thinking off explicitly, sending it disabled. Without WithThinking or
// WithAdaptiveThinking a request carries no thinking field, and the provider's default for the model
// applies. A model that thinks only adaptively refuses a budget.
func (b *Builder) WithThinking(budget int) *Builder {
	return b.with(func(s *settings) {
		s.thinking, s.budget = thinkingBudget, budget
		if budget == 0 {
			s.thinking = thinkingOff
		}
	})
}

// WithAdaptiveThinking enables adaptive thinking: the model decides whether and how much to think, within
// the max tokens. It replaces any budget WithThinking set, and cannot be combined with temperature.
func (b *Builder) WithAdaptiveThinking() *Builder {
	return b.with(func(s *settings) { s.thinking, s.budget = thinkingAdaptive, 0 })
}

// WithCacheTTL sets the lifetime of a prompt cache breakpoint: 5m, the default, or 1h. 0 selects the default.
func (b *Builder) WithCacheTTL(d time.Duration) *Builder {
	return b.with(func(s *settings) { s.cacheTTL = d })
}

func (b *Builder) with(set func(*settings)) *Builder {
	c := *b
	set(&c.s)
	return &c
}

// Build validates the options and returns the model. An error names the option and never its value, and
// never the API key.
func (b *Builder) Build() (conversational.Model, error) {
	if b.client == nil {
		return nil, errors.New("anthropic: client is nil")
	}
	if b.apiKey == "" {
		return nil, errors.New("anthropic: API key is empty")
	}
	if err := b.s.validate(); err != nil {
		return nil, err
	}
	s := b.s
	if s.cacheTTL == 0 {
		s.cacheTTL = cacheTTL5m
	}
	client := sdk.NewClient(
		option.WithoutEnvironmentDefaults(),
		option.WithAPIKey(b.apiKey),
		option.WithHTTPClient(doer{client: b.client}),
		option.WithMaxRetries(0),
	)
	return &anthropicModel{settings: s, client: client}, nil
}

func (s settings) validate() error {
	switch {
	case s.model == "":
		return errors.New(`anthropic: setting "model" is required`)
	case s.maxTokens <= 0:
		return errors.New(`anthropic: setting "max_tokens" is required and must be positive`)
	case s.cacheTTL != 0 && s.cacheTTL != cacheTTL5m && s.cacheTTL != cacheTTL1h:
		return errors.New(`anthropic: setting "cache_ttl" must be 5m or 1h`)
	case s.temperature != nil && !(*s.temperature >= 0 && *s.temperature <= 1):
		return errors.New(`anthropic: setting "temperature" must be between 0 and 1`)
	case (s.thinking == thinkingBudget || s.thinking == thinkingAdaptive) && s.temperature != nil:
		return errors.New(`anthropic: settings "thinking" and "temperature" cannot be combined`)
	case s.thinking == thinkingBudget && s.budget < minThinkingBudget:
		return errors.New(`anthropic: setting "thinking" must be at least 1024`)
	case s.thinking == thinkingBudget && s.budget >= s.maxTokens:
		return errors.New(`anthropic: setting "thinking" must be below "max_tokens"`)
	}
	return nil
}
