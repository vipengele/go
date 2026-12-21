package redaction

import (
	"strconv"
	"strings"
)

// pathStep is one step of a [jsonPath]: an object key named exactly name, or, when wildcard is
// set, zero or more keys of any name.
type pathStep struct {
	name     string
	wildcard bool
}

// jsonPath is a parsed [Path] expression: the steps from the root to the node it names, matched
// against the object keys leading to a node. Two adjacent wildcards are held as one, as they match
// the same key paths.
type jsonPath []pathStep

// parsePath parses expr in the dialect [Path] describes, or panics naming what it does not
// support.
func parsePath(expr string) jsonPath {
	fail := func(why string) {
		panic("redaction: invalid path " + strconv.Quote(expr) + ": " + why)
	}
	if expr == "" {
		fail("empty expression")
	}
	if expr[0] != '$' {
		fail("missing the root $")
	}
	var p jsonPath
	add := func(s pathStep) {
		if s.wildcard && len(p) > 0 && p[len(p)-1].wildcard {
			return
		}
		p = append(p, s)
	}
	i := 1
	if i < len(expr) && expr[i] == '*' {
		add(pathStep{wildcard: true})
		i++
	}
	for i < len(expr) {
		switch expr[i] {
		case '.':
			i++
			if i < len(expr) && expr[i] == '.' {
				fail("recursive descent (..) is not supported; * matches keys at any depth")
			}
			if i < len(expr) && expr[i] == '[' {
				fail("a bracketed name follows the previous step without a dot")
			}
			if i < len(expr) && expr[i] == '*' {
				add(pathStep{wildcard: true})
				i++
				if i < len(expr) && expr[i] != '.' && expr[i] != '[' {
					fail("* stands alone in its step; a name holding * is written ['name']")
				}
				continue
			}
			end := i
			for end < len(expr) && expr[end] != '.' && expr[end] != '[' {
				end++
			}
			name := expr[i:end]
			if name == "" {
				fail("empty name")
			}
			if strings.ContainsAny(name, "*$]'\"") {
				fail("name " + strconv.Quote(name) + " holds a reserved character; write it ['name']")
			}
			add(pathStep{name: name})
			i = end
		case '[':
			name, next := parseBracket(expr, i, fail)
			add(pathStep{name: name})
			i = next
		default:
			fail("unexpected " + strconv.Quote(expr[i:i+1]) + "; a step is .name, .* or ['name']")
		}
	}
	return p
}

// parseBracket parses the bracket step ['name'] that starts at expr[i], in which \' and \\ stand
// for a quote and a backslash, and returns the name and the index after the closing bracket.
func parseBracket(expr string, i int, fail func(string)) (string, int) {
	rest := expr[i+1:]
	switch {
	case strings.HasPrefix(rest, "?"):
		fail("filters [?(...)] are not supported")
	case rest != "" && (rest[0] >= '0' && rest[0] <= '9' || rest[0] == '-' || rest[0] == ':'):
		fail("array indices [n] are not supported; a path traverses arrays and sees object keys only")
	case strings.HasPrefix(rest, "*"):
		fail("[*] is not supported; .* matches zero or more keys")
	case !strings.HasPrefix(rest, "'"):
		fail("a bracket holds a single-quoted name, as in ['a.b']")
	}
	var b strings.Builder
	j := i + 2
	for ; j < len(expr); j++ {
		c := expr[j]
		if c == '\\' && j+1 < len(expr) && (expr[j+1] == '\'' || expr[j+1] == '\\') {
			b.WriteByte(expr[j+1])
			j++
			continue
		}
		if c == '\'' {
			break
		}
		b.WriteByte(c)
	}
	if j+1 >= len(expr) || expr[j] != '\'' || expr[j+1] != ']' {
		fail("unterminated bracket")
	}
	if b.Len() == 0 {
		fail("empty name")
	}
	return b.String(), j + 2
}

// matches reports whether keys, the object keys from the root to a node with arrays left out,
// is the whole of a path p names: every name step matches one key exactly and in letter case,
// and a wildcard step matches zero or more keys.
func (p jsonPath) matches(keys []string) bool {
	// The last wildcard seen and the key it is next tried to end before: on a mismatch the
	// wildcard takes one more key and matching resumes after it.
	star, resume := -1, 0
	s, k := 0, 0
	for k < len(keys) {
		switch {
		case s < len(p) && p[s].wildcard:
			star, resume = s, k
			s++
		case s < len(p) && p[s].name == keys[k]:
			s++
			k++
		case star >= 0:
			resume++
			s, k = star+1, resume
		default:
			return false
		}
	}
	for s < len(p) && p[s].wildcard {
		s++
	}
	return s == len(p)
}
