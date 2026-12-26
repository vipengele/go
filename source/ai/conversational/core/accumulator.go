package conversational

import (
	"bytes"
	"encoding/json"
	"errors"
	"strconv"

	"go.vipengele.org/ai/core"
)

const (
	// maxResponseBytes bounds the bytes of block starts and of text, reasoning, opaque and tool-input deltas
	// one Accumulator takes, each delta also counting deltaOverhead.
	maxResponseBytes = 64 << 20
	// maxBlocks bounds the blocks one Accumulator starts.
	maxBlocks = 1024
	// blockOverhead is what a block start costs the size budget besides its initial content.
	blockOverhead = 64
	// deltaOverhead is what a delta costs the size budget besides its payload, so a stream of empty deltas
	// still reaches the limit.
	deltaOverhead = 1
)

// protocolError is the *ai.Error of a stream that breaks the event order or carries a malformed block. Its
// text names the event and the index, never the content of a block.
func protocolError(msg string) error {
	return &ai.Error{Kind: ai.Other, Err: ai.Printable(errors.New(msg))}
}

// Accumulator folds the Events of a stream into a Response. The zero value is ready to use.
//
// Add returns an *ai.Error of kind ai.Other for an event out of order: an event before MessageStart, a second
// MessageStart, an event after MessageStop, a delta or stop for a block never started, a block started
// twice, a delta that does not match its block, an unsupported block content, a tool use that starts with
// input, or tool input that is not valid JSON. A MessageStop with no stop reason, or with the stop reason StopToolUse when no completed block
// is a ToolUse, is also an error, and leaves the Accumulator not done. The deltas of a response may total
// at most 64 MiB, counting each block start as a fixed overhead plus its initial content (a tool use's ID and
// name included) and each delta as a fixed overhead plus its payload, and a response may start at most 1024 blocks; the event that passes either is an error. The text of such an error names the problem and
// the block index, never content. After an error the Accumulator is unusable.
//
// The final usage is the MessageStop's when that event arrived, else the MessageStart's.
type Accumulator struct {
	started, done bool
	role          ai.Role
	stop          StopReason
	usage         ai.Usage
	content       []ai.Content
	open          map[int]*openBlock
	seen          map[int]bool
	total, limit  int // bytes taken so far; limit is maxResponseBytes when zero
}

// openBlock is a started block: its initial content and the bytes its deltas have added.
type openBlock struct {
	content ai.Content
	text    []byte
	opaque  []byte
	input   []byte
}

// Add applies one event.
func (a *Accumulator) Add(ev Event) error {
	if a.done {
		return protocolError("event after the message stop")
	}
	if ms, ok := ev.(MessageStart); ok {
		if a.started {
			return protocolError("second message start")
		}
		a.started, a.role, a.usage = true, ms.Role, ms.Usage
		return nil
	}
	if !a.started {
		return protocolError("event before the message start")
	}
	switch ev := ev.(type) {
	case BlockStart:
		return a.start(ev)
	case BlockDelta:
		return a.delta(ev)
	case BlockStop:
		return a.stopBlock(ev.Index)
	case MessageStop:
		if len(a.open) > 0 {
			return protocolError("message stop with a block still open")
		}
		if ev.Stop == "" {
			return protocolError("message stop with no stop reason")
		}
		if ev.Stop == StopToolUse && !a.hasToolUse() {
			return protocolError("tool-use stop with no tool use")
		}
		a.done, a.stop, a.usage = true, ev.Stop, ev.Usage
		return nil
	}
	return protocolError("unknown event")
}

func (a *Accumulator) hasToolUse() bool {
	for _, c := range a.content {
		if _, ok := c.(ai.ToolUse); ok {
			return true
		}
	}
	return false
}

// take counts n bytes against the size budget.
func (a *Accumulator) take(index, n int) error {
	limit := a.limit
	if limit == 0 {
		limit = maxResponseBytes
	}
	a.total += n
	if a.total > limit {
		return protocolError("response exceeds the size limit at block " + strconv.Itoa(index))
	}
	return nil
}

