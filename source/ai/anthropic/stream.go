package anthropic

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"iter"
	"strconv"
	"strings"

	sdk "github.com/anthropics/anthropic-sdk-go"
	"go.vipengele.org/ai/conversational/core"
	"go.vipengele.org/ai/core"
)

// redactedPrefix tags the Opaque of a Reasoning that carries a redacted_thinking block: the prefix followed
// by the block's data, byte for byte.
const redactedPrefix = "redacted_thinking:"

const (
	// maxHeldBytes bounds what a stream holds back for tool_use blocks that have not stopped, the size the
	// Accumulator bounds a whole response to. A held start counts blockOverhead plus its ID and name, and a
	// held delta its payload plus one byte of overhead.
	maxHeldBytes = 64 << 20
	// maxBlocks bounds the blocks one stream starts, the count the Accumulator bounds a response to.
	maxBlocks = 1024
	// blockOverhead is what a held tool_use start counts besides its ID and name, the Accumulator's charge
	// for a block start.
	blockOverhead = 64
)

// Stream validates req, maps it to a Messages call and yields the reply as neutral events. A failure before
// the first event is yielded as one *ai.Error; one after it ends the iteration with that error.
// Nothing is retried here. Leaving the iteration early closes the SDK stream and with it the response body.
//
// A tool_use block is released as one run of events when its content_block_stop arrives, so a caller that
// renders a tool call while it is produced sees nothing of that block until it ends. A block without input is
// released only by the next content block event or the end of the stream, failed or not, and is dropped when
// it is the last one of a reply cut off by the output limit.
func (m *anthropicModel) Stream(ctx context.Context, req conversational.Request) iter.Seq2[conversational.Event, error] {
	return func(yield func(conversational.Event, error) bool) {
		if err := req.Validate(); err != nil {
			yield(nil, err)
			return
		}
		p, err := m.settings.params(req)
		if err != nil {
			yield(nil, err)
			return
		}
		stream := m.client.Messages.NewStreaming(ctx, p)
		defer func() { _ = stream.Close() }()

		st := streamState{limit: maxHeldBytes}
		for !st.done {
			var evs []conversational.Event
			var err error
			if stream.Next() {
				evs, err = st.handle(stream.Current())
			} else {
				if err = stream.Err(); err == nil {
					err = io.ErrUnexpectedEOF
				}
				evs, err = st.settle(), classify(err)
			}
			for _, ev := range evs {
				if !yield(ev, nil) {
					return
				}
			}
			if err != nil {
				yield(nil, err)
				return
			}
		}
	}
}

// streamState holds what a stream's events add up to: the usage so far and the stop reason, both known in
// full only at the end.
//
// A tool_use block's events are held back until its content_block_stop and yielded together only when its
// input is empty or valid JSON, since the Accumulator fails on a malformed input before the stop reason
// arrives. The first block whose input is malformed is recorded in malformed and decided at message_stop by
// the last stop reason a message_delta carried: a reply cut off by the output limit drops the block and still ends with
// StopMaxTokens, and any other stop reason fails the stream as Other. A delta other than input_json_delta on
// a held block fails the stream as Other, since the Accumulator takes only tool input for a tool use. A
// tool_use start whose input is anything but absent, null or an empty object fails it as Other too: the
// input arrives only in deltas, and a populated start would be dropped.
//
// A tool_use block that stops with empty or whitespace-only input is either a finished call to a tool without
// parameters or one the output limit cut off before its first input. Only the block a reply ends in can have
// been cut off, so its events wait in undecided: the next content block event releases them ahead of its own,
// and message_stop or a failure releases them unless the last stop reason is StopMaxTokens, which drops them.
// A finished call without input that is the last block before that stop looks the same and is dropped too.
//
// The kind of every open block that is not held is recorded in kinds, "text" or "thinking" (redacted_thinking
// included). A recognised delta whose type does not match its block's kind fails the stream as Other:
// text_delta belongs to text, thinking_delta and signature_delta to thinking, and input_json_delta to no block
// that is not held.
//
// MessageStop is emitted only for a complete sequence: message_start seen and every started block stopped.
// A second message_start, a message_delta or block event before message_start, a start for an index already
// started, a start past maxBlocks and a delta or stop for a block that is not open fail the stream as Other;
// a message_stop that arrives with no message_start or with a block still open fails it as Unavailable, like
// a stream cut off before message_stop. A tool_use stop reason with no tool_use block emitted fails it as
// Other, since the Accumulator refuses a tool-use stop with no tool use.
//
// The starts and deltas of the blocks held back add up in held; one past limit fails the stream as Other,
// since an endpoint that never stops a tool_use block would otherwise grow memory without bound.
type streamState struct {
	started      bool
	open         map[int]bool
	seen         map[int]bool
	usage        ai.Usage
	stop         conversational.StopReason
	done         bool
	tools        map[int]*toolBlock
	kinds        map[int]string
	malformed    int
	hasMalformed bool
	emittedTool  bool
	undecided    []conversational.Event
	held         int
	limit        int
}

