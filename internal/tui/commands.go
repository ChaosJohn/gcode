// Slash commands (ported subset of the upstream registry): /help, /model,
// /clear, /cls, /sessions, /compact, /cancel, /quit. Names, aliases and help
// strings follow jcode-tui app::state_ui_input_helpers REGISTERED_COMMANDS.
package tui

import (
	"fmt"
	"sort"
	"strings"

	"github.com/ChaosJohn/gcode/internal/appcore"
)

// command is one slash command.
type command struct {
	name    string
	aliases []string
	help    string
	run     func(m *Model, args string) error
}

// commandRegistry is the registry in display order, built lazily so the
// handlers can iterate it without an initialization cycle.
var commandRegistry []command

// commands returns the registry in display order.
func commands() []command {
	if commandRegistry == nil {
		commandRegistry = []command{
			{name: "/help", aliases: []string{"/?", "/commands"},
				help: "Show help and keyboard shortcuts", run: runHelp},
			{name: "/model", aliases: []string{"/models"},
				help: "List or switch models", run: runModel},
			{name: "/compact", help: "Compact context", run: runCompact},
			{name: "/clear", help: "Clear conversation history", run: runClear},
			{name: "/cls", aliases: []string{"/clear-view"},
				help: "Clear the view only, keeping context", run: runClearView},
			{name: "/sessions", aliases: []string{"/resume"},
				help: "List recent sessions", run: runSessions},
			{name: "/cancel", help: "Cancel the current prompt or operation", run: runCancel},
			{name: "/quit", aliases: []string{"/exit"}, help: "Quit gcode", run: runQuit},
		}
	}
	return commandRegistry
}

// lookupCommand resolves a token to a registered command.
func lookupCommand(token string) *command {
	lowered := strings.ToLower(token)
	registry := commands()
	for i := range registry {
		if registry[i].name == lowered {
			return &registry[i]
		}
		for _, alias := range registry[i].aliases {
			if alias == lowered {
				return &registry[i]
			}
		}
	}
	return nil
}

// isCommandInput reports whether the input should be dispatched as a command.
func isCommandInput(input string) bool {
	trimmed := strings.TrimSpace(input)
	return strings.HasPrefix(trimmed, "/") && !strings.HasPrefix(trimmed, "//")
}

// runCommand splits input into command + args and dispatches. Runs on the
// main loop, so it may mutate model state directly.
func (m *Model) runCommand(input string) {
	trimmed := strings.TrimSpace(input)
	token, args, _ := strings.Cut(trimmed, " ")
	m.pushUserEcho(trimmed)
	cmd := lookupCommand(token)
	if cmd == nil {
		m.pushNotice(fmt.Sprintf("unknown command %s — try /help", token))
		m.statusMsg = ""
		return
	}
	if err := cmd.run(m, strings.TrimSpace(args)); err != nil {
		m.pushNotice(err.Error())
		m.statusMsg = ""
		return
	}
}

// runHelp renders the command list and the key map.
func runHelp(m *Model, _ string) error {
	m.pushInfo("commands")
	for _, cmd := range commands() {
		names := strings.Join(append([]string{cmd.name}, cmd.aliases...), ", ")
		m.pushInfo(fmt.Sprintf("%-24s %s", names, cmd.help))
	}
	m.pushInfo("keys")
	for _, line := range []string{
		"↑/↓ or k/j      move · scroll",
		"enter           open session · send message",
		"esc             back to sessions · interrupt a running turn",
		"n               new chat",
		"r               refresh session list",
		"pgup/pgdn       scroll a half screen",
		"ctrl-c/ctrl-d   quit",
	} {
		m.pushInfo(line)
	}
	return nil
}

