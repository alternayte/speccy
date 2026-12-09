// Package merge3 merges two edits of one text, line by line, against the text they both
// started from (docs/specs/publish-updates-pull-request.md).
package merge3

import (
	"sort"
	"strings"

	"github.com/sergi/go-diff/diffmatchpatch"
)

// Conflict is a range of base lines, 1-based and inclusive, that both sides changed in
// different ways. An insertion that both sides made at one place in different ways starts and
// ends at the line after it.
type Conflict struct {
	Start, End int
}

// hunk replaces the base lines [start, end) with lines, on one side.
type hunk struct {
	start, end int
	lines      []string
	side       int
}

// Merge returns base with the changes of ours and theirs. When both sides changed the same
// lines differently, the result is not usable and conflicts lists each such range.
func Merge(base, ours, theirs string) (string, []Conflict) {
	if ours == theirs || theirs == base {
		return ours, nil
	}
	if ours == base {
		return theirs, nil
	}
	bl := split(base)
	hs := append(hunks(base, ours, 0), hunks(base, theirs, 1)...)
	sort.SliceStable(hs, func(i, j int) bool {
		if hs[i].start != hs[j].start {
			return hs[i].start < hs[j].start
		}
		return hs[i].end < hs[j].end
	})
	var out strings.Builder
	var conflicts []Conflict
	pos := 0
	for k := 0; k < len(hs); {
		start, end := hs[k].start, hs[k].end
		group := []hunk{hs[k]}
		for k++; k < len(hs) && (hs[k].start < end || hs[k].start == start); k++ {
			group = append(group, hs[k])
			end = max(end, hs[k].end)
		}
		writeLines(&out, bl[pos:start])
		sides := map[int]bool{}
		for _, h := range group {
			sides[h.side] = true
		}
		mine := apply(bl, group, 0, start, end)
		if len(sides) == 1 {
			for side := range sides {
				out.WriteString(apply(bl, group, side, start, end))
			}
		} else if other := apply(bl, group, 1, start, end); mine == other {
			out.WriteString(mine)
		} else {
			conflicts = append(conflicts, Conflict{Start: start + 1, End: max(end, start+1)})
		}
		pos = end
	}
	writeLines(&out, bl[pos:])
	return out.String(), conflicts
}

// apply returns the base lines [start, end) with one side's hunks of group in place.
func apply(bl []string, group []hunk, side, start, end int) string {
	var b strings.Builder
	p := start
	for _, h := range group {
		if h.side != side {
			continue
		}
		writeLines(&b, bl[p:h.start])
		writeLines(&b, h.lines)
		p = h.end
	}
	writeLines(&b, bl[p:end])
	return b.String()
}

// hunks lists the changes that turn base into other, as ranges of base lines.
func hunks(base, other string, side int) []hunk {
	dmp := diffmatchpatch.New()
	a, b, lines := dmp.DiffLinesToChars(base, other)
	var out []hunk
	var cur *hunk
	i := 0
	for _, d := range dmp.DiffMain(a, b, false) {
		rs := []rune(d.Text)
		switch d.Type {
		case diffmatchpatch.DiffEqual:
			if cur != nil {
				out = append(out, *cur)
				cur = nil
			}
			i += len(rs)
		case diffmatchpatch.DiffDelete:
			if cur == nil {
				cur = &hunk{start: i, end: i, side: side}
			}
			cur.end += len(rs)
			i += len(rs)
		case diffmatchpatch.DiffInsert:
			if cur == nil {
				cur = &hunk{start: i, end: i, side: side}
			}
			for _, r := range rs {
				cur.lines = append(cur.lines, lines[r])
			}
		}
	}
	if cur != nil {
		out = append(out, *cur)
	}
	return out
}

func split(s string) []string {
	if s == "" {
		return nil
	}
	out := strings.SplitAfter(s, "\n")
	if out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	return out
}

func writeLines(b *strings.Builder, ls []string) {
	for _, l := range ls {
		b.WriteString(l)
	}
}
