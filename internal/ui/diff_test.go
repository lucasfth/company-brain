package ui

import (
	"strings"
	"testing"
)

func TestLineDiffShorterNewText(t *testing.T) {
	rows := lineDiff("a\nb\nc\nd", "a\nd")
	var left, right []string
	changed := 0
	for _, r := range rows {
		left = append(left, r.Left)
		right = append(right, r.Right)
		if r.Changed {
			changed++
		}
	}
	if !strings.Contains(strings.Join(left, "\n"), "b") || !strings.Contains(strings.Join(left, "\n"), "c") {
		t.Errorf("removed lines missing from left: %v", left)
	}
	if changed == 0 {
		t.Error("no changed rows marked")
	}
}

func TestLineDiffChangedSuffix(t *testing.T) {
	rows := lineDiff("a\nb\nc", "a\nb\nC")
	var changed []diffRow
	for _, r := range rows {
		if r.Changed {
			changed = append(changed, r)
		}
	}
	if len(changed) != 1 || changed[0].Left != "c" || changed[0].Right != "C" {
		t.Errorf("suffix change not isolated: %+v", changed)
	}
}
