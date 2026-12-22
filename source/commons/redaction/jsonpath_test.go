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
