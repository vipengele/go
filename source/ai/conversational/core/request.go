package conversational

import "go.vipengele.org/ai/core"

// Request is a conversation to continue: the system prompt, the tools the model may use and the messages so
// far. Model settings (temperature, output limit, thinking) belong to the Model, not to the Request.
type Request struct {
	System   ai.Prompt
	Tools    ToolSet
	Messages []ai.Message
}
