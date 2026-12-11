package agent

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/digiogithub/pando/internal/caveman"
	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/prompt"
	"github.com/digiogithub/pando/internal/llm/provider"
	"github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/message"
	"github.com/digiogithub/pando/pkg/mesnada/models"
)

func guardEnv(t *testing.T, id string, mutate func(a *config.Agent)) (*autoEnv, *scriptedProvider, string) {
	t.Helper()
	env := newAutoEnv(t, withAutoConfig(func(c *config.ModelAutoModeConfig) { c.Enabled = false }))
	if mutate != nil {
		cfg := config.Get()
		a := cfg.Agents[config.AgentCoder]
		mutate(&a)
		cfg.Agents[config.AgentCoder] = a
	}
	t.Cleanup(func() { sysUpdates.forget(id); tools.UnregisterTodoCallbacks(id) })
	return env, env.provs[autoCoder], env.session(id, autoCoder)
}

func distinctToolReply(call int) []provider.ProviderEvent {
	tc := message.ToolCall{ID: fmt.Sprintf("c%d", call), Name: "echo", Input: fmt.Sprintf(`{"n":%d}`, call), Type: "function", Finished: true}
	return []provider.ProviderEvent{{Type: provider.EventComplete, Response: &provider.ProviderResponse{
		ToolCalls: []message.ToolCall{tc}, FinishReason: message.FinishReasonToolUse,
	}}}
}

func historyHasUpdate(history []message.Message, substr string) bool {
	for _, m := range history {
		if IsSystemUpdateMessage(m) && strings.Contains(m.Content().Text, substr) {
			return true
		}
	}
	return false
}

func TestLoopGuardObserve(t *testing.T) {
	call := func(id, in string) message.ToolCall { return message.ToolCall{ID: id, Name: "grep", Input: in} }
	ok := func(id string) message.ToolResult { return message.ToolResult{ToolCallID: id, Content: "fine"} }
	fail := func(id, c string) message.ToolResult {
		return message.ToolResult{ToolCallID: id, Content: c, IsError: true}
	}

	tests := []struct {
		name  string
		steps []struct {
			c message.ToolCall
			r message.ToolResult
		}
		want []loopVerdict
	}{
		{
			name: "identical calls warn on third and stop on fourth",
			steps: []struct {
				c message.ToolCall
				r message.ToolResult
			}{{call("1", `{"a":1,"b":2}`), ok("1")}, {call("2", `{"b":2, "a":1}`), ok("2")}, {call("3", `{"a":1,"b":2}`), ok("3")}, {call("4", `{"a":1,"b":2}`), ok("4")}},
			want: []loopVerdict{loopOK, loopOK, loopWarn, loopStop},
		},
		{
			name: "different arguments never loop",
			steps: []struct {
				c message.ToolCall
				r message.ToolResult
			}{{call("1", `{"a":1}`), ok("1")}, {call("2", `{"a":2}`), ok("2")}, {call("3", `{"a":3}`), ok("3")}, {call("4", `{"a":4}`), ok("4")}},
			want: []loopVerdict{loopOK, loopOK, loopOK, loopOK},
		},
		{
			name: "same error with varying arguments warns",
			steps: []struct {
				c message.ToolCall
				r message.ToolResult
			}{{call("1", `{"a":1}`), fail("1", "no such file")}, {call("2", `{"a":2}`), fail("2", "no such file")}, {call("3", `{"a":3}`), fail("3", "no such file")}},
			want: []loopVerdict{loopOK, loopOK, loopWarn},
		},
		{
			name: "changing approach after the warning resets",
			steps: []struct {
				c message.ToolCall
				r message.ToolResult
			}{{call("1", `{}`), ok("1")}, {call("2", `{}`), ok("2")}, {call("3", `{}`), ok("3")}, {call("4", `{"x":1}`), ok("4")}, {call("5", `{}`), ok("5")}, {call("6", `{}`), ok("6")}},
			want: []loopVerdict{loopOK, loopOK, loopWarn, loopOK, loopOK, loopOK},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := &loopGuard{}
			for i, s := range tt.steps {
				got, detail := g.observe([]message.ToolCall{s.c}, []message.ToolResult{s.r})
				if got != tt.want[i] {
					t.Fatalf("step %d: verdict %v, want %v", i+1, got, tt.want[i])
				}
				if got != loopOK && !strings.Contains(detail, "grep(") {
					t.Fatalf("detail should name the repeated call, got %q", detail)
				}
			}
		})
	}
}

