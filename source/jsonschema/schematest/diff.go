package schematest

import (
	"fmt"
	"strings"
)

const (
	// diffContext is the number of unchanged lines printed around each change.
	diffContext = 3
	// diffMaxCells bounds the LCS table. A differing region that would need more cells is printed
	// as every committed line removed and then every generated line added, so a whole-file
	// replacement costs time and memory linear in its length instead of quadratic.
	diffMaxCells = 4_000_000
	// diffMaxLines caps the printed diff; the rest is summarised as "... N more lines".
	diffMaxLines = 200
)

// edit is one line of an edit script: ' ' keeps the line, '-' removes a committed line and '+'
// adds a generated one. A line holds its terminating newline, except a last line that has none.
type edit struct {
	kind byte
	line string
}

// diff returns a unified diff from committed to generated, with @@ hunk headers and three lines of
// context, or "" when the two are identical. A last line without a newline is followed by
// "\ No newline at end of file", so a difference in the trailing newline alone is visible. The
// output is at most diffMaxLines lines, followed by "... N more lines" when longer.
func diff(committed, generated []byte) string {
	if string(committed) == string(generated) {
		return ""
	}
	a, b := splitLines(string(committed)), splitLines(string(generated))
	lines := render(editScript(a, b))
	if len(lines) > diffMaxLines {
		rest := len(lines) - diffMaxLines
		lines = append(lines[:diffMaxLines], fmt.Sprintf("... %d more lines", rest))
	}
	return strings.Join(lines, "\n") + "\n"
}

// splitLines splits s after each newline, keeping it, so that "b\n" and a final "b" differ.
func splitLines(s string) []string {
	var lines []string
	for s != "" {
		i := strings.IndexByte(s, '\n')
		if i < 0 {
			lines = append(lines, s)
			break
		}
		lines = append(lines, s[:i+1])
		s = s[i+1:]
	}
	return lines
}

// editScript turns a into b: the common prefix and suffix are kept and the region between them is
// aligned by a longest common subsequence, or replaced outright when its table exceeds
// diffMaxCells.
func editScript(a, b []string) []edit {
	prefix := 0
	for prefix < len(a) && prefix < len(b) && a[prefix] == b[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(a)-prefix && suffix < len(b)-prefix &&
		a[len(a)-1-suffix] == b[len(b)-1-suffix] {
		suffix++
	}

	script := make([]edit, 0, len(a)+len(b)-prefix-suffix)
	for _, line := range a[:prefix] {
		script = append(script, edit{' ', line})
	}
	midA, midB := a[prefix:len(a)-suffix], b[prefix:len(b)-suffix]
	if (len(midA)+1)*(len(midB)+1) > diffMaxCells {
		for _, line := range midA {
			script = append(script, edit{'-', line})
		}
		for _, line := range midB {
			script = append(script, edit{'+', line})
		}
	} else {
		script = append(script, align(midA, midB)...)
	}
	for _, line := range a[len(a)-suffix:] {
		script = append(script, edit{' ', line})
	}
	return script
}

// align is the edit script of a longest common subsequence of a and b. Where the two diverge it
// removes before it adds, so a changed line reads as "-" then "+".
func align(a, b []string) []edit {
	n, m := len(a), len(b)
	width := m + 1
	// lcs[i*width+j] is the length of a longest common subsequence of a[i:] and b[j:].
	lcs := make([]int32, (n+1)*width)
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			switch {
			case a[i] == b[j]:
				lcs[i*width+j] = lcs[(i+1)*width+j+1] + 1
			case lcs[(i+1)*width+j] >= lcs[i*width+j+1]:
				lcs[i*width+j] = lcs[(i+1)*width+j]
			default:
				lcs[i*width+j] = lcs[i*width+j+1]
			}
		}
	}

	script := make([]edit, 0, n+m)
	i, j := 0, 0
	for i < n && j < m {
		switch {
		case a[i] == b[j]:
			script = append(script, edit{' ', a[i]})
			i++
			j++
		case lcs[(i+1)*width+j] >= lcs[i*width+j+1]:
			script = append(script, edit{'-', a[i]})
			i++
		default:
			script = append(script, edit{'+', b[j]})
			j++
		}
	}
	for ; i < n; i++ {
		script = append(script, edit{'-', a[i]})
	}
	for ; j < m; j++ {
		script = append(script, edit{'+', b[j]})
	}
	return script
}

// render groups the script into hunks and returns the output lines, without newlines. Changes
// separated by at most twice diffContext unchanged lines share a hunk.
func render(script []edit) []string {
	var out []string
	// oldBefore[k] and newBefore[k] count the committed and generated lines before script[k].
	oldBefore := make([]int, len(script)+1)
	newBefore := make([]int, len(script)+1)
	for k, e := range script {
		oldBefore[k+1], newBefore[k+1] = oldBefore[k], newBefore[k]
		if e.kind != '+' {
			oldBefore[k+1]++
		}
		if e.kind != '-' {
			newBefore[k+1]++
		}
	}

	k := 0
	for k < len(script) {
		if script[k].kind == ' ' {
			k++
			continue
		}
		start := max(0, k-diffContext)
		end := k
		for {
			for end < len(script) && script[end].kind != ' ' {
				end++
			}
			next := end
			for next < len(script) && script[next].kind == ' ' {
				next++
			}
			if next == len(script) || next-end > 2*diffContext {
				break
			}
			end = next
		}
		end = min(len(script), end+diffContext)

		out = append(out, fmt.Sprintf("@@ -%s +%s @@",
			hunkRange(oldBefore[start], oldBefore[end]-oldBefore[start]),
			hunkRange(newBefore[start], newBefore[end]-newBefore[start])))
		for _, e := range script[start:end] {
			out = append(out, string(e.kind)+strings.TrimSuffix(e.line, "\n"))
			if !strings.HasSuffix(e.line, "\n") {
				out = append(out, `\ No newline at end of file`)
			}
		}
		k = end
	}
	return out
}

// hunkRange formats one side of a hunk header. An empty range names the line before it, and a
// count of one is left out, as diff -u writes them.
func hunkRange(before, count int) string {
	switch count {
	case 0:
		return fmt.Sprintf("%d,0", before)
	case 1:
		return fmt.Sprintf("%d", before+1)
	default:
		return fmt.Sprintf("%d,%d", before+1, count)
	}
}
