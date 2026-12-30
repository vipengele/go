package conversationaltest

import (
	"context"
	"errors"
	"testing"
	"time"

	"go.vipengele.org/ai/conversational/core"
	"go.vipengele.org/ai/core"
)

// recorder is a testing.TB that records failures instead of failing the test.
type recorder struct {
	testing.TB
	errors   int
	helpers  int
	cleanups []func()
}

func (r *recorder) Helper()               { r.helpers++ }
func (r *recorder) Errorf(string, ...any) { r.errors++ }
func (r *recorder) Cleanup(f func())      { r.cleanups = append(r.cleanups, f) }
func (r *recorder) finish() {
	for _, f := range r.cleanups {
		f()
	}
}

func userRequest() conversational.Request {
	return conversational.Request{Messages: []ai.Message{
		{Role: ai.RoleUser, Content: []ai.Content{ai.Text{Text: "hi"}}},
	}}
}

func TestScriptsAnswerInOrder(t *testing.T) {
	m := New(t, TextReply("one"), TextReply("two"))
	for _, want := range []string{"one", "two"} {
		resp, err := conversational.Complete(context.Background(), m, userRequest())
		if err != nil {
			t.Fatal(err)
		}
		if got := resp.Message.Content[0].(ai.Text).Text; got != want {
			t.Errorf("text = %q, want %q", got, want)
		}
	}
	if n := len(m.Requests()); n != 2 {
		t.Errorf("recorded %d requests, want 2", n)
	}
}

func TestToolUseReply(t *testing.T) {
	m := New(t, TextThenToolUseReply("let me look", "t1", "lookup", `{"q":"x"}`))
	resp, err := conversational.Complete(context.Background(), m, userRequest())
	if err != nil {
		t.Fatal(err)
	}
	use, ok := resp.Message.Content[1].(ai.ToolUse)
	if !ok || use.ID != "t1" || use.Name != "lookup" || string(use.Input) != `{"q":"x"}` {
		t.Errorf("content = %#v", resp.Message.Content)
	}
	if resp.Stop != conversational.StopToolUse {
		t.Errorf("stop = %q", resp.Stop)
	}
}

func TestScriptError(t *testing.T) {
	boom := &ai.Error{Kind: ai.Overloaded}
	s := TextReply("partial")
	s.Events = s.Events[:3]
	s.Err = boom
	m := New(t, s)
	resp, err := conversational.Complete(context.Background(), m, userRequest())
	if !errors.Is(err, boom) || resp == nil {
		t.Errorf("resp = %v, err = %v", resp, err)
	}
}

func TestDoneContextStillTakesTheScript(t *testing.T) {
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	expired, stop := context.WithDeadline(t.Context(), time.Unix(0, 0))
	defer stop()

	m := New(t, TextReply("one"), TextReply("two"), TextReply("three"))
	for _, ctx := range []context.Context{cancelled, expired} {
		resp, err := conversational.Complete(ctx, m, userRequest())
		var ce *ai.Error
		if resp != nil || !errors.As(err, &ce) || ce.Kind != ai.Other || !errors.Is(err, ctx.Err()) {
			t.Errorf("got (%v, %v), want no response and Other wrapping %v", resp, err, ctx.Err())
		}
	}
	resp, err := conversational.Complete(t.Context(), m, userRequest())
	if err != nil {
		t.Fatal(err)
	}
	if got := resp.Message.Content[0].(ai.Text).Text; got != "three" {
		t.Errorf("text = %q, want three", got)
	}
	if got := len(m.Requests()); got != 3 {
		t.Errorf("recorded %d requests, want 3", got)
	}
}

func TestCancellationStopsBeforeTheNextEventOrError(t *testing.T) {
	reply := TextReply("hi")
	for _, script := range []Script{reply, {Events: reply.Events[:1], Err: &ai.Error{Kind: ai.Overloaded}}} {
		ctx, cancel := context.WithCancel(t.Context())
		m := New(t, script)
		n := 0
		for ev, err := range m.Stream(ctx, userRequest()) {
			n++
			if n == 1 {
				if _, ok := ev.(conversational.MessageStart); !ok || err != nil {
					t.Errorf("first item = (%v, %v), want a MessageStart", ev, err)
				}
				cancel()
				continue
			}
			var ce *ai.Error
			if ev != nil || !errors.As(err, &ce) || ce.Kind != ai.Other || !errors.Is(err, context.Canceled) {
				t.Errorf("item %d = (%v, %v), want only Other wrapping context.Canceled", n, ev, err)
			}
		}
		cancel()
		if n != 2 {
			t.Errorf("yielded %d items, want 2", n)
		}
	}
}

func TestInvalidRequestYieldsOnlyTheError(t *testing.T) {
	m := New(t, TextReply("unused"))
	n := 0
	for ev, err := range m.Stream(context.Background(), conversational.Request{}) {
		n++
		var ce *ai.Error
		if ev != nil || !errors.As(err, &ce) || ce.Kind != ai.InvalidRequest {
			t.Errorf("got (%v, %v)", ev, err)
		}
	}
	if n != 1 {
		t.Errorf("yielded %d items, want 1", n)
	}
	// The script is still pending, so the real test would fail its cleanup; consume it.
	if _, err := conversational.Complete(context.Background(), m, userRequest()); err != nil {
		t.Fatal(err)
	}
}

