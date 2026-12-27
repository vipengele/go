package anthropic

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httputil"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	sdk "github.com/anthropics/anthropic-sdk-go"
	"go.vipengele.org/ai/conversational/core"
	"go.vipengele.org/ai/core"
	"go.vipengele.org/httpclient"
	"go.vipengele.org/httpclient/httpclienttest"
)

func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func sseStep(t *testing.T, name string) httpclienttest.Step {
	return httpclienttest.Respond(200, fixture(t, name), httpclienttest.Header("Content-Type", "text/event-stream"))
}

func hiRequest() conversational.Request {
	return conversational.Request{Messages: []ai.Message{userText("hi")}}
}

// drain collects the events of a stream and its error, if any.
func drain(m *anthropicModel, req conversational.Request) ([]conversational.Event, error) {
	var evs []conversational.Event
	for ev, err := range m.Stream(context.Background(), req) {
		if err != nil {
			return evs, err
		}
		evs = append(evs, ev)
	}
	return evs, nil
}

func streamResponse(t *testing.T, step httpclienttest.Step) *conversational.Response {
	t.Helper()
	c, _ := scriptedClient(t, nil, step)
	resp, err := conversational.Complete(context.Background(), buildModel(t, c), hiRequest())
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestStreamText(t *testing.T) {
	c, _ := scriptedClient(t, nil, sseStep(t, "text.sse"))
	evs, err := drain(buildModel(t, c), hiRequest())
	if err != nil {
		t.Fatal(err)
	}
	if ms, ok := evs[0].(conversational.MessageStart); !ok || ms.Role != ai.RoleAssistant {
		t.Errorf("first event %#v", evs[0])
	}
	if d := evs[2].(conversational.BlockDelta); d.Delta != (conversational.TextDelta{Text: "Hello"}) {
		t.Errorf("delta %#v", d)
	}
	want := ai.Usage{Input: 25, Output: 15, CacheRead: 11, CacheWrite: 7}
	if stop := evs[len(evs)-1]; stop != (conversational.MessageStop{Stop: conversational.StopEndTurn, Usage: want}) {
		t.Errorf("last event %#v", stop)
	}
}

func TestStreamToolUseInputArrivesInParts(t *testing.T) {
	resp := streamResponse(t, sseStep(t, "tooluse.sse"))
	tu, ok := resp.Message.Content[0].(ai.ToolUse)
	if !ok || tu.ID != "toolu_1" || tu.Name != "weather" || resp.Stop != conversational.StopToolUse {
		t.Fatalf("got %#v stop %q", resp.Message.Content, resp.Stop)
	}
	var in struct {
		City string
		Days int
	}
	if err := json.Unmarshal(tu.Input, &in); err != nil || in.City != "Helsinki" || in.Days != 3 {
		t.Errorf("input %s (%v)", tu.Input, err)
	}
}

func TestStreamThinkingKeepsTheSignatureAndRedactedData(t *testing.T) {
	resp := streamResponse(t, sseStep(t, "thinking.sse"))
	r0 := resp.Message.Content[0].(ai.Reasoning)
	if r0.Text != "Let me think about it." || string(r0.Opaque) != "EqQB+/sig==" {
		t.Errorf("thinking %#v", r0)
	}
	r1 := resp.Message.Content[1].(ai.Reasoning)
	if string(r1.Opaque) != "redacted_thinking:EmwKAhgB+opaque==" {
		t.Errorf("redacted %q", r1.Opaque)
	}
	if resp.Message.Content[2] != (ai.Text{Text: "Done."}) {
		t.Errorf("text %#v", resp.Message.Content[2])
	}
}

func TestRedactedThinkingRoundTrips(t *testing.T) {
	resp := streamResponse(t, sseStep(t, "thinking.sse"))
	req := conversational.Request{Messages: []ai.Message{userText("hi"), resp.Message, userText("again")}}
	c, tr := scriptedClient(t, nil, sseStep(t, "text.sse"))
	if _, err := drain(buildModel(t, c), req); err != nil {
		t.Fatal(err)
	}
	var body struct {
		Messages []struct {
			Content []map[string]any
		}
	}
	if err := json.Unmarshal(tr.Bodies()[0], &body); err != nil {
		t.Fatal(err)
	}
	blocks := body.Messages[1].Content
	if blocks[0]["type"] != "thinking" || blocks[0]["signature"] != "EqQB+/sig==" {
		t.Errorf("thinking block %v", blocks[0])
	}
	if blocks[1]["type"] != "redacted_thinking" || blocks[1]["data"] != "EmwKAhgB+opaque==" {
		t.Errorf("redacted block %v", blocks[1])
	}
}

func TestStreamRefusalIsAStopReason(t *testing.T) {
	resp := streamResponse(t, sseStep(t, "refusal.sse"))
	if resp.Stop != conversational.StopRefusal {
		t.Errorf("stop %q", resp.Stop)
	}
}

func TestStreamStopReasons(t *testing.T) {
	for in, want := range map[string]conversational.StopReason{
		"stop_sequence":                 conversational.StopEndTurn,
		"max_tokens":                    conversational.StopMaxTokens,
		"pause_turn":                    conversational.StopPause,
		"model_context_window_exceeded": conversational.StopMaxTokens,
	} {
		body := strings.Replace(fixture(t, "refusal.sse"), `"refusal"`, `"`+in+`"`, 1)
		step := httpclienttest.Respond(200, body, httpclienttest.Header("Content-Type", "text/event-stream"))
		if got := streamResponse(t, step).Stop; got != want {
			t.Errorf("%s: got %q, want %q", in, got, want)
		}
	}
}

func TestStreamToolInputCutOffByTheOutputLimitIsMaxTokens(t *testing.T) {
	resp := streamResponse(t, sseStep(t, "truncatedtool.sse"))
	if resp.Stop != conversational.StopMaxTokens {
		t.Errorf("stop %q", resp.Stop)
	}
	if len(resp.Message.Content) != 1 || resp.Message.Content[0] != (ai.Text{Text: "Checking the weather."}) {
		t.Errorf("content %#v", resp.Message.Content)
	}
}

func TestStreamMalformedToolInputIsOther(t *testing.T) {
	body := strings.Replace(fixture(t, "truncatedtool.sse"), `"max_tokens"`, `"tool_use"`, 1)
	c, _ := scriptedClient(t, nil, httpclienttest.Respond(200, body, httpclienttest.Header("Content-Type", "text/event-stream")))
	resp, err := conversational.Complete(context.Background(), buildModel(t, c), hiRequest())
	ce := wantKind(t, err, ai.Other)
	if msg := ce.Err.Error(); !strings.Contains(msg, "block 1") || strings.Contains(msg, "Hel") {
		t.Errorf("cause %q", msg)
	}
	if resp == nil || len(resp.Message.Content) != 1 {
		t.Errorf("response %#v", resp)
	}
}

func wantKind(t *testing.T, err error, kind ai.Kind) *ai.Error {
	t.Helper()
	var ce *ai.Error
	if !errors.As(err, &ce) || ce.Kind != kind {
		t.Fatalf("got %v, want kind %s", err, kind)
	}
	return ce
}

func TestStreamCutOffMidReply(t *testing.T) {
	c, _ := scriptedClient(t, nil, sseStep(t, "cutoff.sse"))
	evs, err := drain(buildModel(t, c), hiRequest())
	if len(evs) != 3 {
		t.Errorf("%d events before the failure", len(evs))
	}
	if ce := wantKind(t, err, ai.Unavailable); !errors.Is(ce, io.ErrUnexpectedEOF) {
		t.Errorf("cause %v", ce.Err)
	}
}

// sseEvents is an event stream of the given data lines, each event named after its type.
func sseEvents(events ...string) httpclienttest.Step {
	var b strings.Builder
	for _, data := range events {
		var head struct{ Type string }
		_ = json.Unmarshal([]byte(data), &head)
		b.WriteString("event: " + head.Type + "\ndata: " + data + "\n\n")
	}
	return httpclienttest.Respond(200, b.String(), httpclienttest.Header("Content-Type", "text/event-stream"))
}

const (
	evMessageStart = `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"m","content":[],"usage":{"input_tokens":1,"output_tokens":1}}}`
	evBlockStart   = `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`
	evBlockDelta   = `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"secret"}}`
	evBlockStop    = `{"type":"content_block_stop","index":0}`
	evMessageDelta = `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}`
	evMessageStop  = `{"type":"message_stop"}`
)

func TestStreamIncompleteSequenceIsNotAStop(t *testing.T) {
	for name, step := range map[string]httpclienttest.Step{
		"no message_start":   sseEvents(evMessageStop),
		"block left open":    sseEvents(evMessageStart, evBlockStart, evBlockDelta, evMessageDelta, evMessageStop),
		"no stop reason yet": sseEvents(evMessageStart, evBlockStart, evBlockStop, evMessageStop),
	} {
		c, _ := scriptedClient(t, nil, step)
		evs, err := drain(buildModel(t, c), hiRequest())
		for _, ev := range evs {
			if _, ok := ev.(conversational.MessageStop); ok {
				t.Errorf("%s: MessageStop emitted", name)
			}
		}
		if ce := wantKind(t, err, ai.Unavailable); !errors.Is(ce, io.ErrUnexpectedEOF) {
			t.Errorf("%s: cause %v", name, ce.Err)
		}
	}
}

func toolStartEvent(idx int) sdk.MessageStreamEventUnion {
	return decodeEvent(fmt.Sprintf(`{"type":"content_block_start","index":%d,"content_block":{"type":"tool_use","id":"t","name":"n","input":{}}}`, idx))
}

func toolDeltaEvent(idx int, partial string) sdk.MessageStreamEventUnion {
	return decodeEvent(fmt.Sprintf(`{"type":"content_block_delta","index":%d,"delta":{"type":"input_json_delta","partial_json":%q}}`, idx, partial))
}

func decodeEvent(data string) sdk.MessageStreamEventUnion {
	var ev sdk.MessageStreamEventUnion
	_ = json.Unmarshal([]byte(data), &ev)
	return ev
}

func toolStopEvent(idx int) sdk.MessageStreamEventUnion {
	return decodeEvent(fmt.Sprintf(`{"type":"content_block_stop","index":%d}`, idx))
}

// toolStartCharge is what toolStartEvent counts against the held budget.
const toolStartCharge = blockOverhead + len("t") + len("n")

// handleAll feeds evs to st and fails the test on the first error.
func handleAll(t *testing.T, st *streamState, evs ...sdk.MessageStreamEventUnion) {
	t.Helper()
	for _, ev := range evs {
		if _, err := st.handle(ev); err != nil {
			t.Fatal(err)
		}
	}
}

func TestStreamHeldToolInputIsBounded(t *testing.T) {
	const limit, partial = 100, "secretsecret"
	st := streamState{limit: limit}
	handleAll(t, &st, decodeEvent(evMessageStart), toolStartEvent(0))
	fit := (limit - toolStartCharge) / (len(partial) + 1)
	for i := range fit {
		if _, err := st.handle(toolDeltaEvent(0, partial)); err != nil {
			t.Fatalf("delta %d of %d that fit: %v", i, fit, err)
		}
	}
	_, err := st.handle(toolDeltaEvent(0, partial))
	ce := wantKind(t, err, ai.Other)
	if !errors.Is(ce, heldTooLarge(0)) || strings.Contains(ce.Err.Error(), "secret") {
		t.Errorf("cause %q", ce.Err)
	}
}

func TestStreamHeldToolBlocksOpenTogetherShareTheBound(t *testing.T) {
	const limit = 200
	partial := strings.Repeat("s", 40)
	perBlock := toolStartCharge + len(partial) + 1
	if perBlock >= limit || 2*perBlock <= limit {
		t.Fatalf("charge %d per block does not cross %d only together", perBlock, limit)
	}
	st := streamState{limit: limit}
	handleAll(t, &st, decodeEvent(evMessageStart), toolStartEvent(0), toolStartEvent(1), toolDeltaEvent(0, partial))
	_, err := st.handle(toolDeltaEvent(1, partial))
	ce := wantKind(t, err, ai.Other)
	if !errors.Is(ce, heldTooLarge(1)) || strings.Contains(ce.Err.Error(), "sss") {
		t.Errorf("cause %q", ce.Err)
	}
}

func TestStreamStoppedToolBlockReleasesItsBytes(t *testing.T) {
	st := streamState{limit: 200}
	handleAll(t, &st, decodeEvent(evMessageStart))
	for idx := range 2 {
		handleAll(t, &st, toolStartEvent(idx), toolDeltaEvent(idx, `{"a":"`+strings.Repeat("x", 100)+`"}`), toolStopEvent(idx))
	}
	if st.held != 0 || len(st.tools) != 0 {
		t.Errorf("held %d bytes and %d blocks after both blocks stopped", st.held, len(st.tools))
	}
}

func TestStreamHeldToolInputMayReachTheBound(t *testing.T) {
	const partial = "secret"
	st := streamState{limit: toolStartCharge + len(partial) + 1}
	handleAll(t, &st, decodeEvent(evMessageStart), toolStartEvent(0), toolDeltaEvent(0, partial))
	_, err := st.handle(toolDeltaEvent(0, ""))
	if ce := wantKind(t, err, ai.Other); !errors.Is(ce, heldTooLarge(0)) {
		t.Errorf("one byte past the bound: cause %q", ce.Err)
	}
}

func TestStreamToolBlockWithoutInput(t *testing.T) {
	for name, tc := range map[string]struct {
		deltas []sdk.MessageStreamEventUnion
		want   []conversational.Event
	}{
		"no delta": {nil, []conversational.Event{
			conversational.BlockStart{Index: 0, Content: ai.ToolUse{ID: "t", Name: "n"}},
			conversational.BlockStop{Index: 0},
		}},
		"whitespace only": {[]sdk.MessageStreamEventUnion{toolDeltaEvent(0, " \n")}, []conversational.Event{
			conversational.BlockStart{Index: 0, Content: ai.ToolUse{ID: "t", Name: "n"}},
			conversational.BlockDelta{Index: 0, Delta: conversational.ToolInputDelta{PartialJSON: " \n"}},
			conversational.BlockStop{Index: 0},
		}},
	} {
		st := streamState{limit: maxHeldBytes}
		handleAll(t, &st, decodeEvent(evMessageStart), toolStartEvent(0))
		handleAll(t, &st, tc.deltas...)
		evs, err := st.handle(toolStopEvent(0))
		if err != nil || len(evs) != 0 {
			t.Errorf("%s: events %#v err %v at the block's stop, want it held", name, evs, err)
		}
		handleAll(t, &st, decodeEvent(evMessageDelta))
		evs, err = st.handle(decodeEvent(evMessageStop))
		if err != nil || len(evs) == 0 || fmt.Sprint(evs[:len(evs)-1]) != fmt.Sprint(tc.want) {
			t.Fatalf("%s: events %#v err %v, want %#v before the MessageStop", name, evs, err, tc.want)
		}
		if _, ok := evs[len(evs)-1].(conversational.MessageStop); !ok {
			t.Errorf("%s: last event %#v, want the MessageStop", name, evs[len(evs)-1])
		}
	}
}

const (
	evToolStart = `{"type":"content_block_start","index":%d,"content_block":{"type":"tool_use","id":"t%[1]d","name":"n","input":{}}}`
	evToolInput = `{"type":"content_block_delta","index":%d,"delta":{"type":"input_json_delta","partial_json":%q}}`
	evToolStop  = `{"type":"content_block_stop","index":%d}`
)

// toolBlockEvents is a whole tool_use block with the ID t<idx> and the given input in one delta.
func toolBlockEvents(idx int, input string) []string {
	return []string{fmt.Sprintf(evToolStart, idx), fmt.Sprintf(evToolInput, idx, input), fmt.Sprintf(evToolStop, idx)}
}

// TestStreamToolBlockWithoutInputIsDecidedByWhatFollows covers a call the output limit may have cut off
// before its first input: it is dropped only when the reply ends in it.
func TestStreamToolBlockWithoutInputIsDecidedByWhatFollows(t *testing.T) {
	call := func(id, input string) ai.Content {
		return ai.ToolUse{ID: id, Name: "n", Input: json.RawMessage(input)}
	}
	text := []string{
		`{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"hi"}}`,
		`{"type":"content_block_stop","index":1}`,
	}
	for _, input := range []string{"", " \n"} {
		empty := toolBlockEvents(0, input)
		for name, tc := range map[string]struct {
			stop   string
			blocks []string
			want   []ai.Content
		}{
			"last at max_tokens":         {"max_tokens", empty, nil},
			"last at the context window": {"model_context_window_exceeded", empty, nil},
			"last at tool_use":           {"tool_use", empty, []ai.Content{call("t0", "{}")}},
			"last at end_turn":           {"end_turn", empty, []ai.Content{call("t0", "{}")}},
			"before a text block": {"max_tokens", slices.Concat(empty, text),
				[]ai.Content{call("t0", "{}"), ai.Text{Text: "hi"}}},
			"before a complete call": {"max_tokens", slices.Concat(empty, toolBlockEvents(1, `{"a":1}`)),
				[]ai.Content{call("t0", "{}"), call("t1", `{"a":1}`)}},
			"before a call without input": {"max_tokens", slices.Concat(empty, toolBlockEvents(1, input)),
				[]ai.Content{call("t0", "{}")}},
			"before a call with partial input": {"max_tokens", slices.Concat(empty, toolBlockEvents(1, `{"a":`)),
				[]ai.Content{call("t0", "{}")}},
			"stopped inside a text block": {"max_tokens", slices.Concat(text[:1], empty, text[1:]),
				[]ai.Content{call("t0", "{}"), ai.Text{Text: "hi"}}},
			"stopped before an open block's stop": {"max_tokens", slices.Concat(text[:2], empty, text[2:]),
				[]ai.Content{call("t0", "{}"), ai.Text{Text: "hi"}}},
		} {
			delta := strings.Replace(evMessageDelta, "end_turn", tc.stop, 1)
			resp := streamResponse(t, sseEvents(slices.Concat([]string{evMessageStart}, tc.blocks, []string{delta, evMessageStop})...))
			if fmt.Sprintf("%#v", resp.Message.Content) != fmt.Sprintf("%#v", tc.want) {
				t.Errorf("%s, input %q: content %#v, want %#v", name, input, resp.Message.Content, tc.want)
			}
			if want, _ := stopReason(sdk.StopReason(tc.stop)); resp.Stop != want {
				t.Errorf("%s, input %q: stop %q, want %q", name, input, resp.Stop, want)
			}
		}
	}
}

// TestStreamFailureKeepsAnUndecidedToolBlock covers a stream that fails while a stopped call without input
// waits: the partial response holds it unless the reply is known to be cut off by the output limit.
func TestStreamFailureKeepsAnUndecidedToolBlock(t *testing.T) {
	empty := toolBlockEvents(0, "")
	maxTokens := strings.Replace(evMessageDelta, "end_turn", "max_tokens", 1)
	for name, tc := range map[string]struct {
		events []string
		kind   ai.Kind
		want   int
	}{
		"cut off":                       {empty, ai.Unavailable, 1},
		"cut off after max_tokens":      {slices.Concat(empty, []string{maxTokens}), ai.Unavailable, 0},
		"error event":                   {slices.Concat(empty, []string{`{"type":"error","error":{"type":"overloaded_error","message":"m"}}`}), ai.Overloaded, 1},
		"message_stop without a reason": {slices.Concat(empty, []string{evMessageStop}), ai.Unavailable, 1},
		"malformed input before it":     {slices.Concat(toolBlockEvents(1, `{"a":`), empty, []string{evMessageDelta, evMessageStop}), ai.Other, 1},
		"unsupported stop reason":       {slices.Concat(empty, []string{strings.Replace(evMessageDelta, "end_turn", "x", 1)}), ai.Other, 1},
	} {
		t.Run(name, func(t *testing.T) {
			c, _ := scriptedClient(t, nil, sseEvents(slices.Concat([]string{evMessageStart}, tc.events)...))
			resp, err := conversational.Complete(context.Background(), buildModel(t, c), hiRequest())
			_ = wantKind(t, err, tc.kind)
			if resp == nil || len(resp.Message.Content) != tc.want {
				t.Errorf("response %#v, want %d calls", resp, tc.want)
			}
		})
	}
}

func TestStreamRedactedThinkingBlockTakesThinkingDeltas(t *testing.T) {
	const redactedStart = `{"type":"content_block_start","index":0,"content_block":{"type":"redacted_thinking","data":"x"}}`
	for name, tc := range map[string]struct {
		delta string
		want  conversational.Delta
	}{
		"thinking_delta":  {`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"t"}}`, conversational.ReasoningDelta{Text: "t"}},
		"signature_delta": {`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"s"}}`, conversational.OpaqueDelta{Data: []byte("s")}},
	} {
		st := streamState{limit: maxHeldBytes}
		handleAll(t, &st, decodeEvent(evMessageStart), decodeEvent(redactedStart))
		evs, err := st.handle(decodeEvent(tc.delta))
		if err != nil || len(evs) != 1 || fmt.Sprint(evs[0]) != fmt.Sprint(conversational.BlockDelta{Index: 0, Delta: tc.want}) {
			t.Errorf("%s: events %#v err %v", name, evs, err)
		}
	}
	st := streamState{limit: maxHeldBytes}
	handleAll(t, &st, decodeEvent(evMessageStart), decodeEvent(redactedStart))
	_, err := st.handle(decodeEvent(evBlockDelta))
	if ce := wantKind(t, err, ai.Other); !strings.Contains(ce.Err.Error(), "delta of the wrong type for block 0") {
		t.Errorf("text_delta: cause %q", ce.Err)
	}
}

func TestStreamMessageDeltaUsageReachesTheStop(t *testing.T) {
	st := streamState{limit: maxHeldBytes}
	handleAll(t, &st,
		decodeEvent(`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"m","content":[],"usage":{"input_tokens":1,"output_tokens":2,"cache_read_input_tokens":3,"cache_creation_input_tokens":4}}}`),
		decodeEvent(`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"input_tokens":10,"output_tokens":20,"cache_read_input_tokens":30,"cache_creation_input_tokens":40}}`))
	evs, err := st.handle(decodeEvent(evMessageStop))
	want := conversational.MessageStop{Stop: conversational.StopEndTurn, Usage: ai.Usage{Input: 10, Output: 20, CacheRead: 30, CacheWrite: 40}}
	if err != nil || len(evs) != 1 || evs[0] != want {
		t.Errorf("events %#v err %v, want %#v", evs, err, want)
	}
}

func TestStopReasonUnknownIsEmpty(t *testing.T) {
	stop, err := stopReason("secret_reason")
	if stop != "" {
		t.Errorf("stop %q, want none", stop)
	}
	_ = wantKind(t, err, ai.Other)
}

func TestStreamHeldToolStartsAreBounded(t *testing.T) {
	st := streamState{limit: toolStartCharge - 1}
	handleAll(t, &st, decodeEvent(evMessageStart))
	_, err := st.handle(toolStartEvent(0))
	if ce := wantKind(t, err, ai.Other); !errors.Is(ce, heldTooLarge(0)) {
		t.Errorf("limit below one start: cause %q", ce.Err)
	}
	st = streamState{limit: toolStartCharge}
	handleAll(t, &st, decodeEvent(evMessageStart), toolStartEvent(0))

	const blocks = 3
	st = streamState{limit: blocks * toolStartCharge}
	handleAll(t, &st, decodeEvent(evMessageStart))
	for idx := range blocks {
		handleAll(t, &st, toolStartEvent(idx))
	}
	_, err = st.handle(toolStartEvent(blocks))
	if ce := wantKind(t, err, ai.Other); !errors.Is(ce, heldTooLarge(blocks)) {
		t.Errorf("cause %q", ce.Err)
	}
}

func TestStreamBlockCountIsBounded(t *testing.T) {
	st := streamState{limit: maxHeldBytes}
	handleAll(t, &st, decodeEvent(evMessageStart))
	for idx := range maxBlocks {
		handleAll(t, &st, toolStartEvent(idx))
	}
	_, err := st.handle(toolStartEvent(maxBlocks))
	ce := wantKind(t, err, ai.Other)
	if msg := ce.Err.Error(); !strings.Contains(msg, fmt.Sprintf("block %d past the limit of %d blocks", maxBlocks, maxBlocks)) {
		t.Errorf("cause %q", msg)
	}
}

func TestStreamNonInputDeltaOnAToolBlockIsOther(t *testing.T) {
	st := streamState{limit: maxHeldBytes}
	handleAll(t, &st, decodeEvent(evMessageStart), toolStartEvent(0))
	_, err := st.handle(decodeEvent(evBlockDelta))
	ce := wantKind(t, err, ai.Other)
	if msg := ce.Err.Error(); !strings.Contains(msg, "non-input delta for tool_use block 0") || strings.Contains(msg, "text_delta") || strings.Contains(msg, "secret") {
		t.Errorf("cause %q", msg)
	}
	if st.tools[0].held != toolStartCharge || len(st.tools[0].input) != 0 {
		t.Errorf("the rejected delta is held: %+v", st.tools[0])
	}
}

func TestStreamToolStartWithInputIsOther(t *testing.T) {
	st := streamState{limit: maxHeldBytes}
	handleAll(t, &st, decodeEvent(evMessageStart))
	_, err := st.handle(decodeEvent(`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"t","name":"n","input":{"city":"secret"}}}`))
	ce := wantKind(t, err, ai.Other)
	if msg := ce.Err.Error(); !strings.Contains(msg, "tool_use block 0 starts with input") || strings.Contains(msg, "secret") || strings.Contains(msg, "city") {
		t.Errorf("cause %q", msg)
	}
	if len(st.tools) != 0 {
		t.Errorf("the block is held: %+v", st.tools)
	}
	for _, input := range []string{"", `,"input":null`, `,"input":{}`} {
		st := streamState{limit: maxHeldBytes}
		handleAll(t, &st, decodeEvent(evMessageStart),
			decodeEvent(`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"t","name":"n"`+input+`}}`))
	}
}

func TestStreamDeltaOfTheWrongTypeIsOther(t *testing.T) {
	const thinkingStart = `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`
	for name, tc := range map[string]struct{ start, delta string }{
		"input_json_delta on text":  {evBlockStart, `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"secret"}}`},
		"text_delta on thinking":    {thinkingStart, evBlockDelta},
		"thinking_delta on text":    {evBlockStart, `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"secret"}}`},
		"signature_delta on text":   {evBlockStart, `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"secret"}}`},
		"input_json_delta on think": {thinkingStart, `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"secret"}}`},
	} {
		st := streamState{limit: maxHeldBytes}
		handleAll(t, &st, decodeEvent(evMessageStart), decodeEvent(tc.start))
		evs, err := st.handle(decodeEvent(tc.delta))
		ce := wantKind(t, err, ai.Other)
		if msg := ce.Err.Error(); !strings.Contains(msg, "delta of the wrong type for block 0") || strings.Contains(msg, "secret") || len(evs) != 0 {
			t.Errorf("%s: cause %q events %#v", name, msg, evs)
		}
	}
}

func TestStreamMalformedToolInputAfterTheStopReasonIsOther(t *testing.T) {
	st := streamState{limit: maxHeldBytes}
	handleAll(t, &st, decodeEvent(evMessageStart), toolStartEvent(0), toolDeltaEvent(0, `{"city":"secr`),
		decodeEvent(evMessageDelta), toolStopEvent(0))
	evs, err := st.handle(decodeEvent(evMessageStop))
	ce := wantKind(t, err, ai.Other)
	if !errors.Is(ce, malformedInput(0)) || strings.Contains(ce.Err.Error(), "secr") {
		t.Errorf("cause %q", ce.Err)
	}
	if len(evs) != 0 || st.done {
		t.Errorf("events %#v done %v", evs, st.done)
	}
}

func TestStreamMalformedToolInputAfterMaxTokensIsDropped(t *testing.T) {
	st := streamState{limit: maxHeldBytes}
	maxTokens := strings.Replace(evMessageDelta, "end_turn", "max_tokens", 1)
	handleAll(t, &st, decodeEvent(evMessageStart), toolStartEvent(0), toolDeltaEvent(0, `{"city":"secr`),
		decodeEvent(maxTokens))
	evs, err := st.handle(toolStopEvent(0))
	if err != nil || len(evs) != 0 {
		t.Fatalf("stop of the malformed block: events %#v err %v", evs, err)
	}
	evs, err = st.handle(decodeEvent(evMessageStop))
	if err != nil || len(evs) != 1 || evs[0].(conversational.MessageStop).Stop != conversational.StopMaxTokens {
		t.Errorf("events %#v err %v", evs, err)
	}
}

func TestStreamMalformedToolInputIsDecidedByTheLastStopReason(t *testing.T) {
	st := streamState{limit: maxHeldBytes}
	maxTokens := strings.Replace(evMessageDelta, "end_turn", "max_tokens", 1)
	handleAll(t, &st, decodeEvent(evMessageStart), toolStartEvent(0), toolDeltaEvent(0, `{"city":"secr`),
		toolStopEvent(0), decodeEvent(maxTokens), decodeEvent(evMessageDelta))
	evs, err := st.handle(decodeEvent(evMessageStop))
	ce := wantKind(t, err, ai.Other)
	if !errors.Is(ce, malformedInput(0)) || len(evs) != 0 || st.done {
		t.Errorf("cause %q events %#v done %v", ce.Err, evs, st.done)
	}
}

func TestStreamToolUseStopWithNoToolBlockIsOther(t *testing.T) {
	toolUse := strings.Replace(evMessageDelta, "end_turn", "tool_use", 1)
	c, _ := scriptedClient(t, nil, sseEvents(evMessageStart, evBlockStart, evBlockDelta, evBlockStop, toolUse, evMessageStop))
	evs, err := drain(buildModel(t, c), hiRequest())
	ce := wantKind(t, err, ai.Other)
	if msg := ce.Err.Error(); !strings.Contains(msg, "tool_use stop with no tool_use block") {
		t.Errorf("cause %q", msg)
	}
	for _, ev := range evs {
		if _, ok := ev.(conversational.MessageStop); ok {
			t.Error("MessageStop emitted")
		}
	}
}

func TestStreamUnsupportedProviderValuesAreNotEchoed(t *testing.T) {
	for name, tc := range map[string]struct {
		step     httpclienttest.Step
		want     string
		provider string
	}{
		"block type": {
			sseEvents(evMessageStart, `{"type":"content_block_start","index":0,"content_block":{"type":"secret_block"}}`),
			"content block type of block 0", "secret_block",
		},
		"stop reason": {
			sseEvents(evMessageStart, strings.Replace(evMessageDelta, "end_turn", "secret_reason", 1)),
			"stop reason in message_delta", "secret_reason",
		},
	} {
		c, _ := scriptedClient(t, nil, tc.step)
		_, err := drain(buildModel(t, c), hiRequest())
		ce := wantKind(t, err, ai.Other)
		var u unsupported
		if msg := ce.Err.Error(); !errors.As(ce, &u) || !strings.Contains(msg, tc.want) || strings.Contains(msg, tc.provider) {
			t.Errorf("%s: cause %q", name, msg)
		}
	}
}

func TestStreamOutOfOrderBlockEventIsOther(t *testing.T) {
	for name, tc := range map[string]struct {
		step httpclienttest.Step
		want string
	}{
		"delta before message_start": {sseEvents(evBlockDelta, evMessageStart), "before message_start"},
		"start before message_start": {sseEvents(evBlockStart, evMessageStart), "before message_start"},
		"stop of a block not open":   {sseEvents(evMessageStart, evBlockStop), "block 0, which is not open"},
		"delta of a block not open":  {sseEvents(evMessageStart, evBlockDelta), "block 0, which is not open"},
		"start of an open block":     {sseEvents(evMessageStart, evBlockStart, evBlockStart), "block 0, which already started"},
		"start of a stopped block":   {sseEvents(evMessageStart, evBlockStart, evBlockStop, evBlockStart), "block 0, which already started"},
		"stop of a stopped block":    {sseEvents(evMessageStart, evBlockStart, evBlockStop, evBlockStop), "block 0, which is not open"},
		"second message_start":       {sseEvents(evMessageStart, evMessageStart), "second message_start"},
		"message_delta before start": {sseEvents(evMessageDelta, evMessageStart), "message_delta before message_start"},
	} {
		c, _ := scriptedClient(t, nil, tc.step)
		_, err := drain(buildModel(t, c), hiRequest())
		ce := wantKind(t, err, ai.Other)
		if msg := ce.Err.Error(); !strings.Contains(msg, tc.want) || strings.Contains(msg, "secret") {
			t.Errorf("%s: cause %q", name, msg)
		}
	}
}

func TestStreamErrorEvent(t *testing.T) {
	c, _ := scriptedClient(t, nil, sseStep(t, "errorevent.sse"))
	evs, err := drain(buildModel(t, c), hiRequest())
	if len(evs) != 3 {
		t.Errorf("%d events before the failure", len(evs))
	}
	if ce := wantKind(t, err, ai.Overloaded); ce.Status != 0 {
		t.Errorf("status %d", ce.Status)
	}
}

func TestStreamErrorEventKinds(t *testing.T) {
	for typ, kind := range map[string]ai.Kind{
		"rate_limit_error":      ai.RateLimited,
		"overloaded_error":      ai.Overloaded,
		"authentication_error":  ai.Unauthenticated,
		"permission_error":      ai.Unauthenticated,
		"invalid_request_error": ai.InvalidRequest,
		"api_error":             ai.Unavailable,
		"timeout_error":         ai.Unavailable,
		"not_found_error":       ai.Other,
	} {
		t.Run(typ, func(t *testing.T) {
			c, _ := scriptedClient(t, nil, httpclienttest.Respond(200,
				"event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\""+typ+"\",\"message\":\"no\"}}\n\n",
				httpclienttest.Header("Content-Type", "text/event-stream")))
			_, err := drain(buildModel(t, c), hiRequest())
			if ce := wantKind(t, err, kind); ce.Status != 0 {
				t.Errorf("status %d", ce.Status)
			}
		})
	}
}

func TestStreamHTTPErrors(t *testing.T) {
	errBody := func(typ, msg string) string {
		return `{"type":"error","error":{"type":"` + typ + `","message":"` + msg + `"}}`
	}
	for _, tc := range []struct {
		status int
		body   string
		kind   ai.Kind
	}{
		{400, errBody("invalid_request_error", "bad field"), ai.InvalidRequest},
		{400, errBody("invalid_request_error", "prompt is too long: 300000 tokens > 200000 maximum"), ai.ContextTooLong},
		{400, errBody("invalid_request_error", "input length and `max_tokens` exceed context limit: 199000 + 8192 > 200000, decrease input length or `max_tokens` and try again"), ai.ContextTooLong},
		{400, `{"type":"error","error":{"type":"invalid_request_error","message":"bad field"},"detail":"prompt is too long"}`, ai.InvalidRequest},
		{400, `{"type":"error","error":{"type":"invalid_request_error","message":["prompt is too long"]}}`, ai.InvalidRequest},
		{401, errBody("authentication_error", "invalid x-api-key"), ai.Unauthenticated},
		{403, errBody("permission_error", "no"), ai.Unauthenticated},
		{404, errBody("not_found_error", "no model"), ai.Other},
		{429, errBody("rate_limit_error", "slow down"), ai.RateLimited},
		{500, errBody("api_error", "boom"), ai.Unavailable},
		{503, errBody("api_error", "down"), ai.Unavailable},
		{529, errBody("overloaded_error", "busy"), ai.Overloaded},
	} {
		c, _ := scriptedClient(t, nil, httpclienttest.Respond(tc.status, tc.body,
			httpclienttest.Header("Content-Type", "application/json"),
			httpclienttest.Header("Request-Id", "req_9"),
			httpclienttest.Header("Retry-After", "17")))
		evs, err := drain(buildModel(t, c), hiRequest())
		if len(evs) != 0 {
			t.Errorf("%d: %d events", tc.status, len(evs))
		}
		ce := wantKind(t, err, tc.kind)
		if ce.Status != tc.status || ce.RequestID != "req_9" {
			t.Errorf("%d: status %d request %q", tc.status, ce.Status, ce.RequestID)
		}
		if strings.Contains(ce.Error(), "slow down") || strings.Contains(ce.Error(), "bad field") {
			t.Errorf("%d: provider message in %q", tc.status, ce.Error())
		}
		if wantAfter := tc.status == 429; (ce.RetryAfter == 17e9) != wantAfter {
			t.Errorf("%d: retry after %v", tc.status, ce.RetryAfter)
		}
	}
}

func TestStreamTransportFailureIsUnavailable(t *testing.T) {
	c, _ := scriptedClient(t, nil, httpclienttest.Fail(errors.New("connection reset")))
	_, err := drain(buildModel(t, c), hiRequest())
	_ = wantKind(t, err, ai.Unavailable)
}

func TestStreamContextCancellationIsOther(t *testing.T) {
	c, err := httpclient.New(httpclient.WithEngine(httpclient.TransportFunc(func(req *http.Request) (*http.Response, error) {
		return nil, req.Context().Err()
	})))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, e := range buildModel(t, c).Stream(ctx, hiRequest()) {
		err = e
	}
	if ce := wantKind(t, err, ai.Other); !errors.Is(ce, context.Canceled) {
		t.Errorf("cause %v", ce.Err)
	}
}

func TestStreamInvalidRequestSendsNothing(t *testing.T) {
	c, tr := scriptedClient(t, nil)
	_, err := drain(buildModel(t, c), conversational.Request{})
	_ = wantKind(t, err, ai.InvalidRequest)
	if tr.Calls() != 0 {
		t.Errorf("%d calls", tr.Calls())
	}
}

type trackedBody struct {
	io.Reader
	closed *bool
}

func (b trackedBody) Close() error { *b.closed = true; return nil }

func TestStreamLeavingEarlyClosesTheBody(t *testing.T) {
	closed := false
	engine := httpclient.TransportFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: 200,
			Header:     http.Header{"Content-Type": {"text/event-stream"}},
			Body:       trackedBody{Reader: bytes.NewReader([]byte(fixture(t, "text.sse"))), closed: &closed},
			Request:    req,
		}, nil
	})
	c, err := httpclient.New(httpclient.WithEngine(engine))
	if err != nil {
		t.Fatal(err)
	}
	for _, err := range buildModel(t, c).Stream(context.Background(), hiRequest()) {
		if err != nil {
			t.Fatal(err)
		}
		break
	}
	if !closed {
		t.Error("the response body is still open")
	}
}

