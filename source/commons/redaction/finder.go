package redaction

import (
	"regexp"
	"slices"
)

// finderKind is what a [Finder] locates.
type finderKind uint8

const (
	// findNothing is the zero Finder, which locates nothing.
	findNothing finderKind = iota
	// findName locates the value of a field by its normalised name.
	findName
	// findPrefix locates the token after a prefix.
	findPrefix
	// findPattern locates a match of a pattern that its validator accepts.
	findPattern
)

// Finder is the part of a [Rule] that locates what is sensitive: a field by its normalised name
// ([Name]), the token after a prefix ([Prefix]) or a match of a pattern with a validator
// ([Pattern]). Its contract is sealed: a Finder is built only by those functions and the
// Policies of a [Redaction], since idempotence, never matching a marker and failing closed cannot
// be trusted to an arbitrary implementation. A validator passed to [Pattern] is the extension
// point. The zero Finder locates nothing.
type Finder struct {
	kind finderKind
	// names are the field names of a name Finder, and words those among them that are ordinary
	// words, which a "Name:" in text matches only after a delimiter.
	names, words []string
	// prefixes are the prefixes of a prefix Finder, matched in any letter case when fold is set.
	prefixes []string
	fold     bool
	// re, validate and find are the pattern of a pattern Finder, as [valueRule] reads them.
	re       *regexp.Regexp
	validate func(string) bool
	find     func(s string, start, end int) (spans [][2]int, covered int)
}

// Name returns the Finder of the fields named names, matched normalised at any depth: in any
// letter case and ignoring "_", "-", "'", spaces and camelCase boundaries, and only as the whole
// name, as [Redaction] describes. It reads the value after "Name:" in text and the value of the
// key "Name" in JSON. An empty name is ignored.
func Name(names ...string) Finder {
	return Finder{kind: findName, names: slices.Clone(names)}
}

// Prefix returns the Finder of the token after each of prefixes, matched in the letter case it is
// written in: the run of the characters [A-Za-z0-9_+/=.~-] that follows the prefix. A prefix with
// none of those characters after it is not found, and an empty prefix is ignored. The prefix stays
// in place and the token is replaced.
func Prefix(prefixes ...string) Finder {
	return Finder{kind: findPrefix, prefixes: slices.Clone(prefixes)}
}

// Pattern returns the Finder of the matches of re that validate reports true for, or of every
// match when validate is nil; validate may be called from several goroutines at once, and gives
// the same answer for the same match on every call, as a [Redactor] caches the names it redacts. A
// match
// inside a marker is not found, nor, in a JSON line, one that holds a quote or a backslash, as it
// would cross the bounds of a string. Pattern panics when re is nil.
func Pattern(re *regexp.Regexp, validate func(match string) bool) Finder {
	if re == nil {
		panic("redaction: nil pattern")
	}
	return Finder{kind: findPattern, re: re, validate: validate}
}
