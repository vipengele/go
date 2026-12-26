package ai

import "testing"

// A record stores the role as it is, so its text is part of the stored form.
func TestRoleText(t *testing.T) {
	if RoleUser != "user" || RoleAssistant != "assistant" {
		t.Errorf("roles = %q, %q; want user, assistant", RoleUser, RoleAssistant)
	}
}
