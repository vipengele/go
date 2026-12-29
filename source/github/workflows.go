package github

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"go.vipengele.org/github/internal/rest"
)

// maxFilteredWorkflowRuns is the most runs GitHub answers to a list that head_sha filters.
const maxFilteredWorkflowRuns = 1000

// A WorkflowRun is a run of an Actions workflow. Path is the workflow's file and SuiteID the check
// suite of the run. Conclusion is empty until the run completes.
type WorkflowRun struct {
	ID           int64     `json:"id"`
	WorkflowID   int64     `json:"workflow_id"`
	Name         string    `json:"name"`
	DisplayTitle string    `json:"display_title"`
	Path         string    `json:"path"`
	Event        string    `json:"event"`
	SuiteID      int64     `json:"check_suite_id"`
	Attempt      int       `json:"run_attempt"`
	Status       string    `json:"status"`
	Conclusion   string    `json:"conclusion"`
	URL          string    `json:"html_url"`
	CreatedAt    time.Time `json:"created_at"`
}

// WorkflowRuns lists workflow runs of the repository. workflow is the file name of a workflow, such
// as ci.yml, and limits the list to its runs; headSHA limits it to the runs of that commit. An empty
// one does not limit. GitHub answers 1000 runs of a commit at most, so a list with a headSHA whose
// total_count is 1000 or more is an *IncompleteListError with that Limit: it may be cut. A list with no
// headSHA has no such limit, and one of more than 4000 runs needs a larger MaxPages than the default.
func (r reads) WorkflowRuns(ctx context.Context, owner, repo, workflow, headSHA string, opts ListOptions) ([]WorkflowRun, error) {
	suffix := "actions/runs"
	if workflow != "" {
		suffix = "actions/workflows/" + url.PathEscape(workflow) + "/runs"
	}

	path := repoPath(owner, repo, suffix)
	if headSHA == "" {
		return listWrapped[WorkflowRun](ctx, r.rest, path, "workflow_runs", opts)
	}

	request := rest.Request{Method: http.MethodGet, Path: path, Query: url.Values{"head_sha": {headSHA}}}

	return rest.ListWrappedCapped[WorkflowRun](ctx, r.rest, request, "workflow_runs", rest.Cap{Limit: maxFilteredWorkflowRuns}, opts)
}

// WorkflowRun reads the workflow run of id.
func (r reads) WorkflowRun(ctx context.Context, owner, repo string, id int64) (*WorkflowRun, error) {
	return get[WorkflowRun](ctx, r.rest, repoPath(owner, repo, "actions/runs/"+strconv.FormatInt(id, 10)))
}
