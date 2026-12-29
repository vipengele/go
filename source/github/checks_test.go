package github

import (
	"reflect"
	"testing"
)

func TestCheckRuns(t *testing.T) {
	c, requests := answering(t, `{"total_count": 2, "check_runs": [
		{"id": 1, "name": "build", "status": "completed", "conclusion": "success",
			"html_url": "https://github.com/o/r/runs/1", "details_url": "https://ci.example.com/1",
			"app": {"id": 3, "slug": "github-actions"}, "check_suite": {"id": 5000000000}},
		{"id": 2, "name": "lint", "status": "queued", "conclusion": null, "html_url": null,
			"details_url": null, "app": null, "check_suite": null}
	]}`)

	got, err := c.CheckRuns(t.Context(), "o", "r", "a/b", ListOptions{})
	if err != nil {
		t.Fatal(err)
	}

	want := []CheckRun{
		{
			Name: "build", Status: "completed", Conclusion: "success", URL: "https://github.com/o/r/runs/1",
			DetailsURL: "https://ci.example.com/1", AppSlug: "github-actions", SuiteID: 5000000000,
		},
		{Name: "lint", Status: "queued"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("CheckRuns() = %+v, want %+v", got, want)
	}

	wantRequest(t, requests, "GET /repos/o/r/commits/a%2Fb/check-runs?filter=latest&page=1&per_page=100")
}

func TestCheckRunsPastThePageLimitAreAnError(t *testing.T) {
	c, _ := answering(t, `{"total_count": 2, "check_runs": [{"name": "build"}]}`)

	got, err := c.CheckRuns(t.Context(), "o", "r", "abc", ListOptions{PageSize: 1, MaxPages: 1})
	wantPageLimit(t, len(got), err)
}