// toolBlock is a tool_use block held back until its stop: its start, its input and the bytes it counts in
// streamState.held.
type toolBlock struct {
	start conversational.BlockStart
	input []byte
	held  int
}

// handle maps one SDK event to zero or more neutral events, preceded by the undecided ones when ev is a
// content block event or fails the stream.
func (s *streamState) handle(ev sdk.MessageStreamEventUnion) ([]conversational.Event, error) {
	var released []conversational.Event
	if strings.HasPrefix(ev.Type, "content_block_") {
		released = s.release()
	}
	evs, err := s.translate(ev)
	if err != nil {
		evs = s.settle()
	}
	return append(released, evs...), err
}

// settle returns the undecided events of a stream that has ended, or none when the output limit cut it off.
func (s *streamState) settle() []conversational.Event {
	if s.stop == conversational.StopMaxTokens {
		return nil
	}
	return s.release()
}

// release returns the undecided events and holds them no longer.
func (s *streamState) release() []conversational.Event {
	evs := s.undecided
	s.undecided = nil
	if len(evs) > 0 {
		s.emittedTool = true
	}
	return evs
}

// translate maps one SDK event to its own neutral events. An event the neutral model has no place for
// (a ping, a citation) maps to none.
func (s *streamState) translate(ev sdk.MessageStreamEventUnion) ([]conversational.Event, error) {
	idx := int(ev.Index)
	if err := s.track(ev.Type, idx); err != nil {
		return nil, err
	}
	switch ev.Type {
	case "message_start":
		u := ev.Message.Usage
		s.usage = ai.Usage{
			Input: int(u.InputTokens), Output: int(u.OutputTokens),
			CacheRead: int(u.CacheReadInputTokens), CacheWrite: int(u.CacheCreationInputTokens),
		}
		return []conversational.Event{conversational.MessageStart{Role: ai.RoleAssistant, Usage: s.usage}}, nil
	case "content_block_start":
		b := ev.ContentBlock
		switch b.Type {
		case "text":
			s.setKind(idx, "text")
			return []conversational.Event{conversational.BlockStart{Index: idx, Content: ai.Text{}}}, nil
		case "tool_use":
			if in, ok := b.Input.(map[string]any); b.Input != nil && (!ok || len(in) > 0) {
				return nil, &ai.Error{Kind: ai.Other, Err: protocolError("tool_use block " + strconv.Itoa(idx) + " starts with input")}
			}
			n := blockOverhead + len(b.ID) + len(b.Name)
			s.held += n
			if s.held > s.limit {
				return nil, &ai.Error{Kind: ai.Other, Err: heldTooLarge(idx)}
			}
			if s.tools == nil {
				s.tools = map[int]*toolBlock{}
			}
			s.tools[idx] = &toolBlock{start: conversational.BlockStart{Index: idx, Content: ai.ToolUse{ID: b.ID, Name: b.Name}}, held: n}
			return nil, nil
		case "thinking":
			s.setKind(idx, "thinking")
			return []conversational.Event{conversational.BlockStart{Index: idx, Content: ai.Reasoning{}}}, nil
		case "redacted_thinking":
			s.setKind(idx, "thinking")
			return []conversational.Event{
				conversational.BlockStart{Index: idx, Content: ai.Reasoning{}},
				conversational.BlockDelta{Index: idx, Delta: conversational.OpaqueDelta{Data: []byte(redactedPrefix + b.Data)}},
			}, nil
		}
		return nil, &ai.Error{Kind: ai.Other, Err: unsupported("content block type of block " + strconv.Itoa(idx))}
	case "content_block_delta":
		d := ev.Delta
		tb, held := s.tools[idx]
		if held && d.Type != "input_json_delta" {
			return nil, &ai.Error{Kind: ai.Other, Err: protocolError("non-input delta for tool_use block " + strconv.Itoa(idx))}
		}
		var delta conversational.Delta
		var size int
		var kind string
		switch d.Type {
		case "text_delta":
			delta, size, kind = conversational.TextDelta{Text: d.Text}, len(d.Text), "text"
		case "input_json_delta":
			delta, size = conversational.ToolInputDelta{PartialJSON: d.PartialJSON}, len(d.PartialJSON)
		case "thinking_delta":
			delta, size, kind = conversational.ReasoningDelta{Text: d.Thinking}, len(d.Thinking), "thinking"
		case "signature_delta":
			delta, size, kind = conversational.OpaqueDelta{Data: []byte(d.Signature)}, len(d.Signature), "thinking"
		default:
			return nil, nil
		}
		if !held && kind != s.kinds[idx] {
			return nil, &ai.Error{Kind: ai.Other, Err: protocolError("delta of the wrong type for block " + strconv.Itoa(idx))}
		}
		out := conversational.BlockDelta{Index: idx, Delta: delta}
		if held {
			s.held += size + 1
			tb.held += size + 1
			if s.held > s.limit {
				return nil, &ai.Error{Kind: ai.Other, Err: heldTooLarge(idx)}
			}
			tb.input = append(tb.input, d.PartialJSON...)
			return nil, nil
		}
		return []conversational.Event{out}, nil
	case "content_block_stop":
		tb, ok := s.tools[idx]
		if !ok {
			return []conversational.Event{conversational.BlockStop{Index: idx}}, nil
		}
		delete(s.tools, idx)
		s.held -= tb.held
		in := bytes.Trim(tb.input, " \t\r\n")
		if len(in) > 0 && !json.Valid(in) {
			if !s.hasMalformed {
				s.malformed, s.hasMalformed = idx, true
			}
			return nil, nil
		}
		evs := []conversational.Event{tb.start}
		if len(tb.input) > 0 {
			evs = append(evs, conversational.BlockDelta{Index: idx, Delta: conversational.ToolInputDelta{PartialJSON: string(tb.input)}})
		}
		evs = append(evs, conversational.BlockStop{Index: idx})
		if len(in) == 0 {
			s.undecided = evs
			return nil, nil
		}
		s.emittedTool = true
		return evs, nil
	case "message_delta":
		stop, err := stopReason(ev.Delta.StopReason)
		if err != nil {
			return nil, err
		}
		s.stop = stop
		// The delta's counts are cumulative; a field it leaves at zero keeps the message_start value.
		u := ev.Usage
		set := func(dst *int, v int64) {
			if v > 0 {
				*dst = int(v)
			}
		}
		set(&s.usage.Input, u.InputTokens)
		set(&s.usage.Output, u.OutputTokens)
		set(&s.usage.CacheRead, u.CacheReadInputTokens)
		set(&s.usage.CacheWrite, u.CacheCreationInputTokens)
		return nil, nil
	case "message_stop":
		if s.stop == "" || !s.started || len(s.open) > 0 {
			return nil, &ai.Error{Kind: ai.Unavailable, Err: io.ErrUnexpectedEOF}
		}
		if s.hasMalformed && s.stop != conversational.StopMaxTokens {
			return nil, &ai.Error{Kind: ai.Other, Err: malformedInput(s.malformed)}
		}
		evs := s.settle()
		if s.stop == conversational.StopToolUse && !s.emittedTool {
			return nil, &ai.Error{Kind: ai.Other, Err: protocolError("tool_use stop with no tool_use block")}
		}
		s.done = true
		return append(evs, conversational.MessageStop{Stop: s.stop, Usage: s.usage}), nil
	}
	return nil, nil
}

