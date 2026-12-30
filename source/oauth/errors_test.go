package oauth_test

import (
	"testing"

	"go.vipengele.org/oauth"
)

func TestAnAuthorizationErrorNamesItsCode(t *testing.T) {
	const text = "oauth: the provider did not authorize the sign-in"

	for code, want := range map[string]string{"": text, "access_denied": text + ": access_denied"} {
		if got := (&oauth.AuthorizationError{Code: code}).Error(); got != want {
			t.Errorf("Error() with the code %q = %q, want %q", code, got, want)
		}
	}
}
