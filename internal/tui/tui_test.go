// TUI logic tests without a real terminal: key parsing, navigation,
// mode transitions, and render output.
package tui

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ChaosJohn/gcode/internal/agent"
	"github.com/ChaosJohn/gcode/internal/provider"
	"github.com/ChaosJohn/gcode/internal/sessionstore"
	"github.com/ChaosJohn/gcode/internal/types"
)

func testModel(t *testing.T) (*Model, *bytes.Buffer) {
	t.Helper()
	t.Setenv("GCODE_HOME", t.TempDir())
	t.Setenv("GCODE_TUI_TEST", "1")
	buf := &bytes.Buffer{}
	m := &Model{
		Stdin:  bufio.NewReader(bytes.NewReader(nil)),
		Stdout: newWriter(buf),
	}
	return m, buf
}

func newWriter(buf *bytes.Buffer) *bufio.Writer { return bufio.NewWriter(buf) }

func TestReadKeySequences(t *testing.T) {
	cases := map[string]string{
		"\x1b[A": "up", "\x1b[B": "down", "\x1b[C": "right", "\x1b[D": "left",
		"\r": "enter", "\x7f": "backspace", "q": "q", "j": "j",
		"你": "你", "\x1b": "esc",
	}
	for input, want := range cases {
		m, _ := testModel(t)
		m.Stdin = bufio.NewReader(strings.NewReader(input))
		kind, key := m.readKey()
		if kind == keyQuit {
			if input != "\x03" && input != "\x04" {
				t.Fatalf("%q: unexpected quit", input)
			}
			continue
		}
		if key != want {
			t.Fatalf("%q: got %q want %q", input, key, want)
		}
	}
	// ctrl-c quits.
	m, _ := testModel(t)
	m.Stdin = bufio.NewReader(strings.NewReader("\x03"))
	if kind, _ := m.readKey(); kind != keyQuit {
		t.Fatal("ctrl-c should quit")
	}
}

func TestSessionListNavigation(t *testing.T) {
	m, buf := testModel(t)
	m.sessions = []sessionstore.Session{{ID: "s1"}, {ID: "s2"}, {ID: "s3"}}
	// Down twice, up once.
	for _, key := range []string{"j", "j", "k"} {
		m.handleKey(key)
	}
	if m.selected != 1 {
		t.Fatalf("selected: %d", m.selected)
	}
	// Boundaries.
	for i := 0; i < 10; i++ {
		m.handleKey("j")
	}
	if m.selected != 2 {
		t.Fatalf("bottom: %d", m.selected)
	}
	for i := 0; i < 10; i++ {
		m.handleKey("k")
	}
	if m.selected != 0 {
		t.Fatalf("top: %d", m.selected)
	}
	// Render contains the session ids and a reverse-video selection.
	m.render()
	out := buf.String()
	for _, id := range []string{"s1", "s2", "s3"} {
		if !strings.Contains(out, id) {
			t.Fatalf("render missing %s:\n%s", id, out)
		}
	}
	if !strings.Contains(out, "\x1b[7m") {
		t.Fatal("no selection highlight")
	}
	if !strings.Contains(out, "gcode") || !strings.Contains(out, "sessions") {
		t.Fatal("missing header")
	}
}

func TestOpenSessionEntersChat(t *testing.T) {
	m, _ := testModel(t)
	// Seed a persisted session.
	store := sessionstore.NewStore(sessionstore.Session{
		ID: "open-1", Status: "active"}, mHome(t))
	if err := store.Save(); err != nil {
		t.Fatal(err)
	}
	m.refreshSessions()
	if len(m.sessions) != 1 {
		t.Fatalf("sessions: %d", len(m.sessions))
	}
	m.handleKey("enter")
	if m.mode != viewChat {
		t.Fatal("enter should open chat view")
	}
	if m.handle == nil || m.handle.Session.ID != "open-1" {
		t.Fatalf("handle: %+v", m.handle)
	}
	// Esc returns to the session list.
	m.handleKey("esc")
	if m.mode != viewSessionList {
		t.Fatal("esc should return to list")
	}
}

// mHome returns the GCODE_HOME the test model uses.
func mHome(t *testing.T) string {
	t.Helper()
	return os.Getenv("GCODE_HOME")
}

