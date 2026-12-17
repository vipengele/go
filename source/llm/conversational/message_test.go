package conversational

import "testing"

func TestVocabulary(t *testing.T) {
	// Every role and stop reason is distinct, and none is the empty value.
	if RoleUser == "" || RoleAssistant == "" || RoleUser == RoleAssistant {
		t.Fatal("roles must be distinct and non-empty")
	}
	seen := map[StopReason]bool{}
	for _, s := range []StopReason{StopEndTurn, StopToolUse, StopMaxTokens, StopRefusal, StopPause} {
		if s == "" || seen[s] {
			t.Fatalf("stop reason %q is empty or repeated", s)
		}
		seen[s] = true
	}
}
