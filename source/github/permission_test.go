package github

import "testing"

func TestPermission(t *testing.T) {
	c, requests := answering(t, `{"permission": "write", "role_name": "maintain", "user": null}`)

	got, err := c.Permission(t.Context(), "o", "r", "app/x[bot]")
	if err != nil {
		t.Fatal(err)
	}

	if want := (Permission{Permission: "write", RoleName: "maintain"}); *got != want {
		t.Errorf("Permission() = %+v, want %+v", *got, want)
	}

	wantRequest(t, requests, "GET /repos/o/r/collaborators/app%2Fx%5Bbot%5D/permission")
}