func TestChatInputEditing(t *testing.T) {
	m, _ := testModel(t)
	m.mode = viewChat
	m.chatAgent = nil // no agent; typing only
	for _, key := range []string{"h", "i", "你"} {
		m.handleKey(key)
	}
	if m.input != "hi你" {
		t.Fatalf("input: %q", m.input)
	}
	m.handleKey("backspace")
	if m.input != "hi" {
		t.Fatalf("after backspace: %q", m.input)
	}
	m.handleKey("backspace")
	m.handleKey("backspace")
	if m.input != "" {
		t.Fatalf("cleared: %q", m.input)
	}
	// Empty enter does nothing (no agent anyway).
	m.handleKey("enter")
	if m.generating {
		t.Fatal("empty enter should not generate")
	}
	// Scroll clamps at zero.
	m.handleKey("down")
	m.handleKey("down")
	if m.scrollBack != 0 {
		t.Fatalf("scroll: %d", m.scrollBack)
	}
}

func TestStreamingAndToolActivity(t *testing.T) {
	m, buf := testModel(t)
	home := mHome(t)
	store := sessionstore.NewStore(sessionstore.Session{
		ID: "stream-1", Status: "active"}, home)
	BuildChatAgent(m, store)
	m.mode = viewChat

	// Streaming deltas accumulate into the pending line.
	m.streaming.WriteString("partial answer")
	m.render()
	if out := buf.String(); !strings.Contains(out, "partial answer") {
		t.Fatalf("streaming render:\n%s", out)
	}
	// Tool start/end hooks append activity lines.
	call := types.ToolCall{ID: "c1", Name: "bash"}
	m.chatAgent.Hooks.OnToolStart(call)
	m.chatAgent.Hooks.OnToolEnd(call, "listed 3 files", false)
	m.chatAgent.Hooks.OnStatus("compacting…")
	if !strings.Contains(strings.Join(m.transcript, "\n"), "⚙ bash …") ||
		!strings.Contains(strings.Join(m.transcript, "\n"), "⚙ bash ✓ listed 3 files") {
		t.Fatalf("tool lines: %v", m.transcript)
	}
	if m.statusMsg != "compacting…" {
		t.Fatalf("status: %q", m.statusMsg)
	}
	// Spinner shows while generating.
	m.generating = true
	m.render()
	if out := buf.String(); !strings.Contains(out, spinnerFrames[0]) {
		t.Fatal("no spinner while generating")
	}
}

func TestScrollBackWindow(t *testing.T) {
	m, _ := testModel(t)
	m.mode = viewChat
	for i := 0; i < 50; i++ {
		m.transcript = append(m.transcript, fmt.Sprintf("line-%02d", i))
	}
	window := m.chatLines(10)
	if len(window) != 10 || window[0] != "line-40" || window[9] != "line-49" {
		t.Fatalf("tail window: %v", window)
	}
	// scrollBack shifts the window up.
	m.scrollBack = 5
	window = m.chatLines(10)
	if window[0] != "line-35" || window[9] != "line-44" {
		t.Fatalf("scrolled window: %v", window)
	}
	// Clamped at the top.
	m.scrollBack = 1000
	window = m.chatLines(10)
	if window[0] != "line-00" {
		t.Fatalf("clamped window: %v", window)
	}
	// pgup/pgdn move by half a screen.
	m.scrollBack = 0
	m.rows = 24
	m.handleKey("pgup")
	if m.scrollBack != 12 {
		t.Fatalf("pgup: %d", m.scrollBack)
	}
	m.handleKey("pgdn")
	if m.scrollBack != 0 {
		t.Fatalf("pgdn: %d", m.scrollBack)
	}
}

func TestNewChatKey(t *testing.T) {
	m, _ := testModel(t)
	m.handleKey("n")
	if m.mode != viewChat || m.chatAgent == nil || m.handle == nil {
		t.Fatal("n should open a fresh chat")
	}
	if m.handle.Session.ID == "" || m.handle.Session.WorkingDir == "" {
		t.Fatalf("session: %+v", m.handle.Session)
	}
}

// The cursor must rest right after the typed text, not at the last column:
// the input row is written bare and erased (EL), never padded to width.
func TestCursorSitsAfterInput(t *testing.T) {
	m, buf := testModel(t)
	BuildChatAgent(m, sessionstore.NewStore(sessionstore.Session{
		ID: "cursor-1", Status: "active"}, mHome(t)))
	m.mode = viewChat
	m.input = "hi"
	m.render()
	out := buf.String()
	if !strings.Contains(out, "\x1b[1myou › hi\x1b[0m\x1b[K") {
		t.Fatalf("input row not bare+EL:\n%q", out[len(out)-200:])
	}
	// No full-width padding of the prompt row: "you › hi" followed by
	// spaces must not appear.
	if strings.Contains(out, "you › hi ") {
		t.Fatalf("prompt row is padded:\n%q", out[len(out)-200:])
	}
	// Generating row also erases instead of padding.
	m.generating = true
	buf.Reset()
	m.render()
	if !strings.Contains(buf.String(), "turn)\x1b[0m\x1b[K") {
		t.Fatalf("generating row padded:\n%q", buf.String()[buf.Len()-160:])
	}
}

