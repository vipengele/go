package ai_test

import (
	"testing"

	"go.vipengele.org/ai/core"
)

type describedModel struct{}

func (describedModel) Describe() ai.ModelDescription {
	return ai.ModelDescription{Provider: "p", ID: "i", Settings: "a=1"}
}

func TestDescribe(t *testing.T) {
	got, ok := ai.Describe(describedModel{})
	if !ok || got != (ai.ModelDescription{Provider: "p", ID: "i", Settings: "a=1"}) {
		t.Errorf("Describe(describer) = %+v, %v", got, ok)
	}
	for _, v := range []any{struct{}{}, nil} {
		if got, ok := ai.Describe(v); ok || got != (ai.ModelDescription{}) {
			t.Errorf("Describe(%#v) = %+v, %v; want zero, false", v, got, ok)
		}
	}
}
