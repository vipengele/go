package anthropic

import (
	sdk "github.com/anthropics/anthropic-sdk-go"
)

// anthropicModel is a conversational.Model over the Anthropic Messages API.
type anthropicModel struct {
	settings settings
	client   sdk.Client
}

// String names the model id only: the SDK client holds the API key.
func (m *anthropicModel) String() string { return "anthropic.Model(" + m.settings.model + ")" }

// GoString is String, so %#v leaves out the API key too.
func (m *anthropicModel) GoString() string { return m.String() }
