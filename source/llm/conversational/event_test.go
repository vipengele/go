package conversational

import "testing"

func TestEventsAreSealed(t *testing.T) {
	var _ = []Event{MessageStart{}, BlockStart{}, BlockDelta{}, BlockStop{}, MessageStop{}}
	var _ = []Delta{TextDelta{}, ToolInputDelta{}, ReasoningDelta{}, OpaqueDelta{}}
}
