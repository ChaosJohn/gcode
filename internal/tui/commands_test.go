// Slash-command tests: dispatch, aliases, help rendering, model switching,
// clear/cls separation, compaction, cancel and quit.
package tui

import (
	"strings"
	"testing"

	"github.com/ChaosJohn/gcode/internal/agent"
	"github.com/ChaosJohn/gcode/internal/provider"
	"github.com/ChaosJohn/gcode/internal/sessionstore"
	"github.com/ChaosJohn/gcode/internal/types"
)

func commandModel(t *testing.T) *Model {
	t.Helper()
	m, _ := testModel(t)
	store := sessionstore.NewStore(sessionstore.Session{
		ID: "cmd-1", Status: "active", WorkingDir: t.TempDir()}, mHome(t))
	if err := store.Save(); err != nil {
		t.Fatal(err)
	}
	BuildChatAgent(m, store)
	m.mode = viewChat
	return m
}

func TestCommandDetection(t *testing.T) {
	for _, ok := range []string{"/help", "  /model  ", "/model gpt", "/quit"} {
		if !isCommandInput(ok) {
			t.Fatalf("%q should be a command", ok)
		}
	}
	for _, no := range []string{"hello", "", "//not-a-command", "  "} {
		if isCommandInput(no) {
			t.Fatalf("%q should not be a command", no)
		}
	}
}

func TestHelpCommandAliases(t *testing.T) {
	for _, name := range []string{"/help", "/?", "/commands", "/HELP"} {
		m := commandModel(t)
		m.runCommand(name)
		joined := strings.Join(m.transcript, "\n")
		for _, want := range []string{"/model", "/compact", "/clear", "/quit", "keys"} {
			if !strings.Contains(joined, want) {
				t.Fatalf("%s output missing %q:\n%s", name, want, joined)
			}
		}
	}
}

func TestUnknownCommand(t *testing.T) {
	m := commandModel(t)
	m.runCommand("/nonesuch")
	joined := strings.Join(m.transcript, "\n")
	if !strings.Contains(joined, "unknown command /nonesuch") {
		t.Fatalf("transcript = %s", joined)
	}
	if !strings.Contains(joined, "/help") {
		t.Fatal("should point at /help")
	}
}

func TestModelCommandSwitchesAndPersists(t *testing.T) {
	m := commandModel(t)
	m.chatAgent.Provider = &modelCatalogProvider{model: "model-a",
		catalog: []string{"model-a", "model-b", "model-c"}}
	m.modelName = "model-a"

	m.runCommand("/model")
	joined := strings.Join(m.transcript, "\n")
	if !strings.Contains(joined, "model-a") || !strings.Contains(joined, "model-c") {
		t.Fatalf("list = %s", joined)
	}
	if !strings.Contains(joined, "* model-a") {
		t.Fatalf("current marker missing: %s", joined)
	}

	// Switch by name.
	m.runCommand("/model model-b")
	if got := m.chatAgent.Provider.Model(); got != "model-b" {
		t.Fatalf("provider model = %q", got)
	}
	if m.modelName != "model-b" {
		t.Fatalf("header model = %q", m.modelName)
	}
	// Persisted on the session.
	if m.handle.Session.Model == nil || *m.handle.Session.Model != "model-b" {
		t.Fatalf("session model = %v", m.handle.Session.Model)
	}

	// Switch by 1-based index.
	m.runCommand("/models 3")
	if got := m.chatAgent.Provider.Model(); got != "model-c" {
		t.Fatalf("index switch = %q", got)
	}

	// Out-of-range index is a clean error.
	m.runCommand("/model 9")
	if out := strings.Join(m.transcript, "\n"); !strings.Contains(out, "out of range") {
		t.Fatalf("range error missing: %s", out)
	}

	// A provider without a catalog hints at the free-form switch.
	m.chatAgent.Provider = &modelCatalogProvider{model: "solo"}
	m.runCommand("/model")
	if out := strings.Join(m.transcript, "\n"); !strings.Contains(out, "no model catalog") {
		t.Fatalf("catalog hint missing: %s", out)
	}
}

