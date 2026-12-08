// Package tui is the minimal interactive terminal UI (upstream jcode-tui
// is 146k lines; this port covers the interaction core): raw mode via
// stdlib syscall (no cgo), alternate-screen ANSI rendering, a session
// picker, a chat view with streaming + tool activity, and the basic
// keymap (arrows/jk navigate, enter select/send, esc back, ctrl-c quit).
package tui

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/ChaosJohn/gcode/internal/agent"
	"github.com/ChaosJohn/gcode/internal/appcore"
	"github.com/ChaosJohn/gcode/internal/sessionstore"
	"github.com/ChaosJohn/gcode/internal/version"
)

// view is the active screen.
type view int

const (
	viewSessionList view = iota
	viewChat
)

// spinnerFrames animate the generating indicator (braille, like upstream).
var spinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

// Model is the TUI state machine. State is owned by the main loop; agent
// callbacks and the input goroutine communicate through pushTranscript /
// wake / events so renders never race.
type Model struct {
	Stdin  *bufio.Reader
	Stdout *bufio.Writer

	cols, rows int

	mode      view
	sessions  []sessionstore.Session
	selected  int
	statusMsg string

	// Chat state.
	handle      *sessionstore.Store
	chatAgent   *agent.Agent
	modelName   string
	modelErr    string     // non-empty: provider failed; sending is blocked
	explained   bool       // provider failure already rendered in the log
	log         []logEntry // originals, for re-wrapping on resize
	transcript  []string
	input       string
	generating  bool
	scrollBack  int
	streaming   strings.Builder
	spinnerIdx  int
	toolNames   map[string]string // call id -> tool name
	toolLastIdx map[string]int    // call id -> transcript line index

	// Event plumbing: the input goroutine feeds keys; agent callbacks wake
	// the loop for redraws. Render happens on the main loop only.
	events chan tuiEvent
	wakeCh chan struct{}
}

// logEntry is one original transcript record (display lines are derived
// from these on push and re-derived on resize).
type logEntry struct {
	kind string // "user", "assistant", "tool", "plain"
	text string
}

// rebuildTranscript re-derives display lines at the current width.
func (m *Model) rebuildTranscript() {
	m.transcript = nil
	for _, entry := range m.log {
		switch entry.kind {
		case "user":
			m.pushUserEchoLines(entry.text)
		case "assistant":
			m.pushAssistantLines(entry.text)
		case "diffadd":
			m.transcript = append(m.transcript, m.renderDiffRows(DiffAdd, entry.text)...)
		case "diffdel":
			m.transcript = append(m.transcript, m.renderDiffRows(DiffDel, entry.text)...)
		default:
			m.transcript = append(m.transcript, entry.text)
		}
	}
}

// tuiEvent is one deferred input event.
type tuiEvent struct {
	kind string // "key", "quit"
	key  string
}

// Run starts the TUI; it returns the process exit code. Diagnostics go to
// errOut so hosts can route them (the UI itself always uses os.Stdout).
func Run(errOut io.Writer) int {
	if os.Getenv("GCODE_TUI_TEST") == "" {
		if info, err := os.Stdout.Stat(); err == nil &&
			info.Mode()&os.ModeCharDevice == 0 {
			fmt.Fprintln(errOut, "gcode tui: stdout is not a terminal")
			return 2
		}
	}
	// Raw input needs a terminal fd. When stdin is redirected (launchers,
	// pipes), fall back to the controlling terminal /dev/tty.
	input := os.Stdin
	state, err := enableRaw(input.Fd())
	if err != nil {
		tty, ttyErr := os.OpenFile("/dev/tty", os.O_RDWR, 0)
		if ttyErr != nil {
			fmt.Fprintf(errOut, "gcode tui: no terminal for raw input (%v); "+
				"run gcode inside a terminal, or use `gcode run <prompt>` for headless mode\n", err)
			return 2
		}
		defer tty.Close()
		input = tty
		state, err = enableRaw(input.Fd())
		if err != nil {
			fmt.Fprintf(errOut, "gcode tui: raw mode unavailable: %v\n", err)
			return 2
		}
	}
	defer disableRaw(input.Fd(), state)
	m := &Model{
		Stdin:       bufio.NewReader(input),
		Stdout:      bufio.NewWriter(os.Stdout),
		toolNames:   map[string]string{},
		toolLastIdx: map[string]int{},
		events:      make(chan tuiEvent, 64),
		wakeCh:      make(chan struct{}, 1),
	}
	m.enterScreen()
	defer m.exitScreen()
	m.refreshSessions()
	m.render()
	go m.inputLoop()
	winch := make(chan os.Signal, 1)
	signal.Notify(winch, syscall.SIGWINCH)
	defer signal.Stop(winch)
	ticker := time.NewTicker(120 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case ev := <-m.events:
			if ev.kind == "quit" {
				return 0
			}
			m.handleKey(ev.key)
			m.render()
		case <-winch:
			m.rebuildTranscript()
			m.render()
		case <-m.wakeCh:
			m.render()
		case <-ticker.C:
			if m.generating {
				m.spinnerIdx = (m.spinnerIdx + 1) % len(spinnerFrames)
				m.render()
			}
		}
	}
}

