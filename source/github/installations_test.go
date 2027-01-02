package github

import (
	"reflect"
	"testing"
)

func TestInstallationRepositories(t *testing.T) {
	const repository = `{
		"id": 5000000000, "full_name": "o/r", "private": true, "archived": true, "default_branch": "trunk",
		"html_url": "https://github.com/o/r"
	}`

	c, requests := answering(t, `{"total_count": 1, "repository_selection": "selected", "repositories": [`+repository+`]}`)

	got, err := c.InstallationRepositories(t.Context(), ListOptions{})
	if err != nil {
		t.Fatal(err)
	}

	want := []InstallationRepository{{
		ID: 5000000000, FullName: "o/r", Private: true, Archived: true, DefaultBranch: "trunk",
		URL: "https://github.com/o/r",
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("InstallationRepositories() = %+v, want %+v", got, want)
	}

	wantRequest(t, requests, "GET /installation/repositories?page=1&per_page=100")

	c, _ = answering(t, `{"total_count": 2, "repositories": [`+repository+`]}`)
	got, err = c.InstallationRepositories(t.Context(), ListOptions{PageSize: 1, MaxPages: 1})
	wantPageLimit(t, len(got), err)
}