// A provider that fails to assemble must block sending with an explanation,
// not crash on the first message (regression: nil provider SIGSEGV).
func TestBuildChatAgentProviderFailure(t *testing.T) {
	m, _ := testModel(t)
	home := mHome(t)
	// A named provider without base_url fails assembly.
	config := "[providers.broken]\napi_key = \"k\"\n"
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GCODE_PROVIDER", "broken")
	store := sessionstore.NewStore(sessionstore.Session{
		ID: "noprov-1", Status: "active"}, home)
	err := BuildChatAgent(m, store)
	if err == nil {
		t.Fatal("expected a provider assembly error")
	}
	if m.chatAgent != nil {
		t.Fatal("chatAgent must stay nil when the provider failed")
	}
	if m.modelErr == "" || !strings.Contains(m.modelErr, "provider") {
		t.Fatalf("modelErr = %q", m.modelErr)
	}
	// Sending explains itself instead of panicking or silently ignoring.
	// (newChat/openSelected set the mode in the real flow.)
	m.mode = viewChat
	m.input = "hello"
	m.handleKey("enter")
	if !strings.Contains(m.statusMsg, "cannot send") {
		t.Fatalf("status = %q", m.statusMsg)
	}
	if m.generating {
		t.Fatal("blocked send must not enter generating state")
	}
}

// A panic inside the turn goroutine is contained: the process survives, the
// status explains it, and the terminal keeps its session.
func TestRunTurnRecoversPanic(t *testing.T) {
	m, _ := testModel(t)
	m.mode = viewChat
	m.chatAgent = agent.NewAgent(&panickingProvider{}, agent.NewRegistry())
	m.runTurn("boom")
	if m.generating {
		t.Fatal("generating flag stuck after panic")
	}
	if !strings.Contains(m.statusMsg, "internal error") {
		t.Fatalf("status = %q", m.statusMsg)
	}
	if !strings.Contains(strings.Join(m.transcript, "\n"), "turn aborted") {
		t.Fatalf("transcript = %v", m.transcript)
	}
}

// panickingProvider blows up mid-turn to exercise the recover path.
type panickingProvider struct{}

func (p *panickingProvider) Name() string              { return "panic" }
func (p *panickingProvider) Model() string             { return "panic-1" }
func (p *panickingProvider) SetModel(string) error     { return nil }
func (p *panickingProvider) AvailableModels() []string { return nil }
func (p *panickingProvider) SupportsImageInput() bool  { return false }
func (p *panickingProvider) SupportsCompaction() bool  { return false }
func (p *panickingProvider) Fork() provider.Provider   { return p }
func (p *panickingProvider) InvalidateCredentials()    {}
func (p *panickingProvider) Complete(turn provider.TurnRequest,
	emit func(types.StreamEvent) error) error {
	panic("provider exploded")
}

// A provider failure renders its full reason in the transcript (the status
// bar is too narrow for the fix hint) and explains the blocked send once.
func TestNewChatExplainsProviderFailure(t *testing.T) {
	m, _ := testModel(t)
	home := mHome(t)
	config := "[providers.broken]\nprovider_type = \"openai-compatible\"\n" +
		"base_url = \"https://example.test/v1\"\napi_key_env = \"BROKEN_KEY\"\n"
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GCODE_PROVIDER", "broken")
	t.Setenv("BROKEN_KEY", "")
	t.Setenv("OPENAI_API_KEY", "")
	m.newChat()
	if m.mode != viewChat || m.chatAgent != nil {
		t.Fatalf("mode=%v agent=%v", m.mode, m.chatAgent)
	}
	joined := strings.Join(m.transcript, "\n")
	// Rows are wrapped, so match on space-collapsed text.
	collapsed := strings.Join(strings.Fields(joined), " ")
	for _, want := range []string{
		"provider unavailable", "BROKEN_KEY", `auth = "none"`,
		"requires_api_key = false",
	} {
		if !strings.Contains(collapsed, want) {
			t.Fatalf("transcript missing %q:\n%s", want, joined)
		}
	}
	// Entering a message reports the block and does not duplicate the notice.
	before := strings.Count(joined, "provider unavailable:")
	m.input = "hello"
	m.handleKey("enter")
	if !strings.Contains(m.statusMsg, "cannot send") {
		t.Fatalf("status = %q", m.statusMsg)
	}
	if after := strings.Count(strings.Join(m.transcript, "\n"), "provider unavailable:"); after != before {
		t.Fatalf("notice duplicated: %d -> %d", before, after)
	}
}