// wake requests a redraw from any goroutine (non-blocking).
func (m *Model) wake() {
	select {
	case m.wakeCh <- struct{}{}:
	default:
	}
}

// pushTranscript appends one line from any goroutine and wakes the loop.
func (m *Model) pushTranscript(line string) {
	m.transcript = append(m.transcript, line)
	m.wake()
}

// pushResponse records a full assistant reply and renders it wrapped.
func (m *Model) pushResponse(text string) {
	if text == "" {
		return
	}
	m.log = append(m.log, logEntry{kind: "assistant", text: text})
	m.pushAssistantLines(text)
	m.wake()
}

// pushAssistantLines derives wrapped markdown-styled display lines.
func (m *Model) pushAssistantLines(text string) {
	// Reserve room for the "gcode › " prefix (8 cols) on the first line
	// and the hanging indent on the rest.
	width := m.cols - 10
	if width < 20 {
		width = 20
	}
	for i, line := range RenderMarkdownLines(text, width) {
		if i == 0 {
			m.transcript = append(m.transcript, "gcode › "+line)
		} else {
			m.transcript = append(m.transcript, "  "+line)
		}
	}
}

// pushToolLine records and renders one tool-activity row.
func (m *Model) pushToolLine(line string) {
	m.log = append(m.log, logEntry{kind: "tool", text: line})
	m.transcript = append(m.transcript, line)
	m.wake()
}

// recordDiff renders an edit tool's change inline: indented diff rows, capped
// with a "... N more lines" tail so one huge patch cannot flood the view.
func (m *Model) recordDiff(lines []DiffLine) {
	shown := lines
	truncated := 0
	if len(shown) > maxDiffLinesPerTool {
		truncated = len(shown) - maxDiffLinesPerTool
		shown = shown[:maxDiffLinesPerTool]
	}
	for _, line := range shown {
		m.log = append(m.log, logEntry{kind: diffLogKind(line.Kind),
			text: line.Prefix + line.Content})
		m.transcript = append(m.transcript,
			m.renderDiffRows(line.Kind, line.Prefix+line.Content)...)
	}
	if truncated > 0 {
		m.pushToolLine(fmt.Sprintf("      … %d more diff lines", truncated))
	}
	m.wake()
}

// diffLogKind maps a kind to its log tag.
func diffLogKind(kind DiffLineKind) string {
	if kind == DiffAdd {
		return "diffadd"
	}
	return "diffdel"
}

// renderDiffRows colors and wraps one diff row; long rows wrap with the
// same indent and stay colored.
func (m *Model) renderDiffRows(kind DiffLineKind, text string) []string {
	width := m.cols - 12
	if width < 20 {
		width = 40
	}
	color := diffColor(kind)
	wrapped := wrapLine(text, width)
	rows := make([]string, 0, len(wrapped))
	for _, row := range wrapped {
		rows = append(rows, "      "+color+row+"\x1b[0m")
	}
	return rows
}

// pushNotice renders a multi-line diagnostic into the transcript so long
// provider/config errors stay readable (the status bar truncates). Only the
// first line carries the warning marker.
func (m *Model) pushNotice(text string) {
	m.pushWrapped(text, "  ⚠ ", "    ")
}

// pushInfo renders informational output (command listings) without a warning
// marker.
func (m *Model) pushInfo(text string) {
	m.pushWrapped(text, "  ", "  ")
}

// pushWrapped wraps text to the window and appends it to the log, using
// firstPrefix for the initial row and restPrefix for continuations.
func (m *Model) pushWrapped(text, firstPrefix, restPrefix string) {
	width := m.cols - 10 - visibleLen(firstPrefix)
	if width < 20 {
		width = 40
	}
	for i, line := range wrapLine(text, width) {
		prefix := restPrefix
		if i == 0 {
			prefix = firstPrefix
		}
		rendered := prefix + line
		m.log = append(m.log, logEntry{kind: "plain", text: rendered})
		m.transcript = append(m.transcript, rendered)
	}
	m.wake()
}

