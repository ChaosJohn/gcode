// Diff rendering for edit-style tool calls (ported from jcode-tui ui_diff.rs):
// line diffs for old/new string pairs, patch-text parsing for apply_patch,
// upstream's line prefixes ("3- ", "12+ ") and colors, and the "N+ M-"
// summary used on tool rows.
package tui

import (
	"encoding/json"
	"fmt"
	"strings"
)

// DiffLineKind is the direction of one rendered diff line.
type DiffLineKind int

// Diff line kinds.
const (
	DiffAdd DiffLineKind = iota
	DiffDel
)

// DiffLine is one rendered change.
type DiffLine struct {
	Kind    DiffLineKind
	Prefix  string // "3- " / "12+ " / "+" / "-"
	Content string
	Path    string // file the change belongs to, when the input names one
}

// diffAddColor / diffDelColor match upstream's tint (RGB 100,200,100 /
// 200,100,100).
func diffColor(kind DiffLineKind) string {
	if kind == DiffAdd {
		return "\x1b[38;2;100;200;100m"
	}
	return "\x1b[38;2;200;100;100m"
}

// maxDiffLinesPerTool caps how much of one change is shown inline.
const maxDiffLinesPerTool = 40

// maxDiffInputLines bounds the diff work for pathological inputs.
const maxDiffInputLines = 4000

// DiffLinesFromStrings ports generate_diff_lines_from_strings: a line diff
// with upstream prefixes, blank lines dropped and content space-trimmed.
func DiffLinesFromStrings(oldText, newText string) []DiffLine {
	oldLines := splitDiffLines(oldText)
	newLines := splitDiffLines(newText)
	edits := myersDiff(oldLines, newLines)
	lines := make([]DiffLine, 0, len(edits))
	for _, edit := range edits {
		content := strings.TrimSpace(edit.content)
		if content == "" {
			continue
		}
		if edit.kind == DiffDel {
			lines = append(lines, DiffLine{Kind: DiffDel,
				Prefix: fmt.Sprintf("%d- ", edit.index+1), Content: content})
		} else {
			lines = append(lines, DiffLine{Kind: DiffAdd,
				Prefix: fmt.Sprintf("%d+ ", edit.index+1), Content: content})
		}
	}
	return lines
}

func splitDiffLines(text string) []string {
	if text == "" {
		return nil
	}
	return strings.Split(strings.TrimRight(text, "\n"), "\n")
}

// diffEdit is one step of the edit script.
type diffEdit struct {
	kind    DiffLineKind
	index   int // 0-based line number on the source side
	content string
}

// myersDiff computes the shortest edit script (Myers O(ND)). Oversized
// inputs fall back to a plain delete-then-insert script.
func myersDiff(a, b []string) []diffEdit {
	if len(a) > maxDiffInputLines || len(b) > maxDiffInputLines {
		return naiveDiff(a, b)
	}
	n, m := len(a), len(b)
	if n == 0 && m == 0 {
		return nil
	}
	maxD := n + m
	offset := maxD
	v := make([]int, 2*maxD+2)
	trace := make([][]int, 0, maxD+1)
	for d := 0; d <= maxD; d++ {
		snapshot := make([]int, len(v))
		copy(snapshot, v)
		trace = append(trace, snapshot)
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
				return backtrackDiff(trace, a, b, offset, d)
			}
		}
	}
	return naiveDiff(a, b)
}

// backtrackDiff walks the stored frontiers and emits the edit script.
func backtrackDiff(trace [][]int, a, b []string, offset, d int) []diffEdit {
	x, y := len(a), len(b)
	edits := make([]diffEdit, 0, x+y)
	for step := d; step > 0; step-- {
		v := trace[step]
		k := x - y
		var prevK int
		if k == -step || (k != step && v[offset+k-1] < v[offset+k+1]) {
			prevK = k + 1
		} else {
			prevK = k - 1
		}
		prevX := v[offset+prevK]
		prevY := prevX - prevK
		for x > prevX && y > prevY {
			x--
			y--
			// Diagonal move: equal lines, not part of the script.
		}
		if x == prevX {
			// Vertical move: insertion from b.
			y--
			edits = append(edits, diffEdit{kind: DiffAdd, index: y, content: b[y]})
		} else {
			// Horizontal move: deletion from a.
			x--
			edits = append(edits, diffEdit{kind: DiffDel, index: x, content: a[x]})
		}
	}
	for i := 0; i < len(edits)/2; i++ {
		edits[i], edits[len(edits)-1-i] = edits[len(edits)-1-i], edits[i]
	}
	return edits
}

// naiveDiff deletes everything, then inserts everything.
func naiveDiff(a, b []string) []diffEdit {
	edits := make([]diffEdit, 0, len(a)+len(b))
	for i, line := range a {
		edits = append(edits, diffEdit{kind: DiffDel, index: i, content: line})
	}
	for i, line := range b {
		edits = append(edits, diffEdit{kind: DiffAdd, index: i, content: line})
	}
	return edits
}

