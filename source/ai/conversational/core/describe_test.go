package conversational_test

import (
	"context"
	"iter"
	"testing"

	"go.vipengele.org/ai/conversational/core"
)

type bareModel struct{}

func (bareModel) Stream(context.Context, conversational.Request) iter.Seq2[conversational.Event, error] {
	return nil
}

type describedModel struct{ bareModel }

func (describedModel) Describe() conversational.ModelDescription {
	return conversational.ModelDescription{Provider: "p", ID: "i", Settings: "a=1"}
}

func TestDescribe(t *testing.T) {
	got, ok := conversational.Describe(describedModel{})
	if !ok || got != (conversational.ModelDescription{Provider: "p", ID: "i", Settings: "a=1"}) {
		t.Errorf("Describe(describer) = %+v, %v", got, ok)
	}
	if got, ok := conversational.Describe(bareModel{}); ok || got != (conversational.ModelDescription{}) {
		t.Errorf("Describe(non-describer) = %+v, %v; want zero, false", got, ok)
	}
}