// explainProviderFailure reports an unusable provider: full reason in the
// transcript, short reminder in the status bar.
func (m *Model) explainProviderFailure(err error) {
	m.explained = true
	m.pushNotice("provider unavailable: " + err.Error())
	m.statusMsg = "provider unavailable — see the message above; fix with `gcode doctor`"
}

// pushUserEcho records the user prompt and renders it wrapped.
func (m *Model) pushUserEcho(prompt string) {
	m.log = append(m.log, logEntry{kind: "user", text: prompt})
	m.pushUserEchoLines(prompt)
	m.wake()
}

// pushUserEchoLines derives wrapped display lines for a user prompt.
func (m *Model) pushUserEchoLines(prompt string) {
	width := m.cols - 10
	if width < 20 {
		width = 20
	}
	for i, line := range wrapLine(prompt, width) {
		if i == 0 {
			m.transcript = append(m.transcript, "you › "+line)
		} else {
			m.transcript = append(m.transcript, "      "+line)
		}
	}
}

// inputLoop parses keys until EOF or quit.
func (m *Model) inputLoop() {
	for {
		kind, key := m.readKey()
		if kind == keyQuit {
			m.events <- tuiEvent{kind: "quit"}
			return
		}
		m.events <- tuiEvent{kind: "key", key: key}
	}
}

// --- screen management ---

func (m *Model) enterScreen() {
	fmt.Fprint(m.Stdout, "\x1b[?1049h\x1b[?25l")
	m.Stdout.Flush()
}

func (m *Model) exitScreen() {
	fmt.Fprint(m.Stdout, "\x1b[?25h\x1b[?1049l")
	m.Stdout.Flush()
}

func (m *Model) refreshSessions() {
	sessions, _ := appcore.ListSessions(appcore.GcodeHome())
	m.sessions = sessions
}

// --- input ---

type keyKind int

const (
	keyOther keyKind = iota
	keyQuit
	keyResize
)

// readKey parses one key event (blocking, escape-sequence aware).
func (m *Model) readKey() (keyKind, string) {
	b, err := m.Stdin.ReadByte()
	if err != nil {
		return keyQuit, ""
	}
	switch b {
	case 3: // ctrl-c
		return keyQuit, ""
	case 4: // ctrl-d
		return keyQuit, ""
	case '\r', '\n':
		return keyOther, "enter"
	case 127, 8:
		return keyOther, "backspace"
	case 27: // ESC — bracketed sequences and bare escape
		if m.Stdin.Buffered() == 0 {
			return keyOther, "esc"
		}
		seq, _ := m.Stdin.Peek(m.Stdin.Buffered())
		switch {
		case len(seq) >= 2 && seq[0] == '[':
			m.Stdin.ReadByte()
			next, _ := m.Stdin.ReadByte()
			switch next {
			case 'A':
				return keyOther, "up"
			case 'B':
				return keyOther, "down"
			case 'C':
				return keyOther, "right"
			case 'D':
				return keyOther, "left"
			case '5':
				m.Stdin.ReadByte() // trailing ~
				return keyOther, "pgup"
			case '6':
				m.Stdin.ReadByte() // trailing ~
				return keyOther, "pgdn"
			default:
				return keyOther, ""
			}
		default:
			return keyOther, "esc"
		}
	}
	if b < 32 {
		return keyOther, ""
	}
	// Multi-byte UTF-8: collect the raw bytes and decode the sequence.
	raw := []byte{b}
	for i := 0; i < utf8ByteCount(b); i++ {
		cont, err := m.Stdin.ReadByte()
		if err != nil {
			break
		}
		raw = append(raw, cont)
	}
	return keyOther, string(raw)
}

// utf8ByteCount returns continuation bytes expected after a lead byte.
func utf8ByteCount(b byte) int {
	switch {
	case b >= 0xF0:
		return 3
	case b >= 0xE0:
		return 2
	case b >= 0xC0:
		return 1
	}
	return 0
}

