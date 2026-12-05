package schematest

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

func TestDiff(t *testing.T) {
	tests := []struct {
		name                 string
		committed, generated string
		want                 string
	}{
		{
			name:      "identical",
			committed: "a\nb\n",
			generated: "a\nb\n",
			want:      "",
		},
		{
			name:      "both empty",
			committed: "",
			generated: "",
			want:      "",
		},
		{
			name:      "one changed line",
			committed: "a\nb\nc\nd\ne\n",
			generated: "a\nb\nC\nd\ne\n",
			want: "@@ -1,5 +1,5 @@\n" +
				" a\n b\n-c\n+C\n d\n e\n",
		},
		{
			name:      "insert",
			committed: "a\nb\nc\n",
			generated: "a\nb\nx\nc\n",
			want: "@@ -1,3 +1,4 @@\n" +
				" a\n b\n+x\n c\n",
		},
		{
			name:      "delete",
			committed: "a\nb\nc\n",
			generated: "a\nc\n",
			want: "@@ -1,3 +1,2 @@\n" +
				" a\n-b\n c\n",
		},
		{
			name:      "trailing newline missing from the generated file",
			committed: "a\nb\n",
			generated: "a\nb",
			want: "@@ -1,2 +1,2 @@\n" +
				" a\n-b\n+b\n\\ No newline at end of file\n",
		},
		{
			name:      "trailing newline missing from the committed file",
			committed: "a\nb",
			generated: "a\nb\n",
			want: "@@ -1,2 +1,2 @@\n" +
				" a\n-b\n\\ No newline at end of file\n+b\n",
		},
		{
			name:      "empty committed file",
			committed: "",
			generated: "a\n",
			want:      "@@ -0,0 +1 @@\n+a\n",
		},
		{
			name:      "change beyond the context is left out",
			committed: "1\n2\n3\n4\n5\n6\n7\n8\n9\n",
			generated: "1\n2\n3\n4\n5\n6\n7\n8\nnine\n",
			want: "@@ -6,4 +6,4 @@\n" +
				" 6\n 7\n 8\n-9\n+nine\n",
		},
		{
			name:      "changes close together share a hunk",
			committed: "1\n2\n3\n4\n5\n6\n7\n8\n9\n10\n11\n12\n",
			generated: "1\n2\nthree\n4\n5\n6\n7\n8\n9\nten\n11\n12\n",
			want: "@@ -1,12 +1,12 @@\n" +
				" 1\n 2\n-3\n+three\n 4\n 5\n 6\n 7\n 8\n 9\n-10\n+ten\n 11\n 12\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := diff([]byte(tt.committed), []byte(tt.generated)); got != tt.want {
				t.Errorf("diff:\n%s\nwant:\n%s", got, tt.want)
			}
		})
	}
}

func numbered(format string, from, to int) string {
	var b strings.Builder
	for i := from; i <= to; i++ {
		fmt.Fprintf(&b, format+"\n", i)
	}
	return b.String()
}

// A whole-file replacement exceeds diffMaxCells, so it prints every committed line removed and then
// every generated line added, capped, without building a 25,000,000-cell table.
func TestDiffWholeFileReplacementTakesTheFallback(t *testing.T) {
	committed := numbered("old %d", 1, 5000)
	generated := numbered("new %d", 1, 5000)

	got := diff([]byte(committed), []byte(generated))

	lines := strings.Split(strings.TrimSuffix(got, "\n"), "\n")
	if len(lines) != diffMaxLines+1 {
		t.Fatalf("diff has %d lines, want %d", len(lines), diffMaxLines+1)
	}
	if lines[0] != "@@ -1,5000 +1,5000 @@" {
		t.Errorf("header = %q", lines[0])
	}
	for i, line := range lines[1:diffMaxLines] {
		if want := fmt.Sprintf("-old %d", i+1); line != want {
			t.Fatalf("line %d = %q, want %q", i+1, line, want)
		}
	}
	if want := "... 9801 more lines"; lines[diffMaxLines] != want {
		t.Errorf("last line = %q, want %q", lines[diffMaxLines], want)
	}
}

// Ten scattered changes leave a differing region inside diffMaxCells, so they are aligned line by
// line into ten separate hunks.
func TestDiffScatteredChangesAreAligned(t *testing.T) {
	committedLines := strings.SplitAfter(strings.TrimSuffix(numbered("line %d", 1, 2000), "\n"), "\n")
	generatedLines := append([]string(nil), committedLines...)
	var want strings.Builder
	for k := range 10 {
		n := 150 + 180*k
		generatedLines[n-1] = fmt.Sprintf("changed %d\n", n)
		fmt.Fprintf(&want, "@@ -%d,7 +%d,7 @@\n", n-3, n-3)
		fmt.Fprintf(&want, " line %d\n line %d\n line %d\n", n-3, n-2, n-1)
		fmt.Fprintf(&want, "-line %d\n+changed %d\n", n, n)
		fmt.Fprintf(&want, " line %d\n line %d\n line %d\n", n+1, n+2, n+3)
	}
	committed := strings.Join(committedLines, "")
	generated := strings.Join(generatedLines, "")

	if got := diff([]byte(committed), []byte(generated)); got != want.String() {
		t.Errorf("diff:\n%s\nwant:\n%s", got, want.String())
	}
}

