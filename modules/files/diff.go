package files

import (
	"strings"
)

// A file is compared with a snapshot of it line by line, with Myers'
// algorithm, after the lines both start and end with are set aside, as
// edits usually touch a few places of a long file.

// DiffLine is one line of a difference.
type DiffLine struct {
	// Kind is same for a line both have, removed for one only the
	// snapshot has and added for one only the file has now.
	Kind string `json:"kind" enum:"same,removed,added" doc:"same for a line both have, removed for one only the snapshot has, added for one only the file has now"`
	Text string `json:"text" doc:"The line, without its line break"`
}

// DiffHunk is a stretch of a file that changed, with lines around it.
type DiffHunk struct {
	OldStart int        `json:"oldStart" doc:"The first line of the stretch in the snapshot, from 1"`
	OldLines int        `json:"oldLines" doc:"How many lines of the snapshot the stretch shows"`
	NewStart int        `json:"newStart" doc:"The first line of the stretch in the file now, from 1"`
	NewLines int        `json:"newLines" doc:"How many lines of the file now the stretch shows"`
	Lines    []DiffLine `json:"lines" doc:"The lines of the stretch"`
}

// Limits of a comparison.
const (
	diffContext  = 3
	diffMaxLines = 200000
	diffMaxEdits = 2000
)

type edit struct {
	kind string
	text string
}

// diffText compares two texts and returns the stretches that changed, and
// how many lines were added and removed. ok is false when they differ too
// much to compare.
func diffText(before, after string) (hunks []DiffHunk, added, removed int, ok bool) {
	a, b := splitLines(before), splitLines(after)
	if len(a)+len(b) > diffMaxLines {
		return nil, 0, 0, false
	}
	edits, ok := diffLines(a, b)
	if !ok {
		return nil, 0, 0, false
	}
	for _, e := range edits {
		switch e.kind {
		case "added":
			added++
		case "removed":
			removed++
		}
	}
	return hunksOf(edits), added, removed, true
}

// splitLines splits text into lines without their breaks; a text ending
// in a line break has no empty line after it.
func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	lines := strings.Split(s, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	for i, l := range lines {
		lines[i] = strings.TrimSuffix(l, "\r")
	}
	return lines
}

// diffLines returns the edits that turn a into b.
func diffLines(a, b []string) ([]edit, bool) {
	prefix := 0
	for prefix < len(a) && prefix < len(b) && a[prefix] == b[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(a)-prefix && suffix < len(b)-prefix && a[len(a)-1-suffix] == b[len(b)-1-suffix] {
		suffix++
	}
	middle, ok := myers(a[prefix:len(a)-suffix], b[prefix:len(b)-suffix])
	if !ok {
		return nil, false
	}
	out := make([]edit, 0, prefix+len(middle)+suffix)
	for _, l := range a[:prefix] {
		out = append(out, edit{"same", l})
	}
	out = append(out, middle...)
	for _, l := range a[len(a)-suffix:] {
		out = append(out, edit{"same", l})
	}
	return out, true
}

// myers finds the shortest edit script between a and b, keeping for each
// round only the furthest points of the diagonals it reached.
func myers(a, b []string) ([]edit, bool) {
	n, m := len(a), len(b)
	if n == 0 || m == 0 {
		out := make([]edit, 0, n+m)
		for _, l := range a {
			out = append(out, edit{"removed", l})
		}
		for _, l := range b {
			out = append(out, edit{"added", l})
		}
		return out, true
	}
	limit := min(n+m, diffMaxEdits)
	offset := limit + 1
	v := make([]int, 2*limit+3)
	// trace[d] holds the furthest x of each diagonal k from -d to d as
	// round d starts.
	var trace [][]int
	for d := 0; d <= limit; d++ {
		snap := make([]int, 2*d+1)
		copy(snap, v[offset-d:offset+d+1])
		trace = append(trace, snap)
		for k := -d; k <= d; k += 2 {
			var x int
			if k == -d || (k != d && v[offset+k-1] < v[offset+k+1]) {
				x = v[offset+k+1]
			} else {
				x = v[offset+k-1] + 1
			}
			y := x - k
			for x < n && y < m && a[x] == b[y] {
				x++
				y++
			}
			v[offset+k] = x
			if x >= n && y >= m {
				return backtrack(trace, a, b, d), true
			}
		}
	}
	return nil, false
}

// backtrack walks the trace back from the end and returns the edits in
// order.
func backtrack(trace [][]int, a, b []string, d int) []edit {
	at := func(round, k int) int { return trace[round][k+round] }
	x, y := len(a), len(b)
	var rev []edit
	for ; d > 0; d-- {
		k := x - y
		var prevK int
		if k == -d || (k != d && at(d, k-1) < at(d, k+1)) {
			prevK = k + 1
		} else {
			prevK = k - 1
		}
		prevX := at(d, prevK)
		prevY := prevX - prevK
		for x > prevX && y > prevY {
			rev = append(rev, edit{"same", a[x-1]})
			x--
			y--
		}
		if x == prevX {
			rev = append(rev, edit{"added", b[y-1]})
			y--
		} else {
			rev = append(rev, edit{"removed", a[x-1]})
			x--
		}
	}
	for x > 0 && y > 0 {
		rev = append(rev, edit{"same", a[x-1]})
		x--
		y--
	}
	out := make([]edit, len(rev))
	for i, e := range rev {
		out[len(rev)-1-i] = e
	}
	return out
}

// hunksOf groups edits into stretches with a few lines of context around
// what changed.
func hunksOf(edits []edit) []DiffHunk {
	var hunks []DiffHunk
	oldLine, newLine := 1, 1
	type pos struct{ i, old, new int }
	var positions []pos
	for i, e := range edits {
		positions = append(positions, pos{i, oldLine, newLine})
		if e.kind != "added" {
			oldLine++
		}
		if e.kind != "removed" {
			newLine++
		}
	}
	for i := 0; i < len(edits); {
		if edits[i].kind == "same" {
			i++
			continue
		}
		start := max(i-diffContext, 0)
		end := i
		// Carry on while the next change is close enough to share context.
		for end < len(edits) {
			if edits[end].kind != "same" {
				end++
				continue
			}
			run := end
			for run < len(edits) && edits[run].kind == "same" {
				run++
			}
			if run < len(edits) && run-end <= 2*diffContext {
				end = run
				continue
			}
			end = min(end+diffContext, len(edits))
			break
		}
		h := DiffHunk{OldStart: positions[start].old, NewStart: positions[start].new}
		for _, e := range edits[start:end] {
			h.Lines = append(h.Lines, DiffLine{Kind: e.kind, Text: e.text})
			if e.kind != "added" {
				h.OldLines++
			}
			if e.kind != "removed" {
				h.NewLines++
			}
		}
		hunks = append(hunks, h)
		i = end
	}
	return hunks
}