// handleKey mutates state for a printable/semantic key (main loop only).
func (m *Model) handleKey(key string) {
	switch m.mode {
	case viewSessionList:
		switch key {
		case "up", "k":
			if m.selected > 0 {
				m.selected--
			}
		case "down", "j":
			if m.selected < len(m.sessions)-1 {
				m.selected++
			}
		case "r":
			m.refreshSessions()
			m.statusMsg = fmt.Sprintf("%d sessions", len(m.sessions))
		case "n":
			m.newChat()
		case "enter":
			m.openSelected()
		case "esc":
			m.statusMsg = ""
		}
	case viewChat:
		switch key {
		case "esc":
			if m.generating {
				if m.chatAgent != nil {
					m.chatAgent.Interrupt()
					m.statusMsg = "interrupting…"
				}
				return
			}
			m.mode = viewSessionList
			m.chatAgent = nil
			m.handle = nil
			m.streaming.Reset()
			m.refreshSessions()
		case "up":
			m.scrollBack++
		case "down":
			if m.scrollBack > 0 {
				m.scrollBack--
			}
		case "pgup":
			m.scrollBack += m.rows / 2
		case "pgdn":
			m.scrollBack -= m.rows / 2
			if m.scrollBack < 0 {
				m.scrollBack = 0
			}
		case "backspace":
			if len(m.input) > 0 {
				runes := []rune(m.input)
				m.input = string(runes[:len(runes)-1])
			}
		case "enter":
			if strings.TrimSpace(m.input) == "" {
				return
			}
			if isCommandInput(m.input) {
				// Commands dispatch even mid-turn (upstream parity: /cancel
				// must work while generating).
				pending := m.input
				m.input = ""
				m.runCommand(pending)
				return
			}
			if m.generating {
				return
			}
			if m.chatAgent == nil {
				// Provider never assembled: say why instead of ignoring the key.
				if m.modelErr != "" {
					m.statusMsg = "cannot send — " + m.modelErr
					if !m.explained {
						m.explained = true
						m.pushNotice(m.modelErr)
					}
				} else {
					m.statusMsg = "cannot send — no chat session attached"
				}
				return
			}
			prompt := m.input
			m.input = ""
			m.generating = true
			m.streaming.Reset()
			m.scrollBack = 0
			m.statusMsg = ""
			m.pushUserEcho(prompt)
			go m.runTurn(prompt)
		default:
			if key != "" {
				m.input += key
			}
		}
	}
}

// newChat attaches a fresh empty session.
func (m *Model) newChat() {
	store := sessionstore.NewStore(sessionstore.Session{
		ID: appcore.NewSessionID(), Status: "active"}, appcore.GcodeHome())
	if workingDir, err := os.Getwd(); err == nil {
		store.Session.WorkingDir = workingDir
	}
	if err := BuildChatAgent(m, store); err != nil {
		m.mode = viewChat
		m.scrollBack = 0
		m.explainProviderFailure(err)
		return
	}
	m.mode = viewChat
	m.scrollBack = 0
	m.statusMsg = "new session (persisted on first message)"
}

// openSelected attaches the highlighted session.
func (m *Model) openSelected() {
	if m.selected >= len(m.sessions) {
		return
	}
	session := m.sessions[m.selected]
	store, err := appcore.LoadSessionStore(session.ID)
	if err != nil {
		m.statusMsg = fmt.Sprintf("cannot open %s: %v", session.ID, err)
		return
	}
	buildErr := BuildChatAgent(m, store)
	m.mode = viewChat
	m.scrollBack = 0
	if buildErr != nil {
		m.explainProviderFailure(buildErr)
		return
	}
	m.statusMsg = ""
}

// runTurn executes one agent turn off the input loop. A panic in this
// goroutine would otherwise kill the process without running Run's deferred
// terminal restore, leaving the shell in raw mode/alternate screen.
func (m *Model) runTurn(prompt string) {
	defer func() {
		if r := recover(); r != nil {
			m.generating = false
			m.streaming.Reset()
			m.statusMsg = fmt.Sprintf("internal error: %v — run `gcode doctor`", r)
			m.pushTranscript(fmt.Sprintf("  ⚠ turn aborted: %v", r))
			m.wake()
		}
	}()
	defer func() {
		m.generating = false
		m.wake()
	}()
	final, err := ChatTurn(m, prompt)
	m.streaming.Reset() // the raw pending line is replaced by styled rows
	if err != nil {
		m.statusMsg = "error: " + err.Error()
	} else {
		if m.chatAgent != nil && m.chatAgent.LastInterrupted {
			m.log = append(m.log, logEntry{kind: "tool",
				text: "  ⏹ interrupted — partial reply above"})
			m.pushTranscript("  ⏹ interrupted — partial reply above")
		}
		m.statusMsg = ""
		m.pushResponse(strings.TrimSpace(final))
	}
}

