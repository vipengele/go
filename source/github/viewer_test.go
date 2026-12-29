package github

import "testing"

func TestViewer(t *testing.T) {
	c, requests := answering(t, `{"login": "octocat", "type": "User", "name": null, "email": null}`)

	got, err := c.Viewer(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if want := (Actor{Login: "octocat", Type: "User"}); *got != want {
		t.Errorf("Viewer() = %+v, want %+v", *got, want)
	}

	wantRequest(t, requests, "GET /user")
}
