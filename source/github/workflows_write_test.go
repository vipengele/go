package github

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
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

// GitHub Enterprise Server 3.20 and earlier know only ref and inputs in the body of a dispatch and
// refuse any other key with a 400.
func TestADispatchWithNoRunDetailsIsAcceptedByAServerThatRefusesTheKey(t *testing.T) {
	var accepted []string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}

		if strings.Contains(string(body), "return_run_details") {
			w.WriteHeader(http.StatusBadRequest)
			return
		}

		accepted = append(accepted, string(body))

		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)

	c, err := NewClient("test", Token("t"), WithAPIURL(server.URL+"/api/v3"))
	if err != nil {
		t.Fatal(err)
	}

	got, err := c.DispatchWorkflow(t.Context(), "o", "r", "ci.yml",
		WorkflowDispatch{Ref: "main", Inputs: map[string]string{"k": "v"}, NoRunDetails: true})
	if err != nil || got != (DispatchedRun{}) {
		t.Errorf("DispatchWorkflow() = %+v, %v, want a zero run", got, err)
	}

	if want := `{"ref":"main","inputs":{"k":"v"}}`; len(accepted) != 1 || accepted[0] != want {
		t.Errorf("accepted bodies = %q, want only %s", accepted, want)
	}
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
