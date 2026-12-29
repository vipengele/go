package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"go.vipengele.org/github/internal/rest"
)

// A WorkflowDispatch is a run to ask of a workflow. Ref is the branch or tag it runs on.
//
// NoRunDetails leaves return_run_details out of the request, which otherwise asks GitHub to name the run
// it starts. GitHub Enterprise Server 3.20 and earlier refuse that key with a 400, so a dispatch there
// needs NoRunDetails. GitHub.com and later servers do not.
type WorkflowDispatch struct {
	Ref    string            `json:"ref"`
	Inputs map[string]string `json:"inputs,omitempty"`

	NoRunDetails bool `json:"-"`
}

// A DispatchedRun is the run a WorkflowDispatch starts, with the address of its page.
type DispatchedRun struct {
	ID  int64  `json:"workflow_run_id"`
	URL string `json:"html_url"`
}

// DispatchWorkflow starts a run of workflow, the file name of a workflow such as ci.yml. The run is
// zero when the answer names none, as the 204 to a dispatch with NoRunDetails does. An error in reading
// the answer does not undo the dispatch.
func (w writes) DispatchWorkflow(ctx context.Context, owner, repo, workflow string, dispatch WorkflowDispatch) (DispatchedRun, error) {
	segment, err := pathSegment("workflow", workflow)
	if err != nil {
		return DispatchedRun{}, err
	}

	path := repoPath(owner, repo, "actions/workflows/"+segment+"/dispatches")

	resp, err := w.rest.Write(ctx, rest.Request{Method: http.MethodPost, Path: path, Body: struct {
		WorkflowDispatch
		ReturnRunDetails bool `json:"return_run_details,omitempty"`
	}{dispatch, !dispatch.NoRunDetails}})
	if err != nil || len(resp.Body) == 0 {
		return DispatchedRun{}, err
	}

	var run DispatchedRun
	if err := json.Unmarshal(resp.Body, &run); err != nil {
		return DispatchedRun{}, fmt.Errorf("github: %s %s: %w", http.MethodPost, path, err)
	}

	return run, nil
}
