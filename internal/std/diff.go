package std

import (
	"bytes"
	"fmt"
	"strings"
	"unicode/utf8"
)

const (
	// maxDiff is the largest content a diff is made for.
	maxDiff = 256 << 10
	// maxCells bounds the table of the comparison.
	maxCells = 4 << 20
	around   = 3 // lines of context
)

// diff compares two contents, in the unified format; what is binary or large
// gets a line that says so.
func diff(path string, before, after []byte) string {
	if bytes.Equal(before, after) {
		return ""
	}
	if len(before) > maxDiff || len(after) > maxDiff || !printable(before) || !printable(after) {
		return fmt.Sprintf("%s: %d bytes -> %d bytes\n", path, len(before), len(after))
	}
	a, b := lines(string(before)), lines(string(after))
	// what is the same at both ends needs no comparing
	start := 0
	for start < len(a) && start < len(b) && a[start] == b[start] {
		start++
	}
	endA, endB := len(a), len(b)
	for endA > start && endB > start && a[endA-1] == b[endB-1] {
		endA--
		endB--
	}
	type edit struct {
		op   byte
		line string
	}
	var edits []edit
	for _, l := range a[:start] {
		edits = append(edits, edit{' ', l})
	}
	n, m := endA-start, endB-start
	if n*m > maxCells {
		for _, l := range a[start:endA] {
			edits = append(edits, edit{'-', l})
		}
		for _, l := range b[start:endB] {
			edits = append(edits, edit{'+', l})
		}
	} else {
		// common[i][j]: the longest common subsequence of a[i:] and b[j:]
		common := make([][]int32, n+1)
		for i := range common {
			common[i] = make([]int32, m+1)
		}
		for i := n - 1; i >= 0; i-- {
			for j := m - 1; j >= 0; j-- {
				if a[start+i] == b[start+j] {
					common[i][j] = common[i+1][j+1] + 1
				} else {
					common[i][j] = max(common[i+1][j], common[i][j+1])
				}
			}
		}
		for i, j := 0, 0; i < n || j < m; {
			switch {
			case i < n && j < m && a[start+i] == b[start+j]:
				edits = append(edits, edit{' ', a[start+i]})
				i++
				j++
			case j >= m || i < n && common[i+1][j] >= common[i][j+1]:
				edits = append(edits, edit{'-', a[start+i]})
				i++
			default:
				edits = append(edits, edit{'+', b[start+j]})
				j++
			}
		}
	}
	for _, l := range a[endA:] {
		edits = append(edits, edit{' ', l})
	}

	var out strings.Builder
	fmt.Fprintf(&out, "--- %s\n+++ %s\n", path, path)
	lineA, lineB := 1, 1
	for i := 0; i < len(edits); {
		if edits[i].op == ' ' {
			lineA++
			lineB++
			i++
			continue
		}
		// a hunk: from here to the last change with no more than twice the
		// context after the one before
		from, to := max(0, i-around), i
		for k, quiet := i, 0; k < len(edits) && quiet <= 2*around; k++ {
			if edits[k].op == ' ' {
				quiet++
			} else {
				quiet, to = 0, k
			}
		}
		to = min(len(edits), to+1+around)
		hunkA, hunkB := lineA-(i-from), lineB-(i-from)
		countA, countB := 0, 0
		var body strings.Builder
		for _, e := range edits[from:to] {
			if e.op != '+' {
				countA++
			}
			if e.op != '-' {
				countB++
			}
			body.WriteByte(e.op)
			body.WriteString(e.line)
			if !strings.HasSuffix(e.line, "\n") {
				body.WriteString("\n\\ No newline at end of file\n")
			}
		}
		// an empty side is named by the line before it
		fmt.Fprintf(&out, "@@ -%d,%d +%d,%d @@\n%s", hunkA-empty(countA), countA, hunkB-empty(countB), countB, body.String())
		lineA, lineB = hunkA+countA, hunkB+countB
		i = to
	}
	return out.String()
}

// empty is what a range of a unified diff takes from its first line when it
// has no lines: 1, as diff counts the line before it.
func empty(n int) int {
	if n == 0 {
		return 1
	}
	return 0
}

func printable(b []byte) bool { return utf8.Valid(b) && bytes.IndexByte(b, 0) < 0 }

// lines splits s after every newline.
func lines(s string) []string {
	out := strings.SplitAfter(s, "\n")
	if out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	return out
}
