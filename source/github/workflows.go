package github

import (
	"context"
	"net/url"
	"strconv"
	"time"
)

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
// one does not limit. GitHub answers 1000 runs at most to a filtered list, and one that matches more
// is an error: a *PageLimitError when it also needs more than MaxPages pages, which a larger
// MaxPages does not cure. An unfiltered list of more than 4000 runs needs a larger MaxPages than
// the default.
func (r reads) WorkflowRuns(ctx context.Context, owner, repo, workflow, headSHA string, opts ListOptions) ([]WorkflowRun, error) {
	suffix := "actions/runs"
	if workflow != "" {
		suffix = "actions/workflows/" + url.PathEscape(workflow) + "/runs"
	}

	if headSHA != "" {
		suffix += "?" + url.Values{"head_sha": {headSHA}}.Encode()
	}

	return listWrapped[WorkflowRun](ctx, r.rest, repoPath(owner, repo, suffix), "workflow_runs", opts)
}

// WorkflowRun reads the workflow run of id.
func (r reads) WorkflowRun(ctx context.Context, owner, repo string, id int64) (*WorkflowRun, error) {
	return get[WorkflowRun](ctx, r.rest, repoPath(owner, repo, "actions/runs/"+strconv.FormatInt(id, 10)))
}
