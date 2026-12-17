package conversational

import (
	"fmt"
	"slices"
)

// ToolSet is the tools a Request offers, cacheable ones first. The zero value is the empty set. A ToolSet is
// immutable and safe for concurrent use.
type ToolSet struct {
	tools []Tool
	index map[string]int // position in tools by name; nil in the zero value
}

// NewToolSet returns the set of tools, which must have unique names and be built by NewTool. The cacheable
// tools come first and the uncached ones after them, each group in the order given.
func NewToolSet(tools ...Tool) (ToolSet, error) {
	seen := make(map[string]bool, len(tools))
	for i, t := range tools {
		if t.run == nil {
			return ToolSet{}, fmt.Errorf("conversational: tool %d is not built by NewTool", i)
		}
		if seen[t.spec.Name] {
			return ToolSet{}, fmt.Errorf("conversational: tool %d: duplicate name %q", i, t.spec.Name)
		}
		seen[t.spec.Name] = true
	}
	sorted := slices.Clone(tools)
	slices.SortStableFunc(sorted, func(a, b Tool) int {
		switch {
		case a.spec.Uncached == b.spec.Uncached:
			return 0
		case b.spec.Uncached:
			return -1
		default:
			return 1
		}
	})
	index := make(map[string]int, len(sorted))
	for i, t := range sorted {
		index[t.spec.Name] = i
	}
	return ToolSet{tools: sorted, index: index}, nil
}

// Specs returns the descriptions of the tools in order.
func (s ToolSet) Specs() []ToolSpec {
	specs := make([]ToolSpec, len(s.tools))
	for i, t := range s.tools {
		specs[i] = t.spec
	}
	return specs
}

// lookup returns the tool named name.
func (s ToolSet) lookup(name string) (Tool, bool) {
	i, ok := s.index[name]
	if !ok {
		return Tool{}, false
	}
	return s.tools[i], true
}
