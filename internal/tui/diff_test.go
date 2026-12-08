// Diff rendering tests: Myers edit scripts, upstream line prefixes, patch
// parsing, tool dispatch, counts/summaries, and the transcript wiring.
package tui

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ChaosJohn/gcode/internal/sessionstore"
	"github.com/ChaosJohn/gcode/internal/types"
)

func TestDiffLinesFromStrings(t *testing.T) {
	lines := DiffLinesFromStrings("alpha\nbeta\ngamma", "alpha\nBETA\ngamma\ndelta")
	if len(lines) != 3 {
		t.Fatalf("lines = %+v", lines)
	}
	// beta deleted (line 2), BETA added (line 2), delta added (line 4).
	if lines[0].Kind != DiffDel || lines[0].Prefix != "2- " || lines[0].Content != "beta" {
		t.Fatalf("delete = %+v", lines[0])
	}
	if lines[1].Kind != DiffAdd || lines[1].Prefix != "2+ " || lines[1].Content != "BETA" {
		t.Fatalf("insert = %+v", lines[1])
	}
	if lines[2].Prefix != "4+ " || lines[2].Content != "delta" {
		t.Fatalf("tail = %+v", lines[2])
	}
	// Unchanged lines are absent (upstream emits changes only).
	for _, line := range lines {
		if line.Content == "alpha" || line.Content == "gamma" {
			t.Fatalf("unchanged line emitted: %+v", line)
		}
	}
}

func TestDiffBlankLinesDropped(t *testing.T) {
	lines := DiffLinesFromStrings("a\n\nb", "a\nb")
	// The removed blank line is skipped (upstream trims and drops empties).
	for _, line := range lines {
		if strings.TrimSpace(line.Content) == "" {
			t.Fatalf("blank diff line: %+v", line)
		}
	}
}

func TestDiffWriteAllAdditions(t *testing.T) {
	lines := DiffLinesFromStrings("", "one\ntwo")
	adds, dels := DiffCounts(lines)
	if adds != 2 || dels != 0 {
		t.Fatalf("counts = %d+/%d-", adds, dels)
	}
	if lines[0].Prefix != "1+ " || lines[1].Prefix != "2+ " {
		t.Fatalf("prefixes = %q %q", lines[0].Prefix, lines[1].Prefix)
	}
}

func TestDiffToolDispatch(t *testing.T) {
	editInput := json.RawMessage(`{"file_path":"a.go","old_string":"x := 1","new_string":"x := 2"}`)
	lines := DiffLinesFromToolInput("edit", editInput)
	if len(lines) != 2 || lines[0].Kind != DiffDel || lines[1].Kind != DiffAdd {
		t.Fatalf("edit diff = %+v", lines)
	}
	if s := FormatDiffSummary(DiffCounts(lines)); s != "1+ 1-" {
		t.Fatalf("summary = %q", s)
	}

	writeInput := json.RawMessage(`{"file_path":"b.go","content":"package b\n"}`)
	if lines := DiffLinesFromToolInput("write", writeInput); len(lines) != 1 {
		t.Fatalf("write diff = %+v", lines)
	}

	patchInput := json.RawMessage(`{"patch_text":"*** Begin Patch\n*** Update File: c.go\n@@\n-old\n+new\n*** End Patch"}`)
	lines = DiffLinesFromToolInput("apply_patch", patchInput)
	if len(lines) != 2 {
		t.Fatalf("patch diff = %+v", lines)
	}
	if lines[0].Path != "c.go" || lines[0].Prefix != "-" || lines[0].Content != "old" {
		t.Fatalf("patch line = %+v", lines[0])
	}
	if lines[1].Kind != DiffAdd || lines[1].Content != "new" {
		t.Fatalf("patch add = %+v", lines[1])
	}

	// Unknown tools and malformed input yield nothing.
	if lines := DiffLinesFromToolInput("bash", json.RawMessage(`{"command":"ls"}`)); lines != nil {
		t.Fatalf("bash diff = %+v", lines)
	}
	if lines := DiffLinesFromToolInput("edit", json.RawMessage(`not json`)); lines != nil {
		t.Fatalf("malformed diff = %+v", lines)
	}
}

