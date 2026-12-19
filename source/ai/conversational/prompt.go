package conversational

// Text is a piece of text, in a Prompt or in the content of a Message.
//
// Cache marks it as part of the stable prefix of the conversation, which the adapter lets the provider
// cache. An unmarked item may vary between requests, so it follows every marked one.
type Text struct {
	Text  string
	Cache bool
}

// Prompt is the system prompt: ordered blocks of text.
type Prompt []Text
