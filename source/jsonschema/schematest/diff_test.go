package schematest

import (
	"fmt"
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
