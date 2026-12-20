package conversational

// Role is the author of a Message.
type Role string

// The roles of a Message. The system prompt is the Request's Prompt, not a role.
const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
)

// Message is one turn of a conversation: a role and its ordered content.
type Message struct {
	Role    Role
	Content []Content
}
