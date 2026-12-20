package conversational

// Request is a conversation to continue: the system prompt, the tools the model may use and the messages so
// far. Model settings (temperature, output limit, thinking) belong to the Model, not to the Request.
type Request struct {
	System   Prompt
	Tools    ToolSet
	Messages []Message
}