// setKind records the kind of the open block idx that is not held.
func (s *streamState) setKind(idx int, kind string) {
	if s.kinds == nil {
		s.kinds = map[int]string{}
	}
	s.kinds[idx] = kind
}

// track records the message and block lifecycle and refuses an event out of order. It names indexes only.
func (s *streamState) track(typ string, idx int) error {
	switch typ {
	case "message_start":
		if s.started {
			return &ai.Error{Kind: ai.Other, Err: protocolError("second message_start")}
		}
		s.started = true
		return nil
	case "message_delta", "content_block_start", "content_block_delta", "content_block_stop":
	default:
		return nil
	}
	var violation string
	switch {
	case !s.started:
		violation = typ + " before message_start"
	case typ == "content_block_start" && s.seen[idx]:
		violation = typ + " for block " + strconv.Itoa(idx) + ", which already started"
	case typ == "content_block_start" && len(s.seen) >= maxBlocks:
		violation = typ + " for block " + strconv.Itoa(idx) + " past the limit of " + strconv.Itoa(maxBlocks) + " blocks"
	case typ == "message_delta":
	case typ != "content_block_start" && !s.open[idx]:
		violation = typ + " for block " + strconv.Itoa(idx) + ", which is not open"
	}
	if violation != "" {
		return &ai.Error{Kind: ai.Other, Err: protocolError(violation)}
	}
	switch typ {
	case "content_block_start":
		if s.open == nil {
			s.open, s.seen = map[int]bool{}, map[int]bool{}
		}
		s.open[idx] = true
		s.seen[idx] = true
	case "content_block_stop":
		delete(s.open, idx)
	}
	return nil
}