func TestDoomLoopWarnsThenStopsRun(t *testing.T) {
	env, prov, id := guardEnv(t, "s-doom", nil)
	prov.respond = func(call int, _ []message.Message) []provider.ProviderEvent {
		return toolReply(fmt.Sprintf("c%d", call), "echo") // identical arguments every time
	}
	events := env.run(id, "go")

	if got := prov.callCount(); got != 4 {
		t.Fatalf("expected 4 requests (warn on 3rd, stop after 4th), got %d", got)
	}
	if got := env.tool.runs(); got != 4 {
		t.Fatalf("expected 4 tool runs, got %d", got)
	}
	if !historyHasUpdate(prov.history(3), "same call has now been made") {
		t.Fatal("the model was not told it is repeating itself")
	}
	if final := finalEvent(events); final.Type != AgentEventTypeResponse {
		t.Fatalf("run should end with a response, got %v", final.Type)
	}
	found := false
	for _, n := range notices(events) {
		if strings.Contains(n, "kept repeating the same call") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected a visible stop message, got %v", notices(events))
	}
}

func TestMaxStepsLastStepRefusesTools(t *testing.T) {
	env, prov, id := guardEnv(t, "s-steps", func(a *config.Agent) { a.MaxSteps = 3 })
	prov.respond = func(call int, _ []message.Message) []provider.ProviderEvent { return distinctToolReply(call) }
	events := env.run(id, "go")

	if got := prov.callCount(); got != 3 {
		t.Fatalf("expected exactly 3 requests, got %d", got)
	}
	if got := env.tool.runs(); got != 2 {
		t.Fatalf("tool must run on steps 1-2 only, ran %d times", got)
	}
	if !historyHasUpdate(prov.history(2), "This is your last step") {
		t.Fatal("last-step notice missing from the final request")
	}
	if historyHasUpdate(prov.history(1), "This is your last step") {
		t.Fatal("last-step notice must not appear before the last step")
	}
	var refused bool
	for _, m := range env.msgs.all(id) {
		for _, tr := range m.ToolResults() {
			if tr.IsError && strings.Contains(tr.Content, "step limit") {
				refused = true
			}
		}
	}
	if !refused {
		t.Fatal("tool call on the last step must be refused with a tool error")
	}
	if final := finalEvent(events); final.Type != AgentEventTypeResponse {
		t.Fatalf("run should end with a response, got %v", final.Type)
	}
}

func TestResolveMaxStepsDefaults(t *testing.T) {
	tests := []struct {
		name           string
		agent          config.AgentName
		cfg            config.Agent
		nonInteractive bool
		want           int
	}{
		{"coder interactive unlimited", config.AgentCoder, config.Agent{}, false, 0},
		{"coder non-interactive capped", config.AgentCoder, config.Agent{}, true, config.DefaultUnattendedMaxSteps},
		{"task agent capped", config.AgentTask, config.Agent{}, false, config.DefaultUnattendedMaxSteps},
		{"explicit value wins", config.AgentCoder, config.Agent{MaxSteps: 50}, true, 50},
		{"negative means unlimited", config.AgentTask, config.Agent{MaxSteps: -1}, true, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := config.ResolveMaxSteps(tt.agent, tt.cfg, tt.nonInteractive); got != tt.want {
				t.Fatalf("got %d, want %d", got, tt.want)
			}
		})
	}
}

func setTodos(t *testing.T, id string, items string) {
	t.Helper()
	ctx := context.WithValue(context.Background(), tools.SessionIDContextKey, id)
	_, err := tools.NewTodoWriteTool().Run(ctx, tools.ToolCall{Input: `{"todos":` + items + `}`})
	if err != nil {
		t.Fatal(err)
	}
}

const openTodos = `[{"content":"write tests","status":"in_progress","priority":"high"},{"content":"ship","status":"pending","priority":"low"}]`

