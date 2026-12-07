// Ported turn-loop tests (turn_loops_tests.rs subset) with a scripted
// provider: multi-round tool execution, batch nudge, empty-post-tool guard,
// context-limit retry, history cap, validation errors.
package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/ChaosJohn/gcode/internal/provider"
	"github.com/ChaosJohn/gcode/internal/sessionstore"
	"github.com/ChaosJohn/gcode/internal/toolcore"
	"github.com/ChaosJohn/gcode/internal/types"
)

// scriptedProvider replays pre-recorded responses in order.
type scriptedProvider struct {
	responses []scriptedResponse
	calls     int
	failures  map[int]string
}

type scriptedResponse struct {
	text      string
	toolCalls []types.ToolCall
}

func (p *scriptedProvider) Name() string              { return "scripted" }
func (p *scriptedProvider) Model() string             { return "scripted-1" }
func (p *scriptedProvider) SetModel(string) error     { return nil }
func (p *scriptedProvider) AvailableModels() []string { return nil }
func (p *scriptedProvider) SupportsImageInput() bool  { return false }
func (p *scriptedProvider) SupportsCompaction() bool  { return false }
func (p *scriptedProvider) Fork() provider.Provider   { return p }
func (p *scriptedProvider) InvalidateCredentials()    {}

func (p *scriptedProvider) Complete(turn provider.TurnRequest, emit func(types.StreamEvent) error) error {
	index := p.calls
	p.calls++
	if message, ok := p.failures[index]; ok {
		return &scriptedError{message}
	}
	if index >= len(p.responses) {
		return &scriptedError{"script exhausted"}
	}
	response := p.responses[index]
	if response.text != "" {
		if err := emit(types.TextDelta{Text: response.text}); err != nil {
			return err
		}
	}
	for _, call := range response.toolCalls {
		_ = emit(types.ToolUseStart{ID: call.ID, Name: call.Name})
		raw, _ := json.Marshal(call.Input)
		_ = emit(types.ToolInputDeltaFor{ID: call.ID, Delta: string(raw)})
		_ = emit(types.ToolUseEndFor{ID: call.ID})
	}
	return emit(types.MessageEnd{})
}

type scriptedError struct{ message string }

func (e *scriptedError) Error() string { return e.message }

// echoTool echoes its input; the recorded provider outputs use it.
type echoTool struct{}

func (echoTool) Name() string                      { return "echo" }
func (echoTool) Description() string               { return "Echo the input." }
func (echoTool) ParametersSchema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (echoTool) Execute(input json.RawMessage, _ toolcore.ToolContext) (toolcore.ToolOutput, error) {
	return toolcore.NewToolOutput("echoed: " + string(input)), nil
}

// batchTool satisfies the batch-nudge availability check.
type batchTool struct{}

func (batchTool) Name() string                      { return "batch" }
func (batchTool) Description() string               { return "Run tools in parallel." }
func (batchTool) ParametersSchema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (batchTool) Execute(input json.RawMessage, _ toolcore.ToolContext) (toolcore.ToolOutput, error) {
	return toolcore.NewToolOutput("batched"), nil
}

func newScriptedAgent(responses []scriptedResponse) (*Agent, *scriptedProvider) {
	p := &scriptedProvider{responses: responses}
	registry := NewRegistry()
	registry.Register(echoTool{})
	registry.Register(batchTool{})
	agent := NewAgent(nil, registry)
	agent.Provider = p
	return agent, p
}

