package ai

import (
	"encoding/json"
	"testing"
)

// A record embeds Usage as it is, so its JSON keys are part of the stored form.
func TestUsageJSON(t *testing.T) {
	got, err := json.Marshal(Usage{Input: 1, Output: 2, CacheRead: 3, CacheWrite: 4})
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"input":1,"output":2,"cache_read":3,"cache_write":4}`; string(got) != want {
		t.Errorf("Marshal = %s, want %s", got, want)
	}
}