func TestCompletionCheckOnce(t *testing.T) {
	tests := []struct {
		name      string
		check     string
		wantCalls int
	}{
		{"off by default", "", 1},
		{"light asks once", "light", 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id := "s-complete-" + tt.name
			env, prov, sid := guardEnv(t, id, func(a *config.Agent) { a.CompletionCheck = tt.check })
			setTodos(t, id, openTodos)
			prov.respond = func(int, []message.Message) []provider.ProviderEvent { return textReply("done") }
			env.run(sid, "go")
			if got := prov.callCount(); got != tt.wantCalls {
				t.Fatalf("calls = %d, want %d", got, tt.wantCalls)
			}
			if tt.wantCalls == 2 && !historyHasUpdate(prov.history(1), "2 unfinished todo item") {
				t.Fatal("completion-check notice missing")
			}
		})
	}
}

func TestCompletionCheckSilentWhenTodosDone(t *testing.T) {
	env, prov, id := guardEnv(t, "s-complete-done", func(a *config.Agent) { a.CompletionCheck = "light" })
	setTodos(t, id, `[{"content":"x","status":"completed","priority":"low"}]`)
	prov.respond = func(int, []message.Message) []provider.ProviderEvent { return textReply("done") }
	env.run(id, "go")
	if got := prov.callCount(); got != 1 {
		t.Fatalf("calls = %d, want 1", got)
	}
}