func TestRetryAfter(t *testing.T) {
	maxDuration := time.Duration(math.MaxInt64).String()
	testNow := time.Date(2015, 10, 21, 7, 28, 0, 0, time.UTC)
	for in, want := range map[string]string{"3": "3s", " 5 ": "5s", "-2": "0s", "soon": "0s", "": "0s",
		"9223372036": "2562047h47m16s", "9223372037": maxDuration, "1000000000000000000000000": maxDuration} {
		if got := retryAfter(in, testNow).String(); got != want {
			t.Errorf("%q: %s, want %s", in, got, want)
		}
	}
	if got := retryAfter("Wed, 21 Oct 2015 07:28:30 GMT", testNow).String(); got != "30s" {
		t.Errorf("date: %s", got)
	}
}

func TestClassifyStripsTheRequestFromTheCause(t *testing.T) {
	c, _ := scriptedClient(t, nil, httpclienttest.Respond(429,
		`{"type":"error","error":{"type":"rate_limit_error","message":"SECRET-PROVIDER-DETAIL"}}`,
		httpclienttest.Header("Content-Type", "application/json"),
		httpclienttest.Header("Request-Id", "req_9"),
		httpclienttest.Header("Retry-After", "17")))
	err := classify(send(t, buildModel(t, c)))

	ce := wantKind(t, err, ai.RateLimited)
	if ce.Status != 429 || ce.RequestID != "req_9" || ce.RetryAfter != 17*time.Second {
		t.Errorf("status %d request %q retry-after %v", ce.Status, ce.RequestID, ce.RetryAfter)
	}
	var ae *sdk.Error
	if !errors.As(err, &ae) {
		t.Fatal("*sdk.Error not reachable")
	}
	if ae.StatusCode != 429 || ae.RequestID != "req_9" {
		t.Errorf("cause status %d request %q", ae.StatusCode, ae.RequestID)
	}
	if got := ae.Request.Header.Get("X-Api-Key"); got != "" {
		t.Errorf("x-api-key %q reachable through the cause's request", got)
	}
	if ae.Request.Body != nil || ae.Request.GetBody != nil {
		t.Error("request body reachable through the cause")
	}
	if ae.Response.Request != nil {
		t.Error("the response points back to the request")
	}
	dump, _ := httputil.DumpRequest(ae.Request, true)
	if strings.Contains(string(dump), testKey) {
		t.Errorf("dump of the cause's request holds the key:\n%s", dump)
	}
	for _, s := range []string{ae.Error(), err.Error(), fmt.Sprintf("%+v %#v", err, ae.Request)} {
		if strings.Contains(s, testKey) {
			t.Errorf("the key is printed: %s", s)
		}
	}
	if strings.Contains(err.Error(), "SECRET-PROVIDER-DETAIL") {
		t.Errorf("the conversational error prints the provider body: %s", err.Error())
	}
}
