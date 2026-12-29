package github

import (
	"reflect"
	"testing"
)

func TestLabels(t *testing.T) {
	c, requests := answering(t, `[
		{"id": 1, "name": "bug", "color": "f29513", "description": "Broken", "default": true},
		{"id": 2, "name": "later", "color": "ffffff", "description": null}
	]`)

	got, err := c.Labels(t.Context(), "o", "r", ListOptions{})
	if err != nil {
		t.Fatal(err)
	}

	want := []Label{{Name: "bug", Color: "f29513", Description: "Broken"}, {Name: "later", Color: "ffffff"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Labels() = %+v, want %+v", got, want)
	}

	wantRequest(t, requests, "GET /repos/o/r/labels?page=1&per_page=100")
}

func TestLabelsPastThePageLimitAreAnError(t *testing.T) {
	c, _ := answering(t, `[{"name": "bug"}]`, linkToNext)

	got, err := c.Labels(t.Context(), "o", "r", ListOptions{PageSize: 1, MaxPages: 1})
	wantPageLimit(t, len(got), err)
}
