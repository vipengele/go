package ai

// Role is the author of a Message.
type Role string

// The roles of a Message. The system prompt is a Prompt, not a role.
const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
)

// Message is one turn of an exchange with a model: a role and its ordered content.
type Message struct {
	Role    Role
	Content []Content
}
