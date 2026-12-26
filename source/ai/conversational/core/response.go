package conversational

import "go.vipengele.org/ai/core"

// StopReason is why the model stopped generating. The empty value is not a reason.
//
// The constants carry a Stop prefix because StopToolUse would otherwise collide with the ToolUse content
// type.
type StopReason string

// The reasons a generation stops.
const (
	// StopEndTurn is the model finishing its turn.
	StopEndTurn StopReason = "end_turn"
	// StopToolUse is the model asking for one or more tools to run; the response holds the ToolUse blocks.
	StopToolUse StopReason = "tool_use"
	// StopMaxTokens is the output limit being reached.
	StopMaxTokens StopReason = "max_tokens"
	// StopRefusal is the model declining to answer. A request the provider refuses outright is an ai.Error of
	// kind ai.Refused instead.
	StopRefusal StopReason = "refusal"
	// StopPause is the provider pausing a long turn; sending the conversation back with the assistant
	// message last continues it.
	StopPause StopReason = "pause"
)

// Response is one complete model turn: the assistant message, why it stopped and what it cost.
type Response struct {
	Message ai.Message
	Stop    StopReason
	Usage   ai.Usage
}
