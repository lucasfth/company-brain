package ui

import "strings"

// diffRow is one side-by-side line pair; Changed marks differing lines.
type diffRow struct {
	Left    string
	Right   string
	Changed bool
}

// lineDiff builds a simple side-by-side diff by aligning the two texts on
// their common prefix and suffix and showing the differing middle blocks.
// It favours clarity over minimal edits: documents are short.
func lineDiff(oldText, newText string) []diffRow {
	oldLines := strings.Split(oldText, "\n")
	newLines := strings.Split(newText, "\n")
	// Trim the common prefix.
	p := 0
	for p < len(oldLines) && p < len(newLines) && oldLines[p] == newLines[p] {
		p++
	}
	// Trim the common suffix.
	s := 0
	for s < len(oldLines)-p && s < len(newLines)-p &&
		oldLines[len(oldLines)-1-s] == newLines[len(newLines)-1-s] {
		s++
	}
	oldMid := oldLines[p : len(oldLines)-s]
	newMid := newLines[p : len(newLines)-s]
	var rows []diffRow
	n := len(oldMid)
	if len(newMid) > n {
		n = len(newMid)
	}
	for i := 0; i < n; i++ {
		row := diffRow{}
		if i < len(oldMid) {
			row.Left = oldMid[i]
		}
		if i < len(newMid) {
			row.Right = newMid[i]
		}
		row.Changed = true
		rows = append(rows, row)
	}
	// Context rows around the change block keep the diff readable.
	const ctx = 2
	var out []diffRow
	start := p - ctx
	if start < 0 {
		start = 0
	}
	for i := start; i < p && i >= 0; i++ {
		if i < len(oldLines) {
			out = append(out, diffRow{Left: oldLines[i], Right: newLines[i]})
		}
	}
	out = append(out, rows...)
	for k := 0; k < ctx; k++ {
		i, j := p+len(oldMid)+k, p+len(newMid)+k
		if i >= len(oldLines) || j >= len(newLines) {
			break
		}
		out = append(out, diffRow{Left: oldLines[i], Right: newLines[j]})
	}
	if len(out) == 0 {
		out = append(out, diffRow{Left: "(empty)", Right: "(empty)"})
	}
	return out
}
