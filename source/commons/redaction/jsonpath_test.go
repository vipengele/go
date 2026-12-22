package redaction

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// TestPathMatchesTheWholeKeyPath pins the matching of a path against the object keys leading to a
// node, arrays left out: a name matches one key exactly and in letter case, a wildcard zero or
// more keys, and the expression is anchored at the root and at the node.
func TestPathMatchesTheWholeKeyPath(t *testing.T) {
	tests := []struct {
		expr string
		keys []string
		want bool
	}{
		{"$*.patient.*.name", []string{"patient", "name"}, true},
		{"$*.patient.*.name", []string{"visit", "patient", "address", "name"}, true},
		{"$*.patient.*.name", []string{"visits", "patient", "contacts", "name"}, true},
		{"$*.patient.*.name", []string{"patient", "a", "b", "c", "name"}, true},
		{"$*.patient.*.name", []string{"patient", "patient", "name"}, true},
		{"$*.patient.*.name", []string{"patients", "name"}, false},
		{"$*.patient.*.name", []string{"patient", "names"}, false},
		{"$*.patient.*.name", []string{"Patient", "name"}, false},
		{"$*.patient.*.name", []string{"patient", "Name"}, false},
		{"$*.patient.*.name", []string{"patient", "name", "first"}, false},
		{"$*.patient.*.name", []string{"patient"}, false},
		{"$*.patient.*.name", nil, false},
		{"$.*.patient.*.name", []string{"visit", "patient", "name"}, true},
		{"$.patients.name", []string{"patients", "name"}, true},
		{"$.patients.name", []string{"x", "patients", "name"}, false},
		{"$.a.b", []string{"a", "b"}, true},
		{"$.a.b", []string{"a"}, false},
		{"$.a.b", []string{"a", "b", "c"}, false},
		{"$['a.b']", []string{"a.b"}, true},
		{"$['a.b']", []string{"a", "b"}, false},
		{"$.x['a.b'].y", []string{"x", "a.b", "y"}, true},
		{`$['it\'s']`, []string{"it's"}, true},
		{`$['back\\slash']`, []string{`back\slash`}, true},
		{`$['end\\']`, []string{`end\`}, true},
		{`$['back\slash']`, []string{`back\slash`}, true},
		{"$['*']", []string{"*"}, true},
		{"$['*']", []string{"a"}, false},
		{"$.*", nil, true},
		{"$.*", []string{"a", "b"}, true},
		{"$.*.*.x", []string{"x"}, true},
		{"$.a.*", []string{"a"}, true},
		{"$.a.*", []string{"a", "b", "c"}, true},
		{"$.a.*", []string{"b"}, false},
		{"$", nil, true},
		{"$", []string{"a"}, false},
		{"$.*.a.*.a", []string{"a", "a", "b", "a"}, true},
		{"$.*.a.*.a", []string{"a", "b"}, false},
		{"$.*.a.*.b", []string{"a", "b", "a", "c", "b"}, true},
		{"$.*.a.*.b", []string{"a", "b", "a", "c"}, false},
		{"$.*.a.*.b", []string{"b", "b", "a"}, false},
		{"$.*.a.b.*.c", []string{"a", "a", "b", "c", "c"}, true},
		{"$.*.a.b.*.c", []string{"a", "c", "b", "c"}, false},
		{"$*.a", []string{"a", "a"}, true},
		{"$*.a", []string{"a", "b"}, false},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprintf("%s/%s", tt.expr, strings.Join(tt.keys, ".")), func(t *testing.T) {
			if got := Path(tt.expr).path.matches(tt.keys); got != tt.want {
				t.Errorf("Path(%q) matches %q = %v, want %v", tt.expr, tt.keys, got, tt.want)
			}
		})
	}
}

// TestPathParsesStepsAndFoldsAdjacentWildcards pins the parsed form the drivers read.
func TestPathParsesStepsAndFoldsAdjacentWildcards(t *testing.T) {
	tests := []struct {
		expr string
		want jsonPath
	}{
		{"$", nil},
		{"$*.patient", jsonPath{{wildcard: true}, {name: "patient"}}},
		{"$.*.patient", jsonPath{{wildcard: true}, {name: "patient"}}},
		{"$*.*.a.*.*", jsonPath{{wildcard: true}, {name: "a"}, {wildcard: true}}},
		{"$['a.b'].c", jsonPath{{name: "a.b"}, {name: "c"}}},
	}
	for _, tt := range tests {
		f := Path(tt.expr)
		if f.kind != findPath || !slices.Equal(f.path, tt.want) {
			t.Errorf("Path(%q) = kind %d, %v; want path %v", tt.expr, f.kind, f.path, tt.want)
		}
	}
}

// TestPathPanicsOnUnsupportedSyntax pins that an expression outside the dialect panics with text
// naming what is not supported.
func TestPathPanicsOnUnsupportedSyntax(t *testing.T) {
	tests := []struct {
		expr, want string
	}{
		{"", "empty expression"},
		{"a.b", "missing the root $"},
		{".a", "missing the root $"},
		{"$..a", "recursive descent (..)"},
		{"$.a..b", "recursive descent (..)"},
		{"$.a[?(@.b)]", "filters [?(...)]"},
		{"$.a[0]", "array indices [n]"},
		{"$.a[-1]", "array indices [n]"},
		{"$.a[*]", "[*] is not supported"},
		{"$.", "empty name"},
		{"$.a.", "empty name"},
		{"$['']", "empty name"},
		{"$['a", "unterminated bracket"},
		{"$['a'", "unterminated bracket"},
		{`$['a\`, "unterminated bracket"},
		{"$[", "single-quoted name"},
		{`$["a"]`, "single-quoted name"},
		{"$.['a']", "without a dot"},
		{"$.a*", "reserved character"},
		{"$.*a", "* stands alone"},
		{"$a", "unexpected"},
		{"$**", "unexpected"},
	}
	for _, tt := range tests {
		t.Run(tt.expr, func(t *testing.T) {
			defer func() {
				r := recover()
				msg, _ := r.(string)
				if r == nil || !strings.Contains(msg, tt.want) || !strings.HasPrefix(msg, "redaction: invalid path") {
					t.Errorf("Path(%q) panicked with %v, want a message holding %q", tt.expr, r, tt.want)
				}
			}()
			Path(tt.expr)
		})
	}
}

// TestPathSetsHoldNoRowBelowAnExhaustedLevel pins that levels no path can match below cost no row,
// under a key emitted as written or not, and that popping them returns to the sets of each level
// above, where a sibling still matches.
func TestPathSetsHoldNoRowBelowAnExhaustedLevel(t *testing.T) {
	const levels = 100
	tests := []struct {
		name      string
		key, emit string
		emitted   int // rows of emitted while below the key
	}{
		{"key emitted as written", "other", "other", 0},
		{"renamed key", "secret-other", "[REDACTED]", 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newPathSets([]pathRule{{path: Path("$.a.b").path}, {path: Path("$.a.c.d").path}})
			// matched reports whether each path ends at the node being read, in both matches.
			matched := func() [2][2]bool {
				n, e := s.node(), s.emittedNode()
				return [2][2]bool{{n[2], n[6]}, {e[2], e[6]}}
			}
			check := func(when string, sets, emitted int) {
				t.Helper()
				if len(s.sets.rows) != sets*s.width || len(s.emitted.rows) != emitted*s.width {
					t.Fatalf("%s: %d and %d bools held, want %d and %d rows of %d", when,
						len(s.sets.rows), len(s.emitted.rows), sets, emitted, s.width)
				}
			}
			s.push("a", "a")
			check("at $.a", 2, 0)
			s.push(tt.key, tt.emit)
			check("at the key", 3, tt.emitted)
			for range levels {
				s.push("b", "b")
				check("below the key", 3, tt.emitted)
				if got := matched(); got != [2][2]bool{} {
					t.Fatalf("a node below the key matches: %v", got)
				}
			}
			for range levels {
				s.pop()
				check("back up to the key", 3, tt.emitted)
			}
			s.pop()
			check("back at $.a", 2, 0)
			s.push("b", "b")
			if got, want := matched(), [2][2]bool{{true, false}, {true, false}}; got != want {
				t.Errorf("at $.a.b: matched %v, want %v", got, want)
			}
			s.pop()
			s.push("c", "c")
			s.push("d", "d")
			if got, want := matched(), [2][2]bool{{false, true}, {false, true}}; got != want {
				t.Errorf("at $.a.c.d: matched %v, want %v", got, want)
			}
		})
	}
}

// TestPathSetsExhaustEachMatchAlone pins that the emitted match exhausts and recovers while the match
// by written keys stays live, and that a renamed key below an exhausted level still has emitted sets.
func TestPathSetsExhaustEachMatchAlone(t *testing.T) {
	s := newPathSets([]pathRule{{path: Path("$.a.b.c").path}})
	s.push("a", "x")
	s.push("b", "b")
	s.push("c", "c")
	if !s.node()[3] || s.emittedNode()[3] {
		t.Errorf("at a.b.c: matched %v as written and %v as emitted, want only as written",
			s.node()[3], s.emittedNode()[3])
	}
	if len(s.sets.rows) != 4*s.width || len(s.emitted.rows) != s.width {
		t.Errorf("%d and %d bools held, want 4 rows and 1 row of %d",
			len(s.sets.rows), len(s.emitted.rows), s.width)
	}
	for range 3 {
		s.pop()
	}
	s.push("z", "z")
	s.push("y", "y")
	s.push("a", "x")
	s.push("b", "b")
	if slices.Contains(s.node(), true) || slices.Contains(s.emittedNode(), true) {
		t.Error("a node below an exhausted level has a position set")
	}
	for range 4 {
		s.pop()
	}
	s.push("w", "a")
	s.push("b", "b")
	s.push("q", "q")
	s.push("q", "q")
	s.pop()
	s.pop()
	s.push("c", "c")
	if !s.node()[3] || !s.emittedNode()[3] {
		t.Errorf("at the node emitted as a.b.c: matched %v and %v, want both",
			s.node()[3], s.emittedNode()[3])
	}
}
