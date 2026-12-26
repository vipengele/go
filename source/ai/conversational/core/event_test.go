package conversational

import (
	"reflect"
	"testing"

	"go.vipengele.org/ai/core"
)

type foreignEvent struct{}

func (foreignEvent) event() {}

func TestEventsAreSealed(t *testing.T) {
	for _, typ := range []reflect.Type{reflect.TypeFor[Event](), reflect.TypeFor[Delta]()} {
		if typ.NumMethod() != 1 || typ.Method(0).PkgPath == "" {
			t.Errorf("%s must have exactly one unexported method", typ)
		}
	}
}

func TestAccumulatorRejectsUnknownEvent(t *testing.T) {
	var acc Accumulator
	if err := acc.Add(MessageStart{Role: ai.RoleAssistant}); err != nil {
		t.Fatal(err)
	}
	if err := acc.Add(foreignEvent{}); err == nil {
		t.Error("want an error for an unknown event type")
	}
}
