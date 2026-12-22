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
	// findPath locates the node a JSONPath names.
	findPath
)

// Finder is the part of a [Rule] that locates what is sensitive: the node a JSONPath names
// ([Path]), a field by its normalised name ([Name]), the token after a prefix ([Prefix]) or a
// match of a pattern with a validator ([Pattern]). Its contract is sealed: a Finder is built only by those
// functions and the Policies of a [Redaction], since idempotence, never matching a marker and failing
// closed cannot be trusted to an arbitrary implementation. A validator passed to [Pattern] is the extension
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
	// path is the parsed expression of a path Finder.
	path jsonPath
}

// Path returns the Finder of the nodes the JSONPath expr names. A path reads structure, so it
// finds nothing in plain text. [Redactor.JSONBytes], [Redactor.Value] and [Redactor.Content], for
// JSON content, apply a path Rule, a [Writer] applies it to each complete line that is a JSON
// document, but not to a line it writes in pieces, and commons/logging applies it to the message
// and attributes of a record. [Redactor.Text], [Redactor.JSON], [Redactor.String],
// [Redactor.Strings] and Content, for text content, do not. Its dialect is:
//
//   - $ is the root, and every expression starts with it; $ alone names the root.
//   - .name is the key name, matched exactly and in letter case, against the key as the Redactor
//     redacts it or as written. A Rule that claims a node by its keys as redacted wins over one that
//     needs a key as written, whatever their order; when it comes after that Rule and its Strategy
//     is [Mask] or [Partial], it writes its marker. A name runs to the next "." or "[" and holds
//     none of *, $, ], ' or ".
//   - ['name'] is the key name written in brackets, for a name holding a dot or a reserved
//     character: $['a.b'] is the single key "a.b". Inside the quotes, \' is a quote and \\ a
//     backslash.
//   - .* is zero or more keys of any name, at any depth. Directly after the root it may be
//     written without the dot: $*.name is $.*.name.
//
// An array adds no step: a path sees object keys only and traverses an array, so $.patients.name
// is the name of every element of patients. A path matches the whole key path of a node, from
// the root to the node: $*.patient.*.name finds patient.name and visit.patient.address.name, but
// not patients.name or patient.names.
//
// Path panics when expr is not in the dialect, naming what it does not support: an empty
// expression, one without the root $, an empty name, an unterminated bracket, recursive descent
// (..), filters ([?(...)]), array indices ([0]) and [*].
func Path(expr string) Finder {
	return Finder{kind: findPath, path: parsePath(expr)}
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