// A full multi-round conversation: tool call → result → final text.
func TestRunOnceMultiRound(t *testing.T) {
	first := json.RawMessage(`{"text":"hi"}`)
	agent, _ := newScriptedAgent([]scriptedResponse{
		{text: "Let me check.", toolCalls: []types.ToolCall{
			{ID: "t1", Name: "echo", Input: first}}},
		{text: "All done."},
	})
	final, err := agent.RunOnce("hello")
	if err != nil {
		t.Fatal(err)
	}
	if final != "All done." {
		t.Fatalf("final: %q", final)
	}
	// Transcript: user, assistant(text+tool_use), user(tool_result), assistant.
	if len(agent.Messages) != 4 {
		t.Fatalf("messages: %d", len(agent.Messages))
	}
	result := agent.Messages[2]
	if result.Role != types.RoleUser {
		t.Fatalf("result role: %s", result.Role)
	}
	if result.Content[0].Content == nil || !strings.Contains(*result.Content[0].Content, "echoed") {
		t.Fatalf("tool result: %+v", result.Content[0])
	}
	// The assistant message carries the tool_use block.
	blocks := agent.Messages[1].Content
	if len(blocks) != 2 || blocks[1].Type != types.BlockToolUse {
		t.Fatalf("assistant blocks: %+v", blocks)
	}
}

// Ported BATCH_NUDGE shape: after 3 sequential single-tool rounds the next
// request carries the reminder user message.
func TestBatchNudgeAfterSequentialRounds(t *testing.T) {
	input := json.RawMessage(`{}`)
	var requests [][]types.Message
	responses := make([]scriptedResponse, 0, 6)
	for i := 0; i < 4; i++ {
		responses = append(responses, scriptedResponse{
			toolCalls: []types.ToolCall{{ID: string(rune('a' + i)), Name: "echo", Input: input}},
		})
	}
	responses = append(responses, scriptedResponse{text: "done"})
	agent, provider := newScriptedAgent(responses)
	agent.Provider = &capturingProvider{inner: provider, capture: &requests}
	if _, err := agent.RunOnce("go"); err != nil {
		t.Fatal(err)
	}
	nudged := false
	for _, request := range requests {
		for _, message := range request {
			if message.Content[0].Text == nil {
				continue
			}
			if strings.Contains(*message.Content[0].Text, "use the batch tool instead") {
				nudged = true
			}
		}
	}
	if !nudged {
		t.Fatalf("batch nudge never injected; requests=%d", len(requests))
	}
}

type capturingProvider struct {
	inner   *scriptedProvider
	capture *[][]types.Message
}

func (c *capturingProvider) Name() string              { return c.inner.Name() }
func (c *capturingProvider) Model() string             { return c.inner.Model() }
func (c *capturingProvider) SetModel(m string) error   { return c.inner.SetModel(m) }
func (c *capturingProvider) AvailableModels() []string { return nil }
func (c *capturingProvider) SupportsImageInput() bool  { return false }
func (c *capturingProvider) SupportsCompaction() bool  { return false }
func (c *capturingProvider) Fork() provider.Provider   { return c }
func (c *capturingProvider) InvalidateCredentials()    {}

func (c *capturingProvider) Complete(turn provider.TurnRequest, emit func(types.StreamEvent) error) error {
	*c.capture = append(*c.capture, turn.Messages)
	return c.inner.Complete(turn, emit)
}

// The empty-post-tool guard retries instead of silently ending the task.
func TestEmptyPostToolGuard(t *testing.T) {
	input := json.RawMessage(`{}`)
	agent, _ := newScriptedAgent([]scriptedResponse{
		{toolCalls: []types.ToolCall{{ID: "t1", Name: "echo", Input: input}}},
		{}, {}, {}, // three empty responses: retried, not terminal
		{text: "recovered"},
	})
	final, err := agent.RunOnce("go")
	if err != nil {
		t.Fatal(err)
	}
	if final != "recovered" {
		t.Fatalf("final: %q", final)
	}
	if agent.Provider.(*scriptedProvider).calls != 5 {
		t.Fatalf("calls: %d", agent.Provider.(*scriptedProvider).calls)
	}
}

