package redaction

import (
	"slices"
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

// The match of a path p against the keys read so far is the set of the steps the next key may be
// read by, held as len(p)+1 bools indexed by step. Position len(p), past the last step, is set when
// the keys read are the whole of a path p names. Keeping every such step makes reading one more key
// cost len(p), whatever the number of keys before it.

// start appends to dst the set of p before any key is read.
func (p jsonPath) start(dst []bool) []bool {
	n := len(dst)
	dst = append(dst, make([]bool, len(p)+1)...)
	p.reach(dst[n:], 0)
	return dst
}

// advance appends to dst the set that follows set once a key written as key and emitted as name is
// read: a wildcard step stays, as it takes any key, and a name step equal to key or name, in letter
// case, gives way to the next step.
func (p jsonPath) advance(dst, set []bool, key, name string) []bool {
	n := len(dst)
	dst = append(dst, make([]bool, len(p)+1)...)
	next := dst[n:]
	for i, step := range p {
		switch {
		case !set[i]:
		case step.wildcard:
			p.reach(next, i)
		case step.name == key || step.name == name:
			p.reach(next, i+1)
		}
	}
	return dst
}

// reach adds position i to set, and the position after it when step i is a wildcard, which matches
// no key as well. One position further is enough, as p holds no two adjacent wildcards.
func (p jsonPath) reach(set []bool, i int) {
	set[i] = true
	if i < len(p) && p[i].wildcard {
		set[i+1] = true
	}
}

// matches reports whether keys, the object keys from the root to a node with arrays left out,
// is the whole of a path p names: every name step matches one key exactly and in letter case,
// and a wildcard step matches zero or more keys.
func (p jsonPath) matches(keys []string) bool {
	set := p.start(nil)
	for _, key := range keys {
		set = p.advance(nil, set, key, key)
	}
	return set[len(p)]
}

// setStack holds one row of sets, those of every path Rule end to end, for each node of a key path,
// the node being read last. A row that sets no position is followed only by rows that set none, so it
// stands for every level below it, and dead counts those levels instead of holding a row for each. A
// path whose steps before a wildcard are matched keeps the wildcard's position set at every level
// below, so it never exhausts and each level costs one row.
type setStack struct {
	rows []bool
	dead int
}

// top returns the row of the node being read, the last width bools.
func (t *setStack) top(width int) []bool { return t.rows[len(t.rows)-width:] }

// pop moves back to the node one level up.
func (t *setStack) pop(width int) {
	if t.dead > 0 {
		t.dead--
		return
	}
	t.rows = t.rows[:len(t.rows)-width]
}

// pathSets holds the sets of every path Rule, in Rule order, for the node being read and for each
// node its key path passes through. The sets of one node lie end to end in width bools, a row of a
// [setStack], so one buffer serves a whole document.
type pathSets struct {
	rules []pathRule
	// sets match each key of the key path as written or as emitted, and emitted as emitted only.
	sets, emitted setStack
	width         int
	// split is the number of nodes emitted holds: those of the key path from its first key emitted
	// other than as written. Above them both matches are the same, and sets holds them alone.
	split int
}

// newPathSets returns the sets of rules at the root of a document.
func newPathSets(rules []pathRule) pathSets {
	s := pathSets{rules: rules}
	for _, p := range rules {
		s.sets.rows = p.path.start(s.sets.rows)
	}
	s.width = len(s.sets.rows)
	return s
}

// node returns the sets of the node being read, its keys matched as written or as emitted.
func (s *pathSets) node() []bool { return s.sets.top(s.width) }

// emittedNode returns the sets of the node being read, its keys matched only as emitted.
func (s *pathSets) emittedNode() []bool {
	if s.split == 0 {
		return s.node()
	}
	return s.emitted.top(s.width)
}

// push moves to the member of the node being read whose key is written as key and emitted as name. A
// path names the member by either, and a match by the emitted keys alone, which is all the output
// holds, takes precedence in [Redactor.claim], so it is kept apart once the two spellings differ.
func (s *pathSets) push(key, name string) {
	switch {
	case s.split > 0:
		s.descend(&s.emitted, name, name)
		s.split++
	case key != name:
		// The first row of emitted follows a row of sets, and is held even when it sets nothing, so
		// emitted has a top row whenever split is not 0.
		s.emitted.rows = s.advance(s.emitted.rows, s.node(), name, name)
		s.split++
	}
	s.descend(&s.sets, key, name)
}

// descend moves t one level down, by a key written as key and emitted as name.
func (s *pathSets) descend(t *setStack, key, name string) {
	// A level already below an exhausted row needs no scan of that row.
	if t.dead > 0 || !slices.Contains(t.top(s.width), true) {
		t.dead++
		return
	}
	t.rows = s.advance(t.rows, t.top(s.width), key, name)
}

// advance appends to dst the sets that follow parent, the sets of one node, once a key written as key
// and emitted as name is read.
func (s *pathSets) advance(dst, parent []bool, key, name string) []bool {
	for _, p := range s.rules {
		n := len(p.path) + 1
		dst = p.path.advance(dst, parent[:n], key, name)
		parent = parent[n:]
	}
	return dst
}

// pop moves back to the node the last push moved from.
func (s *pathSets) pop() {
	s.sets.pop(s.width)
	if s.split > 0 {
		s.emitted.pop(s.width)
		s.split--
	}
}