func TestDiffCapsOutput(t *testing.T) {
	committed := numbered("a %d", 1, 150)
	generated := numbered("b %d", 1, 150)

	want := "@@ -1,150 +1,150 @@\n" +
		numbered("-a %d", 1, 150) +
		numbered("+b %d", 1, 49) +
		"... 101 more lines\n"
	if got := diff([]byte(committed), []byte(generated)); got != want {
		t.Errorf("diff:\n%s\nwant:\n%s", got, want)
	}
}

func TestDiffAtTheCapIsNotTruncated(t *testing.T) {
	committed := numbered("a %d", 1, 99)
	generated := numbered("b %d", 1, 100)

	want := "@@ -1,99 +1,100 @@\n" +
		numbered("-a %d", 1, 99) +
		numbered("+b %d", 1, 100)
	if got := diff([]byte(committed), []byte(generated)); got != want {
		t.Errorf("diff:\n%s\nwant:\n%s", got, want)
	}
}

func TestSplitLinesKeepsEmptyLines(t *testing.T) {
	got := splitLines("\na\n\nb")
	want := []string{"\n", "a\n", "\n", "b"}
	if !slices.Equal(got, want) {
		t.Errorf("splitLines = %q, want %q", got, want)
	}
}

func TestDiffWhenOneSideIsAPrefixOfTheOther(t *testing.T) {
	tests := []struct {
		name                 string
		committed, generated string
		want                 string
	}{
		{"generated shorter", "x\ny\n", "x\n", "@@ -1,2 +1 @@\n x\n-y\n"},
		{"committed shorter", "x\n", "x\ny\n", "@@ -1 +1,2 @@\n x\n+y\n"},
		{"repeated line removed", "x\nx\n", "x\n", "@@ -1,2 +1 @@\n x\n-x\n"},
		{"repeated line added", "x\n", "x\nx\n", "@@ -1 +1,2 @@\n x\n+x\n"},
		{"shared prefix and suffix overlap", "x\nx\nx\n", "x\nx\n", "@@ -1,3 +1,2 @@\n x\n x\n-x\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := diff([]byte(tt.committed), []byte(tt.generated)); got != tt.want {
				t.Errorf("diff = %q, want %q", got, tt.want)
			}
		})
	}
}

// diffMaxCells is a bound on the table of the differing region, so a region whose table holds
// exactly that many cells is still aligned and one cell more is replaced outright. The regions
// share a line, which only the alignment keeps as context.
func TestDiffTableSizeBoundary(t *testing.T) {
	region := func(prefix string, lines int) string {
		var b strings.Builder
		fmt.Fprintf(&b, "%s first\ncommon\n", prefix)
		for i := range lines - 3 {
			fmt.Fprintf(&b, "%s %d\n", prefix, i)
		}
		fmt.Fprintf(&b, "%s last\n", prefix)
		return b.String()
	}
	tests := []struct {
		name        string
		lines       int
		wantAligned bool
	}{
		{"at the bound", 1999, true},
		{"one line over", 2000, false},
		{"far over", 2100, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := diff([]byte(region("old", tt.lines)), []byte(region("new", tt.lines)))
			if aligned := strings.Contains(got, "\n common\n"); aligned != tt.wantAligned {
				t.Errorf("common line kept as context = %v, want %v", aligned, tt.wantAligned)
			}
		})
	}
}

// The first line of the committed side is the one the table's last row computes.
func TestDiffAddsBeforeRemovingWhenTheAddedLineComesFirst(t *testing.T) {
	got := diff([]byte("x\nz\n"), []byte("y\nx\nw\n"))
	want := "@@ -1,2 +1,3 @@\n+y\n x\n-z\n+w\n"
	if got != want {
		t.Errorf("diff = %q, want %q", got, want)
	}
}

// editScript keeps the lines of a longest common subsequence: replaying its kept and removed lines
// gives the committed side, its kept and added lines the generated one, and the kept lines are as
// many as the reference table finds.
func TestEditScriptIsALongestCommonSubsequence(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	randomLines := func() []string {
		lines := make([]string, rng.IntN(9))
		for i := range lines {
			lines[i] = string(rune('a'+rng.IntN(3))) + "\n"
		}
		return lines
	}
	for range 2000 {
		a, b := randomLines(), randomLines()
		var gotA, gotB []string
		kept := 0
		for _, e := range editScript(a, b) {
			if e.kind != '+' {
				gotA = append(gotA, e.line)
			}
			if e.kind != '-' {
				gotB = append(gotB, e.line)
			}
			if e.kind == ' ' {
				kept++
			}
		}
		if !slices.Equal(gotA, a) || !slices.Equal(gotB, b) {
			t.Fatalf("editScript(%q, %q) replays to %q and %q", a, b, gotA, gotB)
		}
		if want := lcsLength(a, b); kept != want {
			t.Fatalf("editScript(%q, %q) keeps %d lines, want %d", a, b, kept, want)
		}
	}
}

func lcsLength(a, b []string) int {
	table := make([][]int, len(a)+1)
	for i := range table {
		table[i] = make([]int, len(b)+1)
	}
	for i := len(a) - 1; i >= 0; i-- {
		for j := len(b) - 1; j >= 0; j-- {
			if a[i] == b[j] {
				table[i][j] = table[i+1][j+1] + 1
			} else {
				table[i][j] = max(table[i+1][j], table[i][j+1])
			}
		}
	}
	return table[0][0]
}