func TestCollectDiffLinesUnified(t *testing.T) {
	patch := "diff --git a/x.go b/x.go\nindex 111..222 100644\n--- a/x.go\n+++ b/x.go\n@@ -1,2 +1,2 @@\n keep\n-gone\n+added\n\\ No newline at end of file\n"
	lines := CollectDiffLines(patch)
	if len(lines) != 2 {
		t.Fatalf("lines = %+v", lines)
	}
	if lines[0].Kind != DiffDel || lines[0].Content != "gone" || lines[0].Path != "x.go" {
		t.Fatalf("delete = %+v", lines[0])
	}
	if lines[1].Kind != DiffAdd || lines[1].Content != "added" {
		t.Fatalf("add = %+v", lines[1])
	}
}

func TestDiffLargeInputFallback(t *testing.T) {
	var a, b strings.Builder
	for i := 0; i < maxDiffInputLines+10; i++ {
		a.WriteString("line\n")
		b.WriteString("line\n")
	}
	lines := DiffLinesFromStrings(a.String(), b.String())
	// Fallback emits delete-then-insert; it must not blow up or hang.
	if len(lines) == 0 {
		t.Fatal("fallback produced nothing")
	}
}

// Edit-tool activity renders colored diff rows, and the summary carries the
// change counts.
func TestTranscriptShowsToolDiff(t *testing.T) {
	m, buf := testModel(t)
	store := sessionstore.NewStore(sessionstore.Session{
		ID: "diff-1", Status: "active"}, mHome(t))
	BuildChatAgent(m, store)
	m.mode = viewChat
	m.cols = 100

	call := types.ToolCall{ID: "c1", Name: "edit",
		Input: json.RawMessage(`{"file_path":"a.go","old_string":"old line","new_string":"new line"}`)}
	m.chatAgent.Hooks.OnToolStart(call)
	m.chatAgent.Hooks.OnToolEnd(call, "edited a.go", false)
	m.render()

	joined := strings.Join(m.transcript, "\n")
	for _, want := range []string{"⚙ edit …", "1- old line", "1+ new line", "⚙ edit ✓ edited a.go · 1+ 1-"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("transcript missing %q:\n%s", want, joined)
		}
	}
	out := buf.String()
	if !strings.Contains(out, "\x1b[38;2;200;100;100m") {
		t.Fatal("deleted line not tinted red")
	}
	if !strings.Contains(out, "\x1b[38;2;100;200;100m") {
		t.Fatal("added line not tinted green")
	}
}

// A huge patch is capped with a tail marker.
func TestDiffCapped(t *testing.T) {
	m, _ := testModel(t)
	store := sessionstore.NewStore(sessionstore.Session{
		ID: "diff-2", Status: "active"}, mHome(t))
	BuildChatAgent(m, store)
	m.mode = viewChat
	var content strings.Builder
	for i := 0; i < maxDiffLinesPerTool+5; i++ {
		content.WriteString("line")
		content.WriteString(string(rune('a' + i%26)))
		content.WriteString("\n")
	}
	payload, _ := json.Marshal(map[string]string{"file_path": "big.go", "content": content.String()})
	call := types.ToolCall{ID: "c2", Name: "write", Input: payload}
	m.chatAgent.Hooks.OnToolStart(call)
	joined := strings.Join(m.transcript, "\n")
	if !strings.Contains(joined, "more diff lines") {
		t.Fatalf("cap marker missing:\n%s", joined)
	}
	rows := 0
	for _, line := range m.transcript {
		if strings.Contains(line, "+ ") {
			rows++
		}
	}
	if rows > maxDiffLinesPerTool {
		t.Fatalf("rendered %d diff rows, cap is %d", rows, maxDiffLinesPerTool)
	}
}
