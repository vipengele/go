package github

import (
	"errors"
	"net/http"
	"testing"
)

const (
	labelAnswer = `{"id": 7, "url": "u", "name": "n"}`
	// awkwardLabel holds what would end or split a segment of a path if it were not escaped.
	awkwardLabel   = "a b/c?d#e"
	awkwardSegment = "a%20b%2Fc%3Fd%23e"
)

func TestCreateLabel(t *testing.T) {
	for want, label := range map[string]NewLabel{
		`{"name":"n","color":"ff0000","description":"d"}`: {Name: "n", Color: "ff0000", Description: "d"},
		`{"name":"n"}`: {Name: "n"},
	} {
		c, requests := accepting(t, http.StatusCreated, labelAnswer)

		got, err := c.CreateLabel(t.Context(), "o", "r", label)
		if err != nil {
			t.Fatal(err)
		}

		if got.ID != 7 || got.URL != "u" || got.Name != "n" {
			t.Errorf("CreateLabel() = %+v", got)
		}

		wantRequest(t, requests, "POST /repos/o/r/labels "+want)
	}
}

func TestUpdateLabel(t *testing.T) {
	for want, update := range map[string]LabelUpdate{
		`{"new_name":"n","color":"ff0000","description":"d"}`: {NewName: "n", Color: "ff0000", Description: "d"},
		`{}`: {},
	} {
		c, requests := accepting(t, http.StatusOK, labelAnswer)

		got, err := c.UpdateLabel(t.Context(), "o", "r", awkwardLabel, update)
		if err != nil {
			t.Fatal(err)
		}

		if got.ID != 7 || got.URL != "u" {
			t.Errorf("UpdateLabel() = %+v", got)
		}

		wantRequest(t, requests, "PATCH /repos/o/r/labels/"+awkwardSegment+" "+want)
	}
}

func TestDeleteLabel(t *testing.T) {
	c, requests := accepting(t, http.StatusNoContent, "")

	if err := c.DeleteLabel(t.Context(), "o", "r", awkwardLabel); err != nil {
		t.Fatal(err)
	}

	wantRequest(t, requests, "DELETE /repos/o/r/labels/"+awkwardSegment)
}

func TestAddLabels(t *testing.T) {
	c, requests := accepting(t, http.StatusOK, "["+labelAnswer+"]")

	got, err := c.AddLabels(t.Context(), "o", "r", 3, []string{"a b/c", "d"})
	if err != nil {
		t.Fatal(err)
	}

	if len(got) != 1 || got[0].ID != 7 || got[0].URL != "u" {
		t.Errorf("AddLabels() = %+v", got)
	}

	wantRequest(t, requests, `POST /repos/o/r/issues/3/labels {"labels":["a b/c","d"]}`)
}

func TestAddingNoLabelIsAnErrorAndSendsNothing(t *testing.T) {
	c, requests := accepting(t, http.StatusOK, "[]")

	for _, labels := range [][]string{nil, {}} {
		if _, err := c.AddLabels(t.Context(), "o", "r", 3, labels); err == nil {
			t.Errorf("AddLabels(%#v) = nil error", labels)
		}
	}

	if got := requests(); len(got) != 0 {
		t.Errorf("requests = %q, want none", got)
	}
}

func TestRemoveLabel(t *testing.T) {
	c, requests := accepting(t, http.StatusOK, "[]")

	if err := c.RemoveLabel(t.Context(), "o", "r", 3, awkwardLabel); err != nil {
		t.Fatal(err)
	}

	wantRequest(t, requests, "DELETE /repos/o/r/issues/3/labels/"+awkwardSegment)
}

func TestDeletingOrRemovingALabelThatIsNotThereIsNotFound(t *testing.T) {
	c, _ := accepting(t, http.StatusNotFound, `{"message": "Not Found"}`)

	if err := c.DeleteLabel(t.Context(), "o", "r", "n"); !errors.Is(err, ErrNotFound) {
		t.Errorf("DeleteLabel() error = %v, want ErrNotFound", err)
	}

	if err := c.RemoveLabel(t.Context(), "o", "r", 3, "n"); !errors.Is(err, ErrNotFound) {
		t.Errorf("RemoveLabel() error = %v, want ErrNotFound", err)
	}
}

func TestALabelNameThatIsADotSegmentIsNotSent(t *testing.T) {
	c, requests := accepting(t, http.StatusOK, labelAnswer)

	for _, name := range []string{"", ".", ".."} {
		if _, err := c.UpdateLabel(t.Context(), "o", "r", name, LabelUpdate{Color: "ff0000"}); err == nil {
			t.Errorf("UpdateLabel(%q) = nil error", name)
		}

		if err := c.DeleteLabel(t.Context(), "o", "r", name); err == nil {
			t.Errorf("DeleteLabel(%q) = nil error", name)
		}

		if err := c.RemoveLabel(t.Context(), "o", "r", 3, name); err == nil {
			t.Errorf("RemoveLabel(%q) = nil error", name)
		}
	}

	if got := requests(); len(got) != 0 {
		t.Errorf("requests = %q, want none", got)
	}
}

func TestPathSegmentOfAnEmptyValueIsEmptyAndAnError(t *testing.T) {
	got, err := pathSegment("label name", "")
	if got != "" || err == nil {
		t.Errorf("pathSegment(\"\") = %q, %v, want \"\" and an error", got, err)
	}
}