// runModel lists the catalog or switches the model.
func runModel(m *Model, args string) error {
	if m.chatAgent == nil {
		return fmt.Errorf("no active chat session — open or start one first")
	}
	modelProvider := m.chatAgent.Provider
	current := m.modelName
	if args == "" {
		catalog := modelProvider.AvailableModels()
		if len(catalog) == 0 {
			m.pushInfo(fmt.Sprintf("current model: %s", current))
			m.pushInfo("no model catalog for this provider — switch with /model <name>")
			return nil
		}
		sort.Strings(catalog)
		m.pushInfo(fmt.Sprintf("models (%d), current: %s", len(catalog), current))
		for _, name := range catalog {
			marker := " "
			if name == current {
				marker = "*"
			}
			m.pushInfo(fmt.Sprintf("%s %s", marker, name))
		}
		return nil
	}
	// A positional index selects from the catalog (upstream picker parity).
	if idx, ok := parseIndex(args); ok {
		catalog := modelProvider.AvailableModels()
		if idx < 1 || idx > len(catalog) {
			return fmt.Errorf("model #%d out of range (catalog has %d)", idx, len(catalog))
		}
		args = catalog[idx-1]
	}
	if err := modelProvider.SetModel(args); err != nil {
		return fmt.Errorf("cannot switch to %q: %w", args, err)
	}
	m.modelName = modelProvider.Model()
	if m.handle != nil {
		value := m.modelName
		m.handle.Session.Model = &value
		_ = m.handle.Save()
	}
	m.pushInfo(fmt.Sprintf("model → %s", m.modelName))
	return nil
}

// parseIndex reads a 1-based selector.
func parseIndex(value string) (int, bool) {
	index := 0
	for _, r := range value {
		if r < '0' || r > '9' {
			return 0, false
		}
		index = index*10 + int(r-'0')
		if index > 1000 {
			return 0, false
		}
	}
	return index, value != ""
}

// runCompact compacts the history now.
func runCompact(m *Model, _ string) error {
	if m.chatAgent == nil {
		return fmt.Errorf("no active chat session")
	}
	m.statusMsg = "compacting…"
	outcome, err := m.chatAgent.CompactNow()
	m.statusMsg = ""
	if err != nil {
		return fmt.Errorf("compaction failed: %w", err)
	}
	if outcome == nil {
		return fmt.Errorf("nothing to compact (history is already short)")
	}
	// Rebuild the transcript from the surviving messages.
	m.log = nil
	m.transcript = nil
	m.rebuildFromAgent()
	if m.handle != nil {
		_ = m.chatAgent.PersistTranscript()
	}
	m.pushInfo(fmt.Sprintf("compacted: dropped %d messages, kept %d",
		outcome.Dropped, len(outcome.Kept)))
	return nil
}

// runClear drops the conversation history (context and view).
func runClear(m *Model, _ string) error {
	if m.chatAgent == nil {
		return fmt.Errorf("no active chat session")
	}
	m.chatAgent.Messages = nil
	m.chatAgent.UnlockTools()
	m.log = nil
	m.transcript = nil
	m.streaming.Reset()
	if m.handle != nil {
		m.handle.Session.Messages = nil
		_ = m.handle.Save()
	}
	m.pushInfo("conversation cleared")
	return nil
}

// runClearView only resets the rendered transcript.
func runClearView(m *Model, _ string) error {
	m.log = nil
	m.transcript = nil
	m.streaming.Reset()
	m.scrollBack = 0
	return nil
}

// runSessions lists recent persisted sessions.
func runSessions(m *Model, _ string) error {
	list, err := appcore.ListSessions(appcore.GcodeHome())
	if err != nil {
		return fmt.Errorf("cannot list sessions: %w", err)
	}
	if len(list) == 0 {
		m.pushInfo("no sessions stored yet")
		return nil
	}
	sort.SliceStable(list, func(a, b int) bool {
		if list[a].UpdatedAt == nil || list[b].UpdatedAt == nil {
			return list[b].UpdatedAt == nil
		}
		return list[a].UpdatedAt.After(*list[b].UpdatedAt)
	})
	m.pushInfo(fmt.Sprintf("sessions (%d) — press esc then enter to open one", len(list)))
	for i, session := range list {
		if i >= 15 {
			break
		}
		title := session.ID
		if session.CustomTitle != nil && *session.CustomTitle != "" {
			title = *session.CustomTitle
		} else if session.Title != nil && *session.Title != "" {
			title = *session.Title
		}
		m.pushInfo(fmt.Sprintf("%-40s %d msgs", title, len(session.Messages)))
	}
	return nil
}

// runCancel interrupts a running turn.
func runCancel(m *Model, _ string) error {
	if !m.generating || m.chatAgent == nil {
		return fmt.Errorf("nothing is running")
	}
	m.chatAgent.Interrupt()
	m.statusMsg = "interrupting…"
	return nil
}

// runQuit requests process exit.
func runQuit(m *Model, _ string) error {
	m.events <- tuiEvent{kind: "quit"}
	return nil
}
