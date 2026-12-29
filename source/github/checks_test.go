package github

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"go.vipengele.org/commons/logging"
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

	wantRequests := []string{
		"GET /repos/o/r/commits/a%2Fb/check-runs?filter=latest&page=1&per_page=100",
		"GET /repos/o/r/commits/a%2Fb/check-suites?per_page=1",
	}
	if got := requests(); !slices.Equal(got, wantRequests) {
		t.Errorf("requests = %q, want %q", got, wantRequests)
	}
}

func TestACheckRunOfAnotherShapeIsAnErrorAndSetsNothing(t *testing.T) {
	got := CheckRun{Name: "kept"}
	err := json.Unmarshal([]byte(`{"name": "build", "app": "github-actions"}`), &got)

	var mismatch *json.UnmarshalTypeError
	if !errors.As(err, &mismatch) || got != (CheckRun{Name: "kept"}) {
		t.Errorf("Unmarshal() = %v with %+v, want a type error and an untouched run", err, got)
	}
}

func TestCheckRunsThatMayBeCutAreAnError(t *testing.T) {
	for suites, cut := range map[string]bool{
		`{"total_count": 999}`:  false,
		`{"total_count": 1000}`: true,
		`{"total_count": null}`: true,
		`{}`:                    true,
	} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/check-suites") {
				_, _ = io.WriteString(w, suites)
				return
			}

			_, _ = io.WriteString(w, `{"total_count": 1, "check_runs": [{"name": "build"}]}`)
		}))
		t.Cleanup(s.Close)

		c, err := NewReadClient("tool", "", WithAPIURL(s.URL), WithLogger(logging.Discard()))
		if err != nil {
			t.Fatal(err)
		}

		got, err := c.CheckRuns(t.Context(), "o", "r", "abc", ListOptions{})
		if cut && (err == nil || got != nil) {
			t.Errorf("%s: CheckRuns() = %+v, %v, want an error and no runs", suites, got, err)
		}

		var incomplete *IncompleteListError

		wantIncomplete := IncompleteListError{Path: "/repos/o/r/commits/abc/check-runs", Limit: 1000}
		if suites == `{"total_count": 1000}` && (!errors.As(err, &incomplete) || *incomplete != wantIncomplete) {
			t.Errorf("%s: err = %v, want %+v", suites, err, wantIncomplete)
		}

		if !cut && (err != nil || len(got) != 1) {
			t.Errorf("%s: CheckRuns() = %+v, %v, want the run", suites, got, err)
		}
	}
}

// The runs of a commit past the suite limit can also fall short of their total_count or need more
// than MaxPages pages; the limit is the reason a second read cannot help.
func TestCheckRunsPastTheSuiteLimitNameItWhateverElseFails(t *testing.T) {
	for name, runs := range map[string]string{
		"fewer runs than the total": `{"total_count": 1500, "check_runs": [{"name": "build"}]}`,
		"more pages than the limit": `{"total_count": 5000, "check_runs": [{"name": "build"}]}`,
	} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/check-suites") {
				_, _ = io.WriteString(w, `{"total_count": 1200}`)
				return
			}

			_, _ = io.WriteString(w, runs)
		}))
		t.Cleanup(s.Close)

		c, err := NewReadClient("tool", "", WithAPIURL(s.URL), WithLogger(logging.Discard()))
		if err != nil {
			t.Fatal(err)
		}

		got, err := c.CheckRuns(t.Context(), "o", "r", "abc", ListOptions{})

		var incomplete *IncompleteListError

		want := IncompleteListError{Path: "/repos/o/r/commits/abc/check-runs", Limit: 1000}
		if got != nil || !errors.As(err, &incomplete) || *incomplete != want {
			t.Errorf("%s: CheckRuns() = %+v, %v, want %+v", name, got, err, want)
		}
	}
}

func TestCheckRunsPastThePageLimitAreAnError(t *testing.T) {
	c, _ := answering(t, `{"total_count": 2, "check_runs": [{"name": "build"}]}`)

	got, err := c.CheckRuns(t.Context(), "o", "r", "abc", ListOptions{PageSize: 1, MaxPages: 1})
	wantPageLimit(t, len(got), err)
}