func TestModeSwitchEmitsSystemUpdateBeforeUserTurn(t *testing.T) {
	env, prov, id := guardEnv(t, "s-mode", nil)
	t.Cleanup(func() { SetCavemanMode(id, caveman.ModeOff) })
	prov.respond = func(int, []message.Message) []provider.ProviderEvent { return textReply("ok") }

	env.run(id, "first") // seeds the baselines
	SetCavemanMode(id, caveman.ModeFull)
	env.run(id, "second")

	h := prov.history(1)
	last := h[len(h)-1]
	if last.Role != message.User || last.Content().Text != "second" {
		t.Fatalf("newest turn should be the user message, got %q", last.Content().Text)
	}
	prev := h[len(h)-2]
	if !IsSystemUpdateMessage(prev) || !strings.Contains(prev.Content().Text, "caveman") {
		t.Fatalf("expected a caveman system-update right before the user turn, got %q", prev.Content().Text)
	}

	// Append-only: the notice is stored and nothing is repeated on the next turn.
	env.run(id, "third")
	count := 0
	for _, m := range prov.history(2) {
		if IsSystemUpdateMessage(m) {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("notice must be sent once and kept in history, found %d", count)
	}
}

func TestSystemUpdatesCollect(t *testing.T) {
	todo := func(status, content string) tools.TodoItem { return tools.TodoItem{Status: status, Content: content} }
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	tests := []struct {
		name    string
		seed    updateInputs
		next    updateInputs
		want    []string // substrings, one per expected notice
		wantNil bool
	}{
		{
			name:    "first call only seeds",
			seed:    updateInputs{Todos: []tools.TodoItem{todo("pending", "a")}},
			next:    updateInputs{Todos: []tools.TodoItem{todo("pending", "a")}},
			wantNil: true,
		},
		{
			name: "todo list changed outside the model",
			seed: updateInputs{},
			next: updateInputs{Todos: []tools.TodoItem{todo("in_progress", "ship it")}},
			want: []string{"[~] ship it"},
		},
		{
			name: "mode switched on",
			seed: updateInputs{},
			next: updateInputs{Modes: modeSnapshot{Caveman: caveman.ModeFull}},
			want: []string{"Now active: caveman (full)"},
		},
		{
			name: "mode switched off",
			seed: updateInputs{Modes: modeSnapshot{Caveman: caveman.ModeFull}},
			next: updateInputs{},
			want: []string{"You are no longer in caveman (full). Stop following its instructions; keep following anything the user asked for."},
		},
		{
			name: "persona replaced",
			seed: updateInputs{Modes: modeSnapshot{Persona: "reviewer"}},
			next: updateInputs{Modes: modeSnapshot{Persona: "architect"}},
			want: []string{"no longer in persona reviewer", "Now active: persona architect"},
		},
		{
			name: "instruction file changed",
			seed: updateInputs{CheckFiles: true, ContextFile: []prompt.ContextFile{{Path: "AGENTS.md", Content: "v1"}}},
			next: updateInputs{CheckFiles: true, ContextFile: []prompt.ContextFile{{Path: "AGENTS.md", Content: "v2 rules"}}},
			want: []string{"AGENTS.md was changed on disk"},
		},
		{
			name:    "instruction file unchanged",
			seed:    updateInputs{CheckFiles: true, ContextFile: []prompt.ContextFile{{Path: "AGENTS.md", Content: "v1"}}},
			next:    updateInputs{CheckFiles: true, ContextFile: []prompt.ContextFile{{Path: "AGENTS.md", Content: "v1"}}},
			wantNil: true,
		},
		{
			name: "elapsed wall time",
			seed: updateInputs{},
			next: updateInputs{Now: base.Add(31 * time.Minute), RunStart: base, ElapsedStep: 30 * time.Minute},
			want: []string{"31 minutes of wall time"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &systemUpdates{sessions: map[string]*sessionUpdateState{}}
			if got := s.collect("s", tt.seed); got != nil {
				t.Fatalf("seed call must return nothing, got %v", got)
			}
			got := s.collect("s", tt.next)
			if tt.wantNil {
				if len(got) != 0 {
					t.Fatalf("expected no notices, got %v", got)
				}
				return
			}
			if len(got) != len(tt.want) {
				t.Fatalf("got %d notices %v, want %d", len(got), got, len(tt.want))
			}
			for i, w := range tt.want {
				if !strings.Contains(got[i], w) {
					t.Fatalf("notice %d = %q, want substring %q", i, got[i], w)
				}
			}
			if again := s.collect("s", tt.next); len(again) != 0 {
				t.Fatalf("notices are deltas, second collect returned %v", again)
			}
		})
	}
}

func TestSystemUpdateEnvelope(t *testing.T) {
	text := FormatSystemUpdate([]string{"one", " ", "two"})
	if text != "<system-update>\none\ntwo\n</system-update>" {
		t.Fatalf("unexpected envelope %q", text)
	}
	if !IsSystemUpdateText(text) || IsSystemUpdateText("hello <system-update>") {
		t.Fatal("prefix detection is wrong")
	}
}

func TestAfterCompactionCarriesGoalAndTodos(t *testing.T) {
	s := &systemUpdates{sessions: map[string]*sessionUpdateState{}}
	s.state("g").goal = "ship the feature"
	got := s.afterCompaction("g", []tools.TodoItem{{Status: "pending", Content: "step"}})
	if len(got) != 2 || !strings.Contains(got[0], "ship the feature") || !strings.Contains(got[1], "[ ] step") {
		t.Fatalf("unexpected post-compaction notices: %v", got)
	}
}

func TestFormatSubagentsSection(t *testing.T) {
	if formatSubagentsSection(nil) != "" {
		t.Fatal("no subagents, no section")
	}
	tasks := []*models.Task{
		{ID: "task-b", Status: models.TaskStatusRunning, Prompt: "Investigate flaky test\nmore detail"},
		{ID: "task-a", Status: models.TaskStatusPending, Prompt: "Write docs"},
		{ID: "task-z", Status: models.TaskStatusCompleted, Prompt: "Old work"},
	}
	got := formatSubagentsSection(subagentInfosFromTasks(tasks))
	for _, want := range []string{"<subagents>", "- task-a [pending] Write docs", "- task-b [running] Investigate flaky test", "- task-z [completed] Old work", "</subagents>"} {
		if !strings.Contains(got, want) {
			t.Fatalf("section missing %q:\n%s", want, got)
		}
	}
	if strings.Index(got, "task-a") > strings.Index(got, "task-z") {
		t.Fatal("active tasks must be listed before finished ones")
	}
}

func TestRunEndCompactionThreshold(t *testing.T) {
	env, _, _ := guardEnv(t, "s-bg", nil)
	// window 100000, available 97440; 70% = 68208
	tests := []struct {
		name   string
		tokens int64
		cfg    float64
		want   bool
	}{
		{"below threshold", 60000, 0, false},
		{"above default threshold", 70000, 0, true},
		{"custom threshold", 50000, 0.4, true},
		{"disabled", 90000, -1, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := config.Get()
			a := cfg.Agents[config.AgentCoder]
			a.RunEndCompactThreshold = tt.cfg
			cfg.Agents[config.AgentCoder] = a
			sess, _ := env.a.sessions.Get(context.Background(), "x")
			sess.PromptTokens = tt.tokens
			if got := env.a.shouldCompactAtRunEnd(sess); got != tt.want {
				t.Fatalf("got %v, want %v", got, tt.want)
			}
		})
	}
}

// all returns every stored message of a session.
func (m *autoMemMessages) all(sessionID string) []message.Message {
	msgs, _ := m.List(context.Background(), sessionID)
	return msgs
}
