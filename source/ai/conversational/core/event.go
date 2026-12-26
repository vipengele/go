package conversational

import "go.vipengele.org/ai/core"

// Event is one step of a streamed response: MessageStart, BlockStart, BlockDelta, BlockStop or MessageStop.
// The interface is sealed, so a consumer handles exactly these types.
//
// A stream is one MessageStart, then for each block a BlockStart, any number of BlockDeltas and a
// BlockStop, then one MessageStop. Index names the block within the message.
type Event interface {
	event()
}

// MessageStart opens the stream with the role of the message and the usage known so far.
type MessageStart struct {
	Role  ai.Role
	Usage ai.Usage
}

// BlockStart opens the block at Index. Content is the block's initial value: Text, ToolUse or Reasoning.
// The Input of a ToolUse and the text of a Text or Reasoning are filled by the deltas that follow, so an
// adapter starts a block empty.
type BlockStart struct {
	Index   int
	Content ai.Content
}

// BlockDelta adds Delta to the block at Index. The delta type matches the block: TextDelta for Text,
// ToolInputDelta for ToolUse, ReasoningDelta and OpaqueDelta for Reasoning.
type BlockDelta struct {
	Index int
	Delta Delta
}

// BlockStop closes the block at Index. A ToolUse block's input is parsed here.
type BlockStop struct {
	Index int
}

// MessageStop closes the stream with why the model stopped and the cumulative usage of the whole response.
// The usage of a MessageStop replaces that of the MessageStart; it is not added to it. A stream with no
// MessageStop is incomplete.
type MessageStop struct {
	Stop  StopReason
	Usage ai.Usage
}

func (MessageStart) event() {}
func (BlockStart) event()   {}
func (BlockDelta) event()   {}
func (BlockStop) event()    {}
func (MessageStop) event()  {}

// Delta is the increment of a BlockDelta: TextDelta, ToolInputDelta, ReasoningDelta or OpaqueDelta. The
// interface is sealed.
type Delta interface {
	delta()
}

// TextDelta appends to a Text block.
type TextDelta struct{ Text string }

// ToolInputDelta appends a fragment of JSON to the input of a ToolUse block. Fragments are concatenated and
// the whole is parsed at BlockStop.
type ToolInputDelta struct{ PartialJSON string }

// ReasoningDelta appends to the Text of a Reasoning block.
type ReasoningDelta struct{ Text string }

// OpaqueDelta appends to the Opaque data of a Reasoning block.
type OpaqueDelta struct{ Data []byte }

func (TextDelta) delta()      {}
func (ToolInputDelta) delta() {}
func (ReasoningDelta) delta() {}
func (OpaqueDelta) delta()    {}
