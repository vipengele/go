package storetest

import (
	"encoding/json"
	"testing"
)

func TestOversizedIsOneBytePastTheLimit(t *testing.T) {
	got := oversized(10)
	if len(got) != 11 || !json.Valid(got) {
		t.Errorf("oversized(10) = %s, want valid JSON of 11 bytes", got)
	}
}
