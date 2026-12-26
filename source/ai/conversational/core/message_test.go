package conversational

import "testing"

// A record stores the stop reason as it is, so every reason is distinct and none is the empty value.
func TestStopReasons(t *testing.T) {
	seen := map[StopReason]bool{}
	for _, s := range []StopReason{StopEndTurn, StopToolUse, StopMaxTokens, StopRefusal, StopPause} {
		if s == "" || seen[s] {
			t.Fatalf("stop reason %q is empty or repeated", s)
		}
		seen[s] = true
	}
}
