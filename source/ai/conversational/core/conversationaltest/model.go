// Package conversationaltest is a scripted conversational.Model for the tests of code that talks to one.
package conversationaltest

import (
	"context"
	"iter"
	"slices"
	"sync"
	"testing"

	"go.vipengele.org/ai/conversational/core"
	"go.vipengele.org/ai/core"
)

// Script is the response to one Stream call: the events it yields and, when Err is not nil, the error it
// yields after them. A MessageStop is terminal and means success, so a Script has no event after one and
// no Err together with one; New fails the test for either. An Err with no MessageStop is an error
// mid-stream.
type Script struct {
	Events []conversational.Event
	Err    error
}

// Model yields one Script per Stream call, in order. Build it with New.
type Model struct {
	t        testing.TB
	mu       sync.Mutex
	scripts  []Script
	requests []conversational.Request
	desc     ai.ModelDescription
}

// New returns a Model that answers its n-th Stream call with scripts[n]. The test fails when Stream is
// called more often than there are scripts, when the test ends with a script unused, and for a script that
// does not end at its MessageStop.
//
// New copies the scripts and their event slices, not the content or bytes the events hold: a delta's byte
// slice stays shared with the caller, so a test leaves those unchanged until the model has streamed them.
func New(t testing.TB, scripts ...Script) *Model {
	t.Helper()
	scripts = slices.Clone(scripts)
	for i := range scripts {
		scripts[i].Events = slices.Clone(scripts[i].Events)
	}
	for i, s := range scripts {
		for j, ev := range s.Events {
			if _, ok := ev.(conversational.MessageStop); !ok {
				continue
			}
			if j < len(s.Events)-1 {
				t.Errorf("conversationaltest: script %d has events after its MessageStop", i)
			}
			if s.Err != nil {
				t.Errorf("conversationaltest: script %d has an Err together with a MessageStop", i)
			}
			break
		}
	}
	m := &Model{t: t, scripts: scripts, desc: ai.ModelDescription{Provider: "scripted", ID: "scripted"}}
	t.Cleanup(func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if n := len(m.scripts); n > 0 {
			t.Errorf("conversationaltest: %d scripts were never used", n)
		}
	})
	return m
}

// Stream records req and takes the next script when it is called, not when the returned sequence runs, so
// the n-th call gets scripts[n] whatever order the sequences are ranged in. A request that fails
// Request.Validate yields that error alone and uses no script. A cancelled or expired context still
// takes a script. In place of the next event or scripted error, Stream yields an *ai.Error of kind
// ai.Other wrapping ctx.Err() and stops.
func (m *Model) Stream(ctx context.Context, req conversational.Request) iter.Seq2[conversational.Event, error] {
	m.mu.Lock()
	m.requests = append(m.requests, req)
	if err := req.Validate(); err != nil {
		m.mu.Unlock()
		return func(yield func(conversational.Event, error) bool) { yield(nil, err) }
	}
	if len(m.scripts) == 0 {
		m.mu.Unlock()
		m.t.Errorf("conversationaltest: Stream called more often than scripted")
		return func(yield func(conversational.Event, error) bool) {
			yield(nil, &ai.Error{Kind: ai.Other})
		}
	}
	s := m.scripts[0]
	m.scripts = m.scripts[1:]
	m.mu.Unlock()

	return func(yield func(conversational.Event, error) bool) {
		for _, ev := range s.Events {
			if ctx.Err() != nil {
				break
			}
			if !yield(ev, nil) {
				return
			}
			if _, done := ev.(conversational.MessageStop); done {
				return
			}
		}
		if err := ctx.Err(); err != nil {
			yield(nil, &ai.Error{Kind: ai.Other, Err: err})
		} else if s.Err != nil {
			yield(nil, s.Err)
		}
	}
}

// Describing sets the description Describe returns and returns m. The default is provider and id
// "scripted" with no settings.
func (m *Model) Describing(d ai.ModelDescription) *Model {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.desc = d
	return m
}

// Describe returns the description set by Describing.
func (m *Model) Describe() ai.ModelDescription {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.desc
}

// Requests returns the requests received so far, invalid ones included.
func (m *Model) Requests() []conversational.Request {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]conversational.Request(nil), m.requests...)
}

// TextReply is a response of one text block that ends the turn.
func TextReply(text string) Script {
	return Script{Events: textBlock(0, text, conversational.MessageStop{
		Stop:  conversational.StopEndTurn,
		Usage: ai.Usage{Input: 10, Output: 5},
	})}
}

// ToolUseReply is a response that asks for the tool name with the input JSON, which it splits over two
// ToolInputDeltas, and stops with StopToolUse.
func ToolUseReply(id, name, inputJSON string) Script {
	return Script{Events: toolUse(0, id, name, inputJSON, nil)}
}

// TextThenToolUseReply is a response of one text block followed by a tool use, ending with StopToolUse.
func TextThenToolUseReply(text, id, name, inputJSON string) Script {
	return Script{Events: toolUse(1, id, name, inputJSON, textBlock(0, text, nil))}
}

func textBlock(index int, text string, stop conversational.Event) []conversational.Event {
	evs := []conversational.Event{
		conversational.MessageStart{Role: ai.RoleAssistant, Usage: ai.Usage{Input: 10}},
		conversational.BlockStart{Index: index, Content: ai.Text{}},
		conversational.BlockDelta{Index: index, Delta: conversational.TextDelta{Text: text}},
		conversational.BlockStop{Index: index},
	}
	if stop != nil {
		evs = append(evs, stop)
	}
	return evs
}

// toolUse appends a tool use block at index to evs, which holds the events before it, or to a fresh message
// when evs is nil.
func toolUse(index int, id, name, inputJSON string, evs []conversational.Event) []conversational.Event {
	if evs == nil {
		evs = []conversational.Event{
			conversational.MessageStart{Role: ai.RoleAssistant, Usage: ai.Usage{Input: 10}},
		}
	}
	half := len(inputJSON) / 2
	return append(evs,
		conversational.BlockStart{Index: index, Content: ai.ToolUse{ID: id, Name: name}},
		conversational.BlockDelta{Index: index, Delta: conversational.ToolInputDelta{PartialJSON: inputJSON[:half]}},
		conversational.BlockDelta{Index: index, Delta: conversational.ToolInputDelta{PartialJSON: inputJSON[half:]}},
		conversational.BlockStop{Index: index},
		conversational.MessageStop{
			Stop:  conversational.StopToolUse,
			Usage: ai.Usage{Input: 10, Output: 8},
		},
	)
}