func TestClearVsCls(t *testing.T) {
	m := commandModel(t)
	m.chatAgent.AddMessage(types.RoleUser,
		[]types.ContentBlock{types.TextBlock("earlier")})
	m.pushUserEcho("earlier")

	// /cls drops the view but keeps context.
	m.runCommand("/cls")
	if len(m.chatAgent.Messages) != 1 {
		t.Fatalf("cls dropped context: %d", len(m.chatAgent.Messages))
	}
	if len(m.log) != 0 {
		t.Fatalf("cls kept log: %d", len(m.log))
	}

	// /clear drops both.
	m.runCommand("/clear")
	if len(m.chatAgent.Messages) != 0 {
		t.Fatalf("clear kept context: %d", len(m.chatAgent.Messages))
	}
	if len(m.handle.Session.Messages) != 0 {
		t.Fatalf("clear kept persisted history: %d", len(m.handle.Session.Messages))
	}
}

func TestSessionsCommand(t *testing.T) {
	m := commandModel(t)
	m.runCommand("/sessions")
	if out := strings.Join(m.transcript, "\n"); !strings.Contains(out, "cmd-1") {
		t.Fatalf("session list = %s", out)
	}
}

func TestCompactCommand(t *testing.T) {
	m := commandModel(t)
	// Short history: nothing to drop.
	m.runCommand("/compact")
	if out := strings.Join(m.transcript, "\n"); !strings.Contains(out, "nothing to compact") {
		t.Fatalf("short history: %s", out)
	}
	// Long history with a summarizing provider compacts.
	m.chatAgent.Provider = &modelCatalogProvider{model: "m", summary: "condensed"}
	// RecentTurnsToKeep user turns must stay, so the history needs more.
	for i := 0; i < 30; i++ {
		role := types.RoleUser
		if i%2 == 1 {
			role = types.RoleAssistant
		}
		m.chatAgent.AddMessage(role,
			[]types.ContentBlock{types.TextBlock("turn " + string(rune('a'+i)))})
	}
	before := len(m.chatAgent.Messages)
	m.runCommand("/compact")
	after := len(m.chatAgent.Messages)
	if after >= before {
		t.Fatalf("compaction kept %d of %d", after, before)
	}
	if out := strings.Join(m.transcript, "\n"); !strings.Contains(out, "compacted: dropped") {
		t.Fatalf("compact output = %s", out)
	}
}

func TestCancelAndQuit(t *testing.T) {
	m := commandModel(t)
	// Nothing running.
	m.runCommand("/cancel")
	if out := strings.Join(m.transcript, "\n"); !strings.Contains(out, "nothing is running") {
		t.Fatalf("cancel idle: %s", out)
	}
	// Running turn: interrupt is requested.
	m.generating = true
	m.runCommand("/cancel")
	if !m.chatAgent.LastInterrupted && !m.chatAgent.InterruptRequested() {
		t.Fatal("cancel did not request an interrupt")
	}
	// /quit posts a quit event.
	m.events = make(chan tuiEvent, 1)
	m.runCommand("/quit")
	select {
	case ev := <-m.events:
		if ev.kind != "quit" {
			t.Fatalf("event = %+v", ev)
		}
	default:
		t.Fatal("no quit event")
	}
}

// modelCatalogProvider is a test provider with an opt-in catalog and an
// optional compaction summary.
type modelCatalogProvider struct {
	model   string
	catalog []string
	summary string
}

func (p *modelCatalogProvider) Name() string  { return "catalog" }
func (p *modelCatalogProvider) Model() string { return p.model }
func (p *modelCatalogProvider) SetModel(model string) error {
	if len(p.catalog) > 0 {
		for _, allowed := range p.catalog {
			if allowed == model {
				p.model = model
				return nil
			}
		}
		return errUnknownModel
	}
	p.model = model
	return nil
}
func (p *modelCatalogProvider) AvailableModels() []string { return p.catalog }
func (p *modelCatalogProvider) SupportsImageInput() bool  { return false }
func (p *modelCatalogProvider) SupportsCompaction() bool  { return true }
func (p *modelCatalogProvider) Fork() provider.Provider   { return p }
func (p *modelCatalogProvider) InvalidateCredentials()    {}
func (p *modelCatalogProvider) Complete(turn provider.TurnRequest,
	emit func(types.StreamEvent) error) error {
	if p.summary != "" {
		return emit(types.TextDelta{Text: p.summary})
	}
	return emit(types.MessageEnd{})
}

type providerError string

func (e providerError) Error() string { return string(e) }

const errUnknownModel = providerError("unknown model")

var _ = agent.NewAgent