// --- rendering ---

func (m *Model) render() {
	m.cols, m.rows = 80, 24
	if c, r, err := windowSize(os.Stdout.Fd()); err == nil && c >= 10 && r >= 4 {
		m.cols, m.rows = c, r
	}
	var out strings.Builder
	out.WriteString("\x1b[H\x1b[2J") // home + clear (plain, no diffing yet)
	model := ""
	if m.mode == viewChat && m.modelName != "" {
		model = " · " + m.modelName
	}
	header := fmt.Sprintf(" gcode %s — %s%s", version.Version,
		map[view]string{viewSessionList: "sessions", viewChat: "chat"}[m.mode],
		model)
	out.WriteString("\x1b[7m" + pad(header, m.cols) + "\x1b[0m\r\n")

	bodyRows := m.rows - 3
	switch m.mode {
	case viewSessionList:
		if len(m.sessions) == 0 {
			out.WriteString("  no sessions yet — n for a new chat\r\n")
		}
		for i, session := range m.sessions {
			if i >= bodyRows-1 {
				break
			}
			title := session.ID
			if session.CustomTitle != nil && *session.CustomTitle != "" {
				title = *session.CustomTitle
			} else if session.Title != nil && *session.Title != "" {
				title = *session.Title
			}
			updated := ""
			if session.UpdatedAt != nil {
				updated = session.UpdatedAt.Format("01-02 15:04")
			}
			line := fmt.Sprintf("  %-38s %3d msgs  %s", title,
				len(session.Messages), updated)
			if i == m.selected {
				out.WriteString("\x1b[7m" + pad(line, m.cols) + "\x1b[0m\r\n")
			} else {
				out.WriteString(pad(line, m.cols) + "\r\n")
			}
		}
	case viewChat:
		for _, line := range m.chatLines(bodyRows - 2) {
			out.WriteString(pad(line, m.cols) + "\r\n")
		}
		if pending := m.streaming.String(); pending != "" {
			out.WriteString(pad(truncate(pending, m.cols-1), m.cols) + "\r\n")
		}
	}
	// Status + input rows.
	status := m.statusMsg
	switch {
	case m.generating:
		status = spinnerFrames[m.spinnerIdx] + " " + status
	case status == "" && m.mode == viewSessionList:
		status = "↑/k ↓/j move · enter open · n new chat · r refresh · ctrl-c quit"
	case status == "" && m.mode == viewChat:
		status = "type a message (or /help) · enter send · esc sessions · ↑↓ scroll"
	}
	out.WriteString("\x1b[2m" + pad(" "+status, m.cols) + "\x1b[0m\r\n")
	if m.mode == viewChat {
		prompt := "you › " + m.input
		if m.generating {
			prompt = "(generating — esc re-enables after this turn)"
		}
		// Write the prompt bare and erase to end-of-line: the terminal
		// cursor then rests right after the typed text (padding the row to
		// full width parked the cursor at the last column).
		visible := truncate(prompt, m.cols-1)
		out.WriteString("\x1b[1m" + visible + "\x1b[0m\x1b[K")
	} else {
		out.WriteString(strings.Repeat(" ", m.cols) + "\x1b[K")
	}
	if !m.generating && m.mode == viewChat {
		out.WriteString("\x1b[?25h")
	} else {
		out.WriteString("\x1b[?25l")
	}
	fmt.Fprint(m.Stdout, out.String())
	m.Stdout.Flush()
}

// chatLines renders the visible transcript window (scrollBack aware).
func (m *Model) chatLines(maxRows int) []string {
	if maxRows <= 0 {
		return nil
	}
	lines := m.transcript
	end := len(lines) - m.scrollBack
	if end < 0 {
		// Scrolled past the top: pin to the first page.
		end = maxRows
	}
	if end > len(lines) {
		end = len(lines)
	}
	start := end - maxRows
	if start < 0 {
		start = 0
	}
	return lines[start:end]
}

func pad(text string, width int) string {
	if visibleLen(text) >= width {
		return utf8Truncate(text, width)
	}
	return text + strings.Repeat(" ", width-visibleLen(text))
}

func truncate(text string, width int) string {
	runes := []rune(text)
	if len(runes) <= width {
		return text
	}
	return string(runes[:maxInt(0, width-1)]) + "…"
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
