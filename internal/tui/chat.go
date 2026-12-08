// Chat agent assembly for the TUI: in-process agent with streaming into
// the transcript view (streaming deltas, tool activity lines, spinner).
package tui

import (
	"fmt"
	"strings"

	"github.com/ChaosJohn/gcode/internal/agent"
	"github.com/ChaosJohn/gcode/internal/appcore"
	"github.com/ChaosJohn/gcode/internal/provider"
	"github.com/ChaosJohn/gcode/internal/sessionstore"
	"github.com/ChaosJohn/gcode/internal/types"
)

// BuildChatAgent attaches a fresh agent to an existing session store. The
// transcript loads either way; a provider failure leaves chatAgent nil, sets
// modelErr, and is returned so the view can explain why sending is blocked.
func BuildChatAgent(m *Model, store *sessionstore.Store) error {
	cfg, cfgErr := appcore.LoadConfig()
	var providerInstance provider.Provider
	var err error
	if cfgErr != nil {
		err = cfgErr // a parse error leaves cfg nil; do not call into it
	} else {
		providerInstance, err = appcore.BuildProvider(cfg, store.Session.ID)
	}
	if err != nil {
		providerInstance = nil
	}
	registry := appcore.BuildRegistry()
	agentInstance := agent.NewAgent(providerInstance, registry)
	agentInstance.System = appcore.CLISystemPrompt
	agentInstance.WorkingDir = store.Session.WorkingDir
	agentInstance.SessionID = store.Session.ID
	for _, message := range store.Session.Messages {
		text := ""
		for _, block := range message.Content {
			if block.Text != nil {
				text += *block.Text
			}
		}
		agentInstance.AddMessage(message.Role,
			[]types.ContentBlock{{Type: "text", Text: &text}})
		if text != "" {
			if message.Role == types.RoleUser {
				m.log = append(m.log, logEntry{kind: "user", text: text})
				m.pushUserEchoLines(text)
			} else {
				m.log = append(m.log, logEntry{kind: "assistant", text: text})
				m.pushAssistantLines(text)
			}
		}
	}
	if providerInstance != nil {
		m.modelName = providerInstance.Model()
	} else {
		m.modelErr = fmt.Sprintf("provider unavailable: %v", err)
		m.explained = false
		m.modelName = ""
		m.handle = store
		m.chatAgent = nil
		return err
	}
	// Streaming deltas accumulate into the live pending line; the main
	// loop redraws on wake.
	agentInstance.Hooks.OnEvent = func(event types.StreamEvent) error {
		switch e := event.(type) {
		case types.TextDelta:
			m.streaming.WriteString(e.Text)
			m.wake()
		}
		return nil
	}
	// Tool activity: "⚙ name …" on start, then the completion line.
	agentInstance.Hooks.OnToolStart = func(call types.ToolCall) {
		m.pushToolLine(fmt.Sprintf("  ⚙ %s …", call.Name))
		// Edit-style calls show their change inline (upstream ui_diff):
		// colored lines with "N- "/"N+ " prefixes, capped per tool call.
		if diff := DiffLinesFromToolInput(call.Name, call.Input); len(diff) > 0 {
			m.recordDiff(diff)
		}
	}
	agentInstance.Hooks.OnToolEnd = func(call types.ToolCall, summary string, isErr bool) {
		marker := "✓"
		if isErr {
			marker = "✗"
		}
		detail := strings.TrimSpace(summary)
		runes := []rune(detail)
		if len(runes) > 80 {
			detail = string(runes[:79]) + "…"
		}
		line := fmt.Sprintf("  ⚙ %s %s %s", call.Name, marker, detail)
		if counts := FormatDiffSummary(DiffCounts(
			DiffLinesFromToolInput(call.Name, call.Input))); counts != "" {
			line += " · " + counts
		}
		m.pushToolLine(strings.TrimRight(line, " "))
	}
	agentInstance.Hooks.OnStatus = func(message string) {
		m.statusMsg = message
		m.wake()
	}
	m.handle = store
	m.chatAgent = agentInstance
	m.modelErr = ""
	m.explained = false
	return nil
}

// rebuildFromAgent re-renders the transcript from the agent's current
// message list (used after /compact and /clear).
func (m *Model) rebuildFromAgent() {
	if m.chatAgent == nil {
		return
	}
	for _, message := range m.chatAgent.Messages {
		text := ""
		for _, block := range message.Content {
			if block.Text != nil {
				text += *block.Text
			}
		}
		if text == "" {
			continue
		}
		if message.Role == types.RoleUser {
			m.log = append(m.log, logEntry{kind: "user", text: text})
			m.pushUserEchoLines(text)
		} else {
			m.log = append(m.log, logEntry{kind: "assistant", text: text})
			m.pushAssistantLines(text)
		}
	}
	m.rebuildTranscript()
}

// ChatTurn runs one turn and persists the transcript.
func ChatTurn(m *Model, prompt string) (string, error) {
	if m.chatAgent == nil {
		return "", errNoAgent
	}
	final, err := m.chatAgent.RunOnce(prompt)
	if m.handle != nil && err == nil {
		_ = m.chatAgent.PersistTranscript()
	}
	return final, err
}

type tuiError string

func (e tuiError) Error() string { return string(e) }

const errNoAgent = tuiError("no chat agent attached")
