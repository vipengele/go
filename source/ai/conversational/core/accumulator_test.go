package conversational

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"go.vipengele.org/ai/core"
)

func fold(t *testing.T, evs ...Event) (*Accumulator, error) {
	t.Helper()
	var a Accumulator
	for _, ev := range evs {
		if err := a.Add(ev); err != nil {
			return &a, err
		}
	}
	return &a, nil
}

func TestAccumulatorTextThenToolUse(t *testing.T) {
	a, err := fold(t,
		MessageStart{Role: ai.RoleAssistant, Usage: ai.Usage{Input: 10}},
		BlockStart{0, ai.Text{}},
		BlockDelta{0, TextDelta{"Hel"}},
		BlockDelta{0, TextDelta{"lo"}},
		BlockStop{0},
		BlockStart{1, ai.ToolUse{ID: "t1", Name: "add"}},
		BlockDelta{1, ToolInputDelta{`{"a":`}},
		BlockDelta{1, ToolInputDelta{` 1,`}},
		BlockDelta{1, ToolInputDelta{`"b":2}`}},
		BlockStop{1},
		MessageStop{Stop: StopToolUse, Usage: ai.Usage{Input: 10, Output: 5}},
	)
	if err != nil {
		t.Fatal(err)
	}
	want := &Response{
		Message: ai.Message{Role: ai.RoleAssistant, Content: []ai.Content{
			ai.Text{Text: "Hello"},
			ai.ToolUse{ID: "t1", Name: "add", Input: json.RawMessage(`{"a": 1,"b":2}`)},
		}},
		Stop:  StopToolUse,
		Usage: ai.Usage{Input: 10, Output: 5},
	}
	if got := a.Response(); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestAccumulatorReasoningOpaque(t *testing.T) {
	a, err := fold(t,
		MessageStart{Role: ai.RoleAssistant},
		BlockStart{0, ai.Reasoning{}},
		BlockDelta{0, ReasoningDelta{"think"}},
		BlockDelta{0, ReasoningDelta{"ing"}},
		BlockDelta{0, OpaqueDelta{[]byte{1, 2}}},
		BlockDelta{0, OpaqueDelta{[]byte{3}}},
		BlockStop{0},
		MessageStop{Stop: StopEndTurn},
	)
	if err != nil {
		t.Fatal(err)
	}
	want := ai.Reasoning{Text: "thinking", Opaque: []byte{1, 2, 3}}
	if got := a.Response().Message.Content[0]; !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestAccumulatorReasoningOpaqueLeavesCallerArray(t *testing.T) {
	backing := []byte{1, 9}
	a, err := fold(t,
		MessageStart{Role: ai.RoleAssistant},
		BlockStart{0, ai.Reasoning{Opaque: backing[:1]}},
		BlockDelta{0, OpaqueDelta{[]byte{2}}},
		BlockStop{0},
	)
	if err != nil {
		t.Fatal(err)
	}
	if got := a.Response().Message.Content[0]; !reflect.DeepEqual(got, ai.Reasoning{Opaque: []byte{1, 2}}) {
		t.Errorf("content = %+v, want the opaque bytes 1 and 2", got)
	}
	if backing[1] != 9 {
		t.Errorf("caller's backing array overwritten: %v", backing)
	}
}

func TestAccumulatorUsageFallsBackToMessageStart(t *testing.T) {
	a, err := fold(t, MessageStart{Role: ai.RoleAssistant, Usage: ai.Usage{Input: 3}})
	if err != nil || a.Response().Usage.Input != 3 {
		t.Errorf("usage = %+v, err = %v", a.Response().Usage, err)
	}
}

func TestAccumulatorToolInput(t *testing.T) {
	run := func(parts ...string) (ai.Content, error) {
		evs := []Event{MessageStart{Role: ai.RoleAssistant}, BlockStart{0, ai.ToolUse{ID: "t"}}}
		for _, p := range parts {
			evs = append(evs, BlockDelta{0, ToolInputDelta{p}})
		}
		a, err := fold(t, append(evs, BlockStop{0})...)
		if err != nil {
			return nil, err
		}
		return a.Response().Message.Content[0], nil
	}
	c, err := run()
	if err != nil || string(c.(ai.ToolUse).Input) != "{}" {
		t.Errorf("empty input = %v, %v", c, err)
	}
	c, err = run("  ")
	if err != nil || string(c.(ai.ToolUse).Input) != "{}" {
		t.Errorf("blank input = %v, %v", c, err)
	}
	_, err = run(`{"secret":`)
	var e *ai.Error
	if !errors.As(err, &e) || e.Kind != ai.Other || strings.Contains(err.Error(), "secret") {
		t.Errorf("invalid input err = %v", err)
	}
}

func TestAccumulatorOutOfOrder(t *testing.T) {
	start := MessageStart{Role: ai.RoleAssistant}
	cases := map[string][]Event{
		"event before start":           {BlockStart{0, ai.Text{}}},
		"second start":                 {start, start},
		"delta for unknown block":      {start, BlockDelta{0, TextDelta{"x"}}},
		"stop for unknown block":       {start, BlockStop{3}},
		"block started twice":          {start, BlockStart{0, ai.Text{}}, BlockStart{0, ai.Text{}}},
		"restart a closed block":       {start, BlockStart{0, ai.Text{}}, BlockStop{0}, BlockStart{0, ai.Text{}}},
		"delta of the wrong type":      {start, BlockStart{0, ai.Text{}}, BlockDelta{0, ToolInputDelta{"{}"}}},
		"opaque delta on text":         {start, BlockStart{0, ai.Text{}}, BlockDelta{0, OpaqueDelta{nil}}},
		"unsupported block content":    {start, BlockStart{0, ai.Image{}}},
		"event after stop":             {start, MessageStop{Stop: StopEndTurn}, BlockStart{0, ai.Text{}}},
		"stop with open block":         {start, BlockStart{0, ai.Text{}}, MessageStop{Stop: StopEndTurn}},
		"nil event":                    {start, nil},
		"tool use starting with input": {start, BlockStart{0, ai.ToolUse{ID: "t", Input: json.RawMessage(`{}`)}}},
	}
	for name, evs := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := fold(t, evs...)
			var e *ai.Error
			if !errors.As(err, &e) || e.Kind != ai.Other {
				t.Errorf("err = %v, want *Error of kind Other", err)
			}
		})
	}
}

