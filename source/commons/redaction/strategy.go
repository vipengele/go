package redaction

import "fmt"

// Strategy is the part of a [Rule] that says what replaces what its [Finder] found. The Strategy
// [Marker] returns replaces it with a marker. Applying a Strategy to its own output changes
// nothing, as no Finder matches a marker. The zero Strategy is the marker "[REDACTED]".
type Strategy struct {
	tag string
}

// Marker returns the Strategy that replaces what a Finder found with the marker
// "[REDACTED:<tag>]", or "[REDACTED]" when tag is empty. Marker panics when tag is neither empty
// nor a lower-case letter or digit followed by lower-case letters, digits, ".", "_" or "-".
func Marker(tag string) Strategy {
	if tag != "" && !tagPattern.MatchString(tag) {
		panic(fmt.Sprintf("redaction: invalid marker tag %q", tag))
	}
	return Strategy{tag: tag}
}

// replacement returns the text s puts in place of what a Finder found.
func (s Strategy) replacement() string { return marker(s.tag) }

// marker returns the marker of a rule with tag, "[REDACTED]" for the empty tag.
func marker(tag string) string {
	if tag == "" {
		return redacted
	}
	return "[REDACTED:" + tag + "]"
}
