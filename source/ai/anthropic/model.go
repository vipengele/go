package anthropic

import (
	"context"
	"errors"
	"iter"

	sdk "github.com/anthropics/anthropic-sdk-go"
	"go.vipengele.org/ai/conversational"
)

// anthropicModel is a conversational.Model over the Anthropic Messages API.
type anthropicModel struct {
	settings settings
	client   sdk.Client
}

// String names the model id only: the SDK client holds the API key.
func (m *anthropicModel) String() string { return "anthropic.Model(" + m.settings.model + ")" }

// Stream yields one conversational.Error of kind Other, whose cause is errUnsupported.
func (m *anthropicModel) Stream(context.Context, conversational.Request) iter.Seq2[conversational.Event, error] {
	return func(yield func(conversational.Event, error) bool) {
		yield(nil, &conversational.Error{Kind: conversational.Other, Err: errUnsupported})
	}
}

var errUnsupported = errors.New("anthropic: streaming is unavailable")
