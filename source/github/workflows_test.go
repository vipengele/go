package github

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.vipengele.org/commons/logging"
)

const workflowRunAnswer = `{
	"id": 5000000000, "workflow_id": 9, "name": "CI", "display_title": "Fix it",
	"path": ".github/workflows/ci.yml", "event": "push", "check_suite_id": 6000000000,
	"run_attempt": 2, "status": "completed", "conclusion": "failure",
	"html_url": "https://github.com/o/r/actions/runs/5000000000", "created_at": "2026-01-02T03:04:05Z"
}`

const queuedWorkflowRunAnswer = `{"id": 2, "name": null, "status": "queued", "conclusion": null}`

func wantedWorkflowRun() WorkflowRun {
	return WorkflowRun{
		ID: 5000000000, WorkflowID: 9, Name: "CI", DisplayTitle: "Fix it", Path: ".github/workflows/ci.yml",
		Event: "push", SuiteID: 6000000000, Attempt: 2, Status: "completed", Conclusion: "failure",
		URL: "https://github.com/o/r/actions/runs/5000000000", CreatedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
	}
}

func TestWorkflowRuns(t *testing.T) {
	for name, tc := range map[string]struct {
		workflow, headSHA, request string
	}{
		"all":         {"", "", "GET /repos/o/r/actions/runs?page=1&per_page="},
		"of a commit": {"", "a&b=c", "GET /repos/o/r/actions/runs?head_sha=a%26b%3Dc&page=1&per_page="},
		"of a workflow": {
			"a/b?.yml", "", "GET /repos/o/r/actions/workflows/a%2Fb%3F.yml/runs?page=1&per_page=",
		},
		"of a workflow and a commit": {
			"ci.yml", "abc", "GET /repos/o/r/actions/workflows/ci.yml/runs?head_sha=abc&page=1&per_page=",
		},
	} {
		t.Run(name, func(t *testing.T) {
			body := `{"total_count": 2, "workflow_runs": [` + workflowRunAnswer + `,` + queuedWorkflowRunAnswer + `]}`
			c, requests := answering(t, body)

			got, err := c.WorkflowRuns(t.Context(), "o", "r", tc.workflow, tc.headSHA, ListOptions{})
			if err != nil {
				t.Fatal(err)
			}

			want := []WorkflowRun{wantedWorkflowRun(), {ID: 2, Status: "queued"}}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("WorkflowRuns() = %+v, want %+v", got, want)
			}

			wantRequest(t, requests, tc.request+"100")

			c, _ = answering(t, `{"total_count": 2, "workflow_runs": [`+workflowRunAnswer+`]}`)
			got, err = c.WorkflowRuns(t.Context(), "o", "r", tc.workflow, tc.headSHA, ListOptions{PageSize: 1, MaxPages: 1})
			wantPageLimit(t, len(got), err)
		})
	}
}

// GitHub serves 1000 runs of a commit and ends the list there.
func TestWorkflowRunsAtGitHubsCapAreAnError(t *testing.T) {
	const runs = "/repos/o/r/actions/runs"

	for name, tc := range map[string]struct {
		workflow, headSHA string
		matching          int
		opts              ListOptions
		path              string
	}{
		"below the cap":                    {"", "abc", 999, ListOptions{}, ""},
		"at the cap":                       {"", "abc", 1000, ListOptions{}, runs},
		"past the cap":                     {"", "abc", 1500, ListOptions{}, runs},
		"past the cap and the page limit":  {"", "abc", 5000, ListOptions{}, runs},
		"past the cap with more pages":     {"", "abc", 5000, ListOptions{MaxPages: 100}, runs},
		"past the cap of a workflow":       {"ci.yml", "abc", 1500, ListOptions{}, "/repos/o/r/actions/workflows/ci.yml/runs"},
		"no commit":                        {"", "", 1500, ListOptions{}, ""},
		"no commit but a workflow is read": {"ci.yml", "", 1500, ListOptions{}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				served := tc.matching
				if r.URL.Query().Has("head_sha") {
					served = min(served, 1000)
				}

				page, _ := strconv.Atoi(r.URL.Query().Get("page"))
				size := max(0, min(100, served-(page-1)*100))
				if page*100 < served {
					w.Header().Set("Link", linkToNext)
				}

				items := strings.TrimSuffix(strings.Repeat("{},", size), ",")
				_, _ = fmt.Fprintf(w, `{"total_count": %d, "workflow_runs": [%s]}`, tc.matching, items)
			}))
			t.Cleanup(s.Close)

			c, err := NewReadClient("tool", "", WithAPIURL(s.URL), WithLogger(logging.Discard()))
			if err != nil {
				t.Fatal(err)
			}

			got, err := c.WorkflowRuns(t.Context(), "o", "r", tc.workflow, tc.headSHA, tc.opts)
			if tc.path == "" {
				if err != nil || len(got) != tc.matching {
					t.Errorf("%d runs, err = %v, want %d", len(got), err, tc.matching)
				}

				return
			}

			var incomplete *IncompleteListError

			want := IncompleteListError{Path: tc.path, Limit: 1000}
			if got != nil || !errors.As(err, &incomplete) || *incomplete != want {
				t.Errorf("%d runs, err = %v, want %+v", len(got), err, want)
			}
		})
	}
}

func TestWorkflowRun(t *testing.T) {
	c, requests := answering(t, workflowRunAnswer)

	got, err := c.WorkflowRun(t.Context(), "o", "r", 5000000000)
	if err != nil {
		t.Fatal(err)
	}

	if want := wantedWorkflowRun(); !reflect.DeepEqual(*got, want) {
		t.Errorf("WorkflowRun() = %+v, want %+v", *got, want)
	}

	wantRequest(t, requests, "GET /repos/o/r/actions/runs/5000000000")
}