// stopReason maps the provider's stop reason. A stop sequence is the model finishing its turn, and a reply
// cut off by the context window is the output limit being reached.
func stopReason(r sdk.StopReason) (conversational.StopReason, error) {
	switch r {
	case sdk.StopReasonEndTurn, sdk.StopReasonStopSequence:
		return conversational.StopEndTurn, nil
	case sdk.StopReasonMaxTokens, sdk.StopReasonModelContextWindowExceeded:
		return conversational.StopMaxTokens, nil
	case sdk.StopReasonToolUse:
		return conversational.StopToolUse, nil
	case sdk.StopReasonRefusal:
		return conversational.StopRefusal, nil
	case sdk.StopReasonPauseTurn:
		return conversational.StopPause, nil
	}
	return "", &ai.Error{Kind: ai.Other, Err: unsupported("stop reason in message_delta")}
}

type unsupported string

func (e unsupported) Error() string { return "anthropic: unsupported " + string(e) }

// malformedInput is the index of a tool_use block whose input is not valid JSON in a reply that was not cut
// off by the output limit. It never carries the input itself.
type malformedInput int

func (e malformedInput) Error() string {
	return "anthropic: tool input of block " + strconv.Itoa(int(e)) + " is not valid JSON"
}

// heldTooLarge is the index of a tool_use block whose held deltas pass the size limit. It never carries the
// input itself.
type heldTooLarge int

func (e heldTooLarge) Error() string {
	return "anthropic: tool input of block " + strconv.Itoa(int(e)) + " exceeds the size limit"
}

// protocolError is an event the Messages stream protocol does not allow at that point. It names the event and
// the block index, never content.
type protocolError string

func (e protocolError) Error() string { return "anthropic: stream protocol violation: " + string(e) }
