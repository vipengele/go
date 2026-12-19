package anthropic

import (
	"context"
	"errors"
	"testing"

	"go.vipengele.org/ai/conversational"
)

func TestStreamYieldsOneError(t *testing.T) {
	c, _ := scriptedClient(t, nil)
	m := buildModel(t, c)
	n := 0
	for ev, err := range m.Stream(context.Background(), conversational.Request{}) {
		n++
		var ce *conversational.Error
		if ev != nil || !errors.As(err, &ce) || ce.Kind != conversational.Other {
			t.Errorf("got (%v, %v)", ev, err)
		}
	}
	if n != 1 {
		t.Errorf("yielded %d", n)
	}
}