func TestEarlyExit(t *testing.T) {
	m := New(t, TextReply("x"))
	for _, err := range m.Stream(context.Background(), userRequest()) {
		if err != nil {
			t.Fatal(err)
		}
		break
	}
}

func TestCallsBeyondTheScriptsFail(t *testing.T) {
	r := &recorder{TB: t}
	m := New(r)
	for range 2 {
		var got error
		for _, err := range m.Stream(context.Background(), userRequest()) {
			got = err
		}
		var ce *ai.Error
		if !errors.As(got, &ce) || ce.Kind != ai.Other {
			t.Errorf("error = %v, want an Error of kind Other", got)
		}
	}
	if r.errors != 2 {
		t.Errorf("failures = %d, want 2", r.errors)
	}
}

func TestUnrangedCallBeyondTheScriptsFails(t *testing.T) {
	r := &recorder{TB: t}
	m := New(r)
	seq := m.Stream(context.Background(), userRequest())
	if r.errors != 1 {
		t.Fatalf("failures before ranging = %d, want 1", r.errors)
	}
	n := 0
	for _, err := range seq {
		n++
		if err == nil {
			t.Error("want an error")
		}
	}
	if n != 1 || r.errors != 1 {
		t.Errorf("yielded %d, failures = %d, want 1 and 1", n, r.errors)
	}
}

func TestScriptsMustEndAtTheirMessageStop(t *testing.T) {
	boom := &ai.Error{Kind: ai.Overloaded}
	withErr := TextReply("x")
	withErr.Err = boom
	trailing := TextReply("y")
	trailing.Events = append(trailing.Events, conversational.BlockStop{Index: 1})
	midStream := TextReply("z")
	midStream.Events = midStream.Events[:3]
	midStream.Err = boom

	r := &recorder{TB: t}
	New(r, withErr, trailing, midStream)
	if r.errors != 2 {
		t.Errorf("failures = %d, want 2", r.errors)
	}
}

func TestNewMarksItselfAHelper(t *testing.T) {
	r := &recorder{TB: t}
	New(r)
	if r.helpers == 0 {
		t.Error("New did not call Helper")
	}
}

func TestUnusedScriptsFailAtCleanup(t *testing.T) {
	r := &recorder{TB: t}
	New(r, TextReply("x"))
	r.finish()
	if r.errors != 1 {
		t.Errorf("failures = %d, want 1", r.errors)
	}
}

func TestScriptIsTakenAtStreamNotAtIteration(t *testing.T) {
	m := New(t, TextReply("first"), TextReply("second"))
	a := userRequest()
	b := userRequest()
	b.System = ai.Prompt{{Text: "b"}}
	seqA := m.Stream(context.Background(), a)
	seqB := m.Stream(context.Background(), b)

	var acc conversational.Accumulator
	for ev, e := range seqB {
		if e != nil {
			t.Fatal(e)
		}
		if err := acc.Add(ev); err != nil {
			t.Fatal(err)
		}
	}
	resp := acc.Response()
	if got := resp.Message.Content[0].(ai.Text).Text; got != "second" {
		t.Errorf("B text = %q, want second", got)
	}
	for _, e := range seqA {
		if e != nil {
			t.Fatal(e)
		}
	}
	reqs := m.Requests()
	if len(reqs) != 2 || len(reqs[0].System) != 0 || len(reqs[1].System) != 1 {
		t.Errorf("requests = %#v, want [A, B]", reqs)
	}
}

func TestNewCopiesItsScripts(t *testing.T) {
	scripts := []Script{TextReply("one")}
	m := New(t, scripts...)
	scripts[0].Events[1] = conversational.BlockStart{Index: 0, Content: ai.Image{}}
	scripts[0] = TextReply("two")
	resp, err := conversational.Complete(context.Background(), m, userRequest())
	if err != nil {
		t.Fatal(err)
	}
	if got := resp.Message.Content[0].(ai.Text).Text; got != "one" {
		t.Errorf("text = %q, want %q", got, "one")
	}
}

func TestToolUseReplyAsksForTheTool(t *testing.T) {
	m := New(t, ToolUseReply("t1", "lookup", `{"q":"x"}`))
	resp, err := conversational.Complete(context.Background(), m, userRequest())
	if err != nil {
		t.Fatal(err)
	}
	use, ok := resp.Message.Content[0].(ai.ToolUse)
	if !ok || use.ID != "t1" || use.Name != "lookup" || string(use.Input) != `{"q":"x"}` || resp.Stop != conversational.StopToolUse {
		t.Errorf("response = %#v", resp)
	}
}

func TestDescribing(t *testing.T) {
	m := New(t)
	want := ai.ModelDescription{Provider: "p", ID: "i", Settings: "a=1"}
	if got := m.Describing(want).Describe(); got != want {
		t.Errorf("Describe() = %+v, want %+v", got, want)
	}
	if got, ok := ai.Describe(m); !ok || got != want {
		t.Errorf("ai.Describe(m) = %+v, %v", got, ok)
	}
}