// CollectDiffLines ports collect_diff_lines: read patch text (unified or
// apply_patch format) into rendered lines, tracking the current file.
func CollectDiffLines(patch string) []DiffLine {
	var lines []DiffLine
	path := ""
	for _, raw := range strings.Split(patch, "\n") {
		trimmed := strings.TrimSpace(raw)
		if p := diffFilePath(trimmed); p != "" {
			path = p
			continue
		}
		if trimmed == "" || trimmed == "..." ||
			strings.HasPrefix(trimmed, "diff --git ") ||
			strings.HasPrefix(trimmed, "index ") ||
			strings.HasPrefix(trimmed, "--- ") ||
			strings.HasPrefix(trimmed, "+++ ") ||
			strings.HasPrefix(trimmed, "@@") ||
			strings.HasPrefix(trimmed, "***") ||
			strings.HasPrefix(trimmed, "\\ No newline") {
			continue
		}
		if line, ok := parseDiffLine(raw); ok {
			line.Path = path
			lines = append(lines, line)
		}
	}
	return lines
}

// diffFilePath recognizes the file markers both patch dialects use.
func diffFilePath(trimmed string) string {
	for _, prefix := range []string{"*** Add File: ", "*** Update File: ", "*** Delete File: "} {
		if strings.HasPrefix(trimmed, prefix) {
			return nonEmptyPath(strings.TrimPrefix(trimmed, prefix))
		}
	}
	for _, prefix := range []string{"+++ ", "--- "} {
		if strings.HasPrefix(trimmed, prefix) {
			return unifiedDiffPath(strings.TrimPrefix(trimmed, prefix))
		}
	}
	return ""
}

func unifiedDiffPath(raw string) string {
	path := strings.SplitN(raw, "\t", 2)[0]
	if fields := strings.Fields(path); len(fields) > 0 {
		path = fields[0]
	}
	path = strings.TrimPrefix(path, "a/")
	path = strings.TrimPrefix(path, "b/")
	return nonEmptyPath(path)
}

func nonEmptyPath(path string) string {
	path = strings.TrimSpace(path)
	if path == "" || path == "/dev/null" {
		return ""
	}
	return path
}

// parseDiffLine reads one "+"/"-" patch line, including numbered prefixes.
func parseDiffLine(raw string) (DiffLine, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return DiffLine{}, false
	}
	// Numbered prefixes ("3- content" / "4+ content") from rendered diffs.
	if line, ok := numberedDiffLine(trimmed, "- ", DiffDel); ok {
		return line, true
	}
	if line, ok := numberedDiffLine(trimmed, "+ ", DiffAdd); ok {
		return line, true
	}
	if rest, ok := strings.CutPrefix(raw, "+"); ok {
		return DiffLine{Kind: DiffAdd, Prefix: "+",
			Content: strings.TrimLeft(rest, " \t")}, true
	}
	if rest, ok := strings.CutPrefix(raw, "-"); ok {
		return DiffLine{Kind: DiffDel, Prefix: "-",
			Content: strings.TrimLeft(rest, " \t")}, true
	}
	return DiffLine{}, false
}

func numberedDiffLine(trimmed, marker string, kind DiffLineKind) (DiffLine, bool) {
	pos := strings.Index(trimmed, marker)
	if pos <= 0 {
		return DiffLine{}, false
	}
	prefix := trimmed[:pos]
	for _, r := range prefix {
		if r < '0' || r > '9' {
			return DiffLine{}, false
		}
	}
	return DiffLine{Kind: kind, Prefix: trimmed[:pos+len(marker)],
		Content: strings.TrimLeft(trimmed[pos+len(marker):], " \t")}, true
}

// DiffLinesFromToolInput ports generate_diff_lines_from_tool_input for the
// tools this port ships: edit, write, apply_patch, and the replace tool
// (gcode-only; pattern/replacement rendered as a -/+ pair).
func DiffLinesFromToolInput(name string, input json.RawMessage) []DiffLine {
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(input, &payload); err != nil {
		return nil
	}
	text := func(key string) string {
		raw, ok := payload[key]
		if !ok {
			return ""
		}
		var value string
		if json.Unmarshal(raw, &value) != nil {
			return ""
		}
		return value
	}
	switch name {
	case "edit":
		return DiffLinesFromStrings(text("old_string"), text("new_string"))
	case "write":
		return DiffLinesFromStrings("", text("content"))
	case "apply_patch", "patch":
		return CollectDiffLines(text("patch_text"))
	case "replace":
		path := text("path")
		lines := DiffLinesFromStrings(text("pattern"), text("replacement"))
		for i := range lines {
			lines[i].Path = path
		}
		return lines
	}
	return nil
}

// DiffCounts reports additions and deletions.
func DiffCounts(lines []DiffLine) (additions, deletions int) {
	for _, line := range lines {
		if line.Kind == DiffAdd {
			additions++
		} else {
			deletions++
		}
	}
	return additions, deletions
}

// FormatDiffSummary renders the "3+ 1-" tool-row suffix (empty when the tool
// changed nothing).
func FormatDiffSummary(additions, deletions int) string {
	if additions == 0 && deletions == 0 {
		return ""
	}
	return fmt.Sprintf("%d+ %d-", additions, deletions)
}
