package github

import (
	"net/http"
	"testing"
)

func TestUpdateIssue(t *testing.T) {
	title, body, state, reason, empty := "t", "b", "closed", "not_planned", ""

	for want, update := range map[string]IssueUpdate{
		`{"title":"t","body":"b","state":"closed","state_reason":"not_planned"}`: {
			Title: &title, Body: &body, State: &state, StateReason: &reason,
		},
		`{"body":""}`: {Body: &empty},
		`{}`:          {},
	} {
		c, requests := accepting(t, http.StatusOK, `{"id": 7, "number": 3}`)

		got, err := c.UpdateIssue(t.Context(), "o", "r", 3, update)
		if err != nil {
			t.Fatal(err)
		}

		if got.ID != 7 || got.Number != 3 {
			t.Errorf("UpdateIssue() = %+v", got)
		}

		wantRequest(t, requests, "PATCH /repos/o/r/issues/3 "+want)
	}
}
