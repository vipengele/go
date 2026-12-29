package github

import (
	"net/http"
	"testing"
)

func TestDispatchWorkflow(t *testing.T) {
	c, requests := accepting(t, http.StatusOK, `{"workflow_run_id": 7, "run_url": "api", "html_url": "u"}`)

	got, err := c.DispatchWorkflow(t.Context(), "o", "r", "a b/c?.yml",
		WorkflowDispatch{Ref: "main", Inputs: map[string]string{"k": "v"}})
	if err != nil {
		t.Fatal(err)
	}

	if want := (DispatchedRun{ID: 7, URL: "u"}); got != want {
		t.Errorf("DispatchWorkflow() = %+v, want %+v", got, want)
	}

	wantRequest(t, requests, `POST /repos/o/r/actions/workflows/a%20b%2Fc%3F.yml/dispatches `+
		`{"ref":"main","inputs":{"k":"v"},"return_run_details":true}`)
}

func TestADispatchAnsweredWithNoRunIsAZeroRun(t *testing.T) {
	c, requests := accepting(t, http.StatusNoContent, "")

	got, err := c.DispatchWorkflow(t.Context(), "o", "r", "ci.yml", WorkflowDispatch{Ref: "main"})
	if err != nil || got != (DispatchedRun{}) {
		t.Errorf("DispatchWorkflow() = %+v, %v, want a zero run", got, err)
	}

	wantRequest(t, requests,
		`POST /repos/o/r/actions/workflows/ci.yml/dispatches {"ref":"main","return_run_details":true}`)
}

func TestADispatchWhoseAnswerIsNotJSONIsAnError(t *testing.T) {
	c, _ := accepting(t, http.StatusOK, `[`)

	if _, err := c.DispatchWorkflow(t.Context(), "o", "r", "ci.yml", WorkflowDispatch{Ref: "main"}); err == nil {
		t.Error("DispatchWorkflow() = nil error")
	}
}

func TestAWorkflowThatIsADotSegmentIsNotDispatched(t *testing.T) {
	c, requests := accepting(t, http.StatusNoContent, "")

	for _, workflow := range []string{"", ".", ".."} {
		if _, err := c.DispatchWorkflow(t.Context(), "o", "r", workflow, WorkflowDispatch{Ref: "main"}); err == nil {
			t.Errorf("DispatchWorkflow(%q) = nil error", workflow)
		}
	}

	if got := requests(); len(got) != 0 {
		t.Errorf("requests = %q, want none", got)
	}
}
