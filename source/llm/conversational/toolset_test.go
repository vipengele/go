package conversational

import (
	"encoding/json"
	"testing"
)

func TestToolSet(t *testing.T) {
	if n := len((ToolSet{}).Specs()); n != 0 {
		t.Fatalf("zero ToolSet has %d specs", n)
	}
	s := newToolSet(ToolSpec{Name: "a", schema: json.RawMessage(`{}`)}, ToolSpec{Name: "b"})
	got := s.Specs()
	if len(got) != 2 || got[0].Name != "a" || got[1].Name != "b" || string(got[0].Schema()) != `{}` {
		t.Fatalf("Specs() = %+v", got)
	}
}