// Context-limit errors retry a bounded number of times.
func TestContextLimitRetryBound(t *testing.T) {
	agent, provider := newScriptedAgent([]scriptedResponse{{text: "ok"}})
	provider.failures = map[int]string{}
	for i := 0; i < MaxContextLimitRetries+1; i++ {
		provider.failures[i] = "prompt is too long: 999999 tokens > 200000"
	}
	_, err := agent.RunOnce("go")
	if err == nil || !strings.Contains(err.Error(), "compaction retries") {
		t.Fatalf("retry bound: %v", err)
	}
	if provider.calls != MaxContextLimitRetries+1 {
		t.Fatalf("calls: %d", provider.calls)
	}
}

// Malformed (non-object) tool input surfaces as a user-side error result.
func TestMalformedToolInput(t *testing.T) {
	agent, _ := newScriptedAgent([]scriptedResponse{
		{toolCalls: []types.ToolCall{{ID: "t1", Name: "echo", Input: json.RawMessage(`[1,2]`)}}},
		{text: "handled"},
	})
	if _, err := agent.RunOnce("go"); err != nil {
		t.Fatal(err)
	}
	result := agent.Messages[2].Content[0].Content
	if result == nil || !strings.Contains(*result, "non-object JSON input") {
		t.Fatalf("validation: %v", result)
	}
}

// Huge tool outputs are capped with the upstream notice.
func TestCapToolOutputForHistory(t *testing.T) {
	output := toolcore.NewToolOutput(strings.Repeat("x", maxToolOutputCharsForHistory+1000))
	capped := capToolOutputForHistory("read", output)
	if len([]rune(capped.Output)) > maxToolOutputCharsForHistory+400 {
		t.Fatalf("not capped: %d", len(capped.Output))
	}
	if !strings.Contains(capped.Output, "Tool output truncated by jcode") {
		t.Fatalf("notice missing")
	}
}