func TestAccumulatorMessageStopChecks(t *testing.T) {
	for name, stop := range map[string]MessageStop{
		"no stop reason":        {},
		"tool-use with no tool": {Stop: StopToolUse},
	} {
		a, err := fold(t, MessageStart{Role: ai.RoleAssistant}, stop)
		if err == nil || a.done {
			t.Errorf("%s: err = %v, done = %v", name, err, a.done)
		}
	}
}

func TestAccumulatorSizeLimit(t *testing.T) {
	a := Accumulator{limit: blockOverhead + deltaOverhead + 4}
	for _, ev := range []Event{
		MessageStart{Role: ai.RoleAssistant},
		BlockStart{0, ai.Text{}},
		BlockDelta{0, TextDelta{"abcd"}},
	} {
		if err := a.Add(ev); err != nil {
			t.Fatal(err)
		}
	}
	err := a.Add(BlockDelta{0, TextDelta{"e"}})
	if err == nil || !strings.Contains(err.Error(), "size limit at block 0") || strings.Contains(err.Error(), "abcd") {
		t.Fatalf("err = %v", err)
	}
}

func TestAccumulatorEmptyDeltasReachTheSizeLimit(t *testing.T) {
	a := Accumulator{limit: blockOverhead + 3}
	for _, ev := range []Event{MessageStart{Role: ai.RoleAssistant}, BlockStart{0, ai.Text{}}} {
		if err := a.Add(ev); err != nil {
			t.Fatal(err)
		}
	}
	var err error
	for i := 0; i < 4 && err == nil; i++ {
		err = a.Add(BlockDelta{0, TextDelta{""}})
	}
	if err == nil || !strings.Contains(err.Error(), "size limit at block 0") {
		t.Fatalf("err = %v", err)
	}
}

func TestAccumulatorBlockLimits(t *testing.T) {
	var a Accumulator
	if err := a.Add(MessageStart{Role: ai.RoleAssistant}); err != nil {
		t.Fatal(err)
	}
	var err error
	for i := 0; i <= maxBlocks && err == nil; i++ {
		err = a.Add(BlockStart{i, ai.Text{}})
	}
	if err == nil || !strings.Contains(err.Error(), "block 1024") {
		t.Errorf("many empty blocks err = %v", err)
	}

	b := Accumulator{limit: blockOverhead + 8}
	_ = b.Add(MessageStart{Role: ai.RoleAssistant})
	err = b.Add(BlockStart{0, ai.ToolUse{ID: strings.Repeat("x", 9)}})
	if err == nil || !strings.Contains(err.Error(), "size limit at block 0") || strings.Contains(err.Error(), "xxx") {
		t.Errorf("oversized tool use id err = %v", err)
	}
}

func TestAccumulatorToolInputRejectsNonJSONWhitespace(t *testing.T) {
	_, err := fold(t,
		MessageStart{Role: ai.RoleAssistant},
		BlockStart{0, ai.ToolUse{ID: "t"}},
		BlockDelta{0, ToolInputDelta{"\u00a0{}"}},
		BlockStop{0},
	)
	if err == nil || !strings.Contains(err.Error(), "not valid JSON") {
		t.Errorf("err = %v", err)
	}
}

func TestAccumulatorChargesEveryPartOfABlock(t *testing.T) {
	for name, tc := range map[string]struct {
		start ai.Content
		delta Delta
	}{
		"tool use id and name":   {start: ai.ToolUse{ID: "xxxxx", Name: "yyyyy"}},
		"reasoning text, opaque": {start: ai.Reasoning{Text: "xxxxx", Opaque: []byte("yyyyy")}},
		"tool input delta":       {start: ai.ToolUse{ID: "t"}, delta: ToolInputDelta{"xxxxx"}},
		"reasoning text delta":   {start: ai.Reasoning{}, delta: ReasoningDelta{"xxxxx"}},
		"opaque delta":           {start: ai.Reasoning{}, delta: OpaqueDelta{[]byte("xxxxx")}},
	} {
		a := Accumulator{limit: blockOverhead + 4}
		_ = a.Add(MessageStart{Role: ai.RoleAssistant})
		err := a.Add(BlockStart{0, tc.start})
		if tc.delta != nil {
			if err != nil {
				t.Errorf("%s: block start err = %v", name, err)
				continue
			}
			err = a.Add(BlockDelta{0, tc.delta})
		}
		if err == nil || !strings.Contains(err.Error(), "size limit at block 0") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}
