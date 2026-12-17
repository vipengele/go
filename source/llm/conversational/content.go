package conversational

import "encoding/json"

// Content is one block of a Message: Text, ToolUse, ToolResult, Image or Reasoning. The interface is
// sealed, so an adapter handles exactly these types, used by value. Validate rejects any other
// implementation, pointers and nil included.
type Content interface {
	// cached reports whether the block carries the cacheable mark; a block with no mark reports false.
	cached() bool
}

// ToolUse is the model's request to run a tool. ID ties it to the ToolResult that answers it, and Input is
// the JSON document the tool's schema describes.
type ToolUse struct {
	ID    string
	Name  string
	Input json.RawMessage
	Cache bool
}

// ToolResult answers a ToolUse in the user message that follows it. Its Content is Text and Image only, and
// none of it is marked cacheable; the mark belongs to the result itself.
type ToolResult struct {
	ToolUseID string
	Content   []Content
	IsError   bool
	Cache     bool
}

// Image is an image the model reads. Data is the raw bytes, not base64, and MediaType is its MIME type.
type Image struct {
	MediaType string
	Data      []byte
	Cache     bool
}

// Reasoning is the model's reasoning. Opaque is the provider's own data, owned by the adapter that wrote it:
// the conversation returns it to the provider untouched. It carries no cacheable mark and never breaks the
// leading run of cacheable content.
type Reasoning struct {
	Text   string
	Opaque []byte
}

func (t Text) cached() bool       { return t.Cache }
func (t ToolUse) cached() bool    { return t.Cache }
func (t ToolResult) cached() bool { return t.Cache }
func (i Image) cached() bool      { return i.Cache }
func (Reasoning) cached() bool    { return false }
