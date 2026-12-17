package conversational

import "encoding/json"

// ToolSpec describes a tool to the model: its name, a description and the JSON Schema of its input.
// Uncached marks a tool that may vary between requests, so it follows the cacheable ones.
type ToolSpec struct {
	Name        string
	Description string
	Uncached    bool
	schema      json.RawMessage
}

// Schema returns the JSON Schema document of the tool's input.
func (s ToolSpec) Schema() json.RawMessage { return s.schema }

// ToolSet is the tools a Request offers. The zero value is the empty set.
type ToolSet struct {
	specs []ToolSpec
}

// Specs returns the tools in order.
func (s ToolSet) Specs() []ToolSpec { return s.specs }

func newToolSet(specs ...ToolSpec) ToolSet { return ToolSet{specs: specs} }