// Unknown tools error into the transcript as tool results.
func TestUnknownTool(t *testing.T) {
	agent, _ := newScriptedAgent([]scriptedResponse{
		{toolCalls: []types.ToolCall{{ID: "t1", Name: "nope", Input: json.RawMessage(`{}`)}}},
		{text: "ok"},
	})
	if _, err := agent.RunOnce("go"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(*agent.Messages[2].Content[0].Content, "Unknown tool: nope") {
		t.Fatalf("unknown tool result: %v", agent.Messages[2].Content[0].Content)
	}
}

// The registry maps MCP dispatch aliases onto their tools.
func TestRegistryAlias(t *testing.T) {
	registry := NewRegistry()
	registry.Register(echoTool{})
	registry.RegisterAlias("mcp__srv__echo", "echo")
	tool, ok := registry.Get("mcp__srv__echo")
	if !ok || tool.Name() != "echo" {
		t.Fatalf("alias lookup failed")
	}
	if _, ok := registry.Get("missing"); ok {
		t.Fatalf("phantom tool")
	}
}

// M4 wiring: the transcript persists through the sessionstore model and
// reloads (snapshot + journal) with the full conversation.
func TestPersistenceAcrossReload(t *testing.T) {
	input := json.RawMessage(`{"text":"hi"}`)
	agent, _ := newScriptedAgent([]scriptedResponse{
		{text: "checking", toolCalls: []types.ToolCall{
			{ID: "t1", Name: "echo", Input: input}}},
		{text: "finished"},
	})
	store := sessionstore.NewStore(sessionstore.Session{ID: "persist-1"}, t.TempDir())
	agent.WirePersistence(store)
	if _, err := agent.RunOnce("hello"); err != nil {
		t.Fatal(err)
	}
	// Reload from disk through a fresh store.
	reloaded, err := sessionstore.Open(t.TempDir(), "persist-1")
	if err == nil || reloaded != nil {
		t.Fatalf("wrong home should not resolve")
	}
	home := filepath.Dir(filepath.Dir(store.Path()))
	reloaded, err = sessionstore.Open(home, "persist-1")
	if err != nil {
		t.Fatal(err)
	}
	// user, assistant(tool_use), user(tool_result), assistant(final).
	if len(reloaded.Session.Messages) != 4 {
		t.Fatalf("persisted messages: %d", len(reloaded.Session.Messages))
	}
	if reloaded.Session.Messages[0].Role != types.RoleUser {
		t.Fatalf("first role: %s", reloaded.Session.Messages[0].Role)
	}
	last := reloaded.Session.Messages[3]
	if last.Content[0].Text == nil || *last.Content[0].Text != "finished" {
		t.Fatalf("final text: %+v", last.Content[0])
	}
}

// Interrupt mid-stream: the emit callback aborts, the partial reply is
// returned without error, and LastInterrupted is set.
func TestRunOnceInterrupted(t *testing.T) {
	agentInstance := NewAgent(nil, NewRegistry())
	agentInstance.System = "test"
	sawFirst := make(chan struct{})
	var once sync.Once
	providerInstance := &interruptFakeProvider{}
	providerInstance.unblock = make(chan struct{})
	agentInstance = NewAgent(providerInstance, NewRegistry())
	agentInstance.Hooks.OnEvent = func(event types.StreamEvent) error {
		if _, ok := event.(types.TextDelta); ok {
			once.Do(func() { close(sawFirst) })
		}
		return nil
	}
	go func() {
		<-sawFirst
		agentInstance.Interrupt()
		close(providerInstance.unblock)
	}()
	final, err := agentInstance.RunOnce("long question")
	if err != nil {
		t.Fatalf("interrupted turn errored: %v", err)
	}
	if !agentInstance.LastInterrupted {
		t.Fatal("LastInterrupted not set")
	}
	if !strings.Contains(final, "partial") {
		t.Fatalf("partial reply missing: %q", final)
	}
	// The next turn starts clean.
	agentInstance.Hooks.OnEvent = nil
	if _, err := agentInstance.RunOnce("again"); err != nil {
		t.Fatalf("post-interrupt turn: %v", err)
	}
	if agentInstance.LastInterrupted {
		t.Fatal("LastInterrupted leaked into next turn")
	}
}

type interruptFakeProvider struct {
	calls   int
	unblock chan struct{}
}

func (p *interruptFakeProvider) Name() string              { return "fake" }
func (p *interruptFakeProvider) Model() string             { return "fake-1" }
func (p *interruptFakeProvider) SetModel(string) error     { return nil }
func (p *interruptFakeProvider) AvailableModels() []string { return nil }
func (p *interruptFakeProvider) SupportsImageInput() bool  { return false }
func (p *interruptFakeProvider) SupportsCompaction() bool  { return false }
func (p *interruptFakeProvider) Fork() provider.Provider   { return p }
func (p *interruptFakeProvider) InvalidateCredentials()    {}
func (p *interruptFakeProvider) Complete(turn provider.TurnRequest,
	emit func(types.StreamEvent) error) error {
	p.calls++
	for i := 0; i < 5; i++ {
		if err := emit(types.TextDelta{Text: fmt.Sprintf("partial-%d ", i)}); err != nil {
			return err
		}
		if i == 0 {
			<-p.unblock // the test calls Interrupt, then closes this
		}
	}
	return emit(types.MessageEnd{})
}

// A provider that failed to assemble must surface an error, never a nil
// dereference on the first message (the TUI/serve panic regression).
func TestRunOnceWithoutProvider(t *testing.T) {
	agentInstance := NewAgent(nil, NewRegistry())
	final, err := agentInstance.RunOnce("hello")
	if err == nil {
		t.Fatal("nil provider should error")
	}
	if !errors.Is(err, ErrNoProvider) {
		t.Fatalf("want ErrNoProvider, got %v", err)
	}
	if final != "" {
		t.Fatalf("final = %q", final)
	}
	if !strings.Contains(err.Error(), "gcode doctor") {
		t.Fatalf("error should point at doctor: %v", err)
	}
	// The user message is not poisoned into history on a blocked send.
	if len(agentInstance.Messages) != 0 {
		t.Fatalf("messages = %d", len(agentInstance.Messages))
	}
}
