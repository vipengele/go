package anthropic

import (
	"strconv"
	"strings"

	"go.vipengele.org/ai/conversational/core"
)

// Describe describes the model from its settings alone, never the client or the API key. The settings use
// the keys of the settings string, sorted. cache_ttl and max_tokens carry their effective values, and
// temperature and thinking are left out when not set.
func (m *anthropicModel) Describe() conversational.ModelDescription {
	s := m.settings
	var kv []string
	if s.cacheTTL != 0 {
		ttl := "5m"
		if s.cacheTTL == cacheTTL1h {
			ttl = "1h"
		}
		kv = append(kv, "cache_ttl="+ttl)
	}
	kv = append(kv, "max_tokens="+strconv.Itoa(s.maxTokens))
	if s.temperature != nil {
		kv = append(kv, "temperature="+strconv.FormatFloat(*s.temperature, 'g', -1, 64))
	}
	switch s.thinking {
	case thinkingOff:
		kv = append(kv, "thinking=0")
	case thinkingBudget:
		kv = append(kv, "thinking="+strconv.Itoa(s.budget))
	case thinkingAdaptive:
		kv = append(kv, "thinking=adaptive")
	}
	return conversational.ModelDescription{Provider: "anthropic", ID: s.model, Settings: strings.Join(kv, ";")}
}