func (a *Accumulator) start(ev BlockStart) error {
	if a.seen[ev.Index] {
		return protocolError("block " + strconv.Itoa(ev.Index) + " started twice")
	}
	switch ev.Content.(type) {
	case ai.Text, ai.ToolUse, ai.Reasoning:
	default:
		return protocolError("block " + strconv.Itoa(ev.Index) + " starts with content a response cannot hold")
	}
	if tu, ok := ev.Content.(ai.ToolUse); ok && len(tu.Input) > 0 {
		return protocolError("block " + strconv.Itoa(ev.Index) + " starts a tool use with input")
	}
	if len(a.seen) >= maxBlocks {
		return protocolError("block " + strconv.Itoa(ev.Index) + " starts past the limit of " + strconv.Itoa(maxBlocks) + " blocks")
	}
	n := blockOverhead
	switch c := ev.Content.(type) {
	case ai.Text:
		n += len(c.Text)
	case ai.ToolUse:
		n += len(c.ID) + len(c.Name)
	case ai.Reasoning:
		n += len(c.Text) + len(c.Opaque)
	}
	if err := a.take(ev.Index, n); err != nil {
		return err
	}
	if a.open == nil {
		a.open, a.seen = map[int]*openBlock{}, map[int]bool{}
	}
	a.open[ev.Index] = &openBlock{content: ev.Content}
	a.seen[ev.Index] = true
	return nil
}

func (a *Accumulator) delta(ev BlockDelta) error {
	b, ok := a.open[ev.Index]
	if !ok {
		return protocolError("delta for block " + strconv.Itoa(ev.Index) + ", which is not open")
	}
	switch d := ev.Delta.(type) {
	case TextDelta:
		if _, ok := b.content.(ai.Text); ok {
			if err := a.take(ev.Index, deltaOverhead+len(d.Text)); err != nil {
				return err
			}
			b.text = append(b.text, d.Text...)
			return nil
		}
	case ToolInputDelta:
		if _, ok := b.content.(ai.ToolUse); ok {
			if err := a.take(ev.Index, deltaOverhead+len(d.PartialJSON)); err != nil {
				return err
			}
			b.input = append(b.input, d.PartialJSON...)
			return nil
		}
	case ReasoningDelta:
		if _, ok := b.content.(ai.Reasoning); ok {
			if err := a.take(ev.Index, deltaOverhead+len(d.Text)); err != nil {
				return err
			}
			b.text = append(b.text, d.Text...)
			return nil
		}
	case OpaqueDelta:
		if _, ok := b.content.(ai.Reasoning); ok {
			if err := a.take(ev.Index, deltaOverhead+len(d.Data)); err != nil {
				return err
			}
			b.opaque = append(b.opaque, d.Data...)
			return nil
		}
	}
	return protocolError("delta of the wrong type for block " + strconv.Itoa(ev.Index))
}

func (a *Accumulator) stopBlock(index int) error {
	b, ok := a.open[index]
	if !ok {
		return protocolError("stop for block " + strconv.Itoa(index) + ", which is not open")
	}
	var c ai.Content
	switch v := b.content.(type) {
	case ai.Text:
		v.Text += string(b.text)
		c = v
	case ai.Reasoning:
		v.Text += string(b.text)
		v.Opaque = append(v.Opaque[:len(v.Opaque):len(v.Opaque)], b.opaque...)
		c = v
	case ai.ToolUse:
		in := bytes.Trim(b.input, " \t\r\n")
		if len(in) == 0 {
			in = []byte("{}")
		}
		if !json.Valid(in) {
			return protocolError("tool input of block " + strconv.Itoa(index) + " is not valid JSON")
		}
		v.Input = json.RawMessage(bytes.Clone(in))
		c = v
	}
	delete(a.open, index)
	a.content = append(a.content, c)
	return nil
}

// Response returns the message built from the completed blocks, in the order they completed, with the stop
// reason and usage known so far. The stop reason is empty until MessageStop.
func (a *Accumulator) Response() *Response {
	return &Response{
		Message: ai.Message{Role: a.role, Content: append([]ai.Content(nil), a.content...)},
		Stop:    a.stop,
		Usage:   a.usage,
	}
}
