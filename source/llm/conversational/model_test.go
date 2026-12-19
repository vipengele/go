package conversational

import (
	"context"
	"errors"
	"iter"
	"reflect"
	"testing"
)

// streamFunc is a Model that replays a fixed stream.
type streamFunc func(context.Context, Request) iter.Seq2[Event, error]

func (f streamFunc) Stream(ctx context.Context, req Request) iter.Seq2[Event, error] {
	return f(ctx, req)
}

// replay yields the events, then err when it is not nil.
func replay(err error, evs ...Event) iter.Seq2[Event, error] {
	return func(yield func(Event, error) bool) {
		for _, ev := range evs {
			if !yield(ev, nil) {
				return
			}
		}
		if err != nil {
			yield(nil, err)
		}
	}
}

func textReply() []Event {
	return []Event{
		MessageStart{Role: RoleAssistant, Usage: Usage{Input: 4}},
		BlockStart{0, Text{}},
		BlockDelta{0, TextDelta{"hi"}},
		BlockStop{0},
		MessageStop{Stop: StopRefusal, Usage: Usage{Input: 4, Output: 1}},
	}
}

func TestCompleteTextReply(t *testing.T) {
	m := streamFunc(func(context.Context, Request) iter.Seq2[Event, error] { return replay(nil, textReply()...) })
	got, err := Complete(context.Background(), m, Request{})
	if err != nil {
		t.Fatal(err)
	}
	want := &Response{
		Message: Message{Role: RoleAssistant, Content: []Content{Text{Text: "hi"}}},
		Stop:    StopRefusal,
		Usage:   Usage{Input: 4, Output: 1},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestCollectErrorAfterEventsKeepsCompletedBlocks(t *testing.T) {
	cause := &Error{Kind: Overloaded}
	got, err := Collect(replay(cause,
		MessageStart{Role: RoleAssistant},
		BlockStart{0, Text{}},
		BlockDelta{0, TextDelta{"done"}},
		BlockStop{0},
		BlockStart{1, Text{}},
		BlockDelta{1, TextDelta{"cut"}},
	))
	if err != cause {
		t.Fatalf("err = %v", err)
	}
	if got == nil || !reflect.DeepEqual(got.Message.Content, []Content{Text{Text: "done"}}) {
		t.Errorf("got %+v", got)
	}
}

func TestCollectEndWithoutMessageStop(t *testing.T) {
	got, err := Collect(replay(nil, textReply()[:3]...))
	var e *Error
	if !errors.As(err, &e) || e.Kind != Other || got == nil {
		t.Errorf("got %+v, err %v", got, err)
	}
}

func TestCollectFailureBeforeAnyEvent(t *testing.T) {
	cause := &Error{Kind: InvalidRequest}
	got, err := Complete(context.Background(),
		streamFunc(func(context.Context, Request) iter.Seq2[Event, error] { return replay(cause) }), Request{})
	if got != nil || err != cause {
		t.Errorf("got %+v, err %v", got, err)
	}
}

func TestCollectOutOfOrderStopsReading(t *testing.T) {
	var yielded int
	seq := func(yield func(Event, error) bool) {
		for _, ev := range []Event{BlockStop{0}, MessageStart{}} {
			yielded++
			if !yield(ev, nil) {
				return
			}
		}
	}
	if _, err := Collect(seq); err == nil {
		t.Fatal("no error")
	}
	if yielded != 1 {
		t.Errorf("yielded %d events, want the stream cancelled after 1", yielded)
	}
}

func TestCollectStopsAtMessageStop(t *testing.T) {
	seq := func(yield func(Event, error) bool) {
		for _, ev := range textReply() {
			if !yield(ev, nil) {
				return
			}
		}
		t.Error("iterator resumed after the message stop")
	}
	resp, err := Collect(seq)
	if err != nil || resp.Stop == "" {
		t.Fatalf("resp = %+v, err = %v", resp, err)
	}
}
