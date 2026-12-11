package agent

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/provider"
	"github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/message"
	"github.com/digiogithub/pando/internal/session/history"
)

type historyStubTool struct{}

func (historyStubTool) Info() tools.ToolInfo {
	return tools.ToolInfo{Name: sessionHistoryToolName, Description: "stub", Parameters: map[string]any{}}
}
func (historyStubTool) Run(context.Context, tools.ToolCall) (tools.ToolResponse, error) {
	return tools.NewTextResponse("{}"), nil
}

// recordingSummarizer counts summary requests and keeps the prompt it got.
type recordingSummarizer struct {
	*scriptedProvider
	mu      sync.Mutex
	summary string
	calls   int
	prompts []string
}

func (p *recordingSummarizer) SendMessages(_ context.Context, msgs []message.Message, _ []tools.BaseTool) (*provider.ProviderResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	for _, m := range msgs {
		p.prompts = append(p.prompts, m.Content().Text)
	}
	return &provider.ProviderResponse{Content: p.summary}, nil
}

func um(role message.MessageRole, text string) message.Message {
	return message.Message{Role: role, Parts: []message.ContentPart{message.TextContent{Text: text}}}
}

func TestContextStrategyResolution(t *testing.T) {
	env, _, _ := guardEnv(t, "s-strategy", nil)
	if got := env.a.contextStrategy(); got != config.ContextStrategyCompact {
		t.Fatalf("default = %q", got)
	}
	config.Get().ContextStrategy = "recall"
	if got := env.a.contextStrategy(); got != config.ContextStrategyRecall {
		t.Fatalf("global = %q", got)
	}
	cfg := config.Get()
	ac := cfg.Agents[config.AgentCoder]
	ac.ContextStrategy = "hybrid"
	cfg.Agents[config.AgentCoder] = ac
	if got := env.a.contextStrategy(); got != config.ContextStrategyHybrid {
		t.Fatalf("agent override = %q", got)
	}
}

func TestAnchorIndexExtraction(t *testing.T) {
	region := []message.Message{
		um(message.User, "old: see internal/old/file.go and #12"),
		um(message.Assistant, "Fixed in commit 3f2a9c1b7 touching internal/llm/agent/agent.go.\n"+
			"See https://example.com/docs/page. Set `agents.coder.maxTokens` and `MAX_RETRIES`.\n"+
			"panic: runtime error: index out of range\n--- FAIL: TestCheckpointFooter (0.01s)"),
		um(message.User, "again internal/llm/agent/agent.go and PR #345"),
		um(message.User, "<system-update>\nsee ignored/system/notice.go\n</system-update>"),
	}
	got := buildAnchorIndex(region)
	for _, want := range []string{"## Anchor index", "internal/llm/agent/agent.go", "internal/old/file.go",
		"https://example.com/docs/page", "3f2a9c1b7", "#345", "#12", "panic: runtime error: index out of range",
		"TestCheckpointFooter", "agents.coder.maxTokens", "MAX_RETRIES"} {
		if !strings.Contains(got, want) {
			t.Errorf("anchor index missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "ignored/system/notice.go") {
		t.Error("system-update content must not be indexed")
	}
	if strings.Count(got, "internal/llm/agent/agent.go") != 1 {
		t.Error("anchors must be deduplicated")
	}
	if strings.Index(got, "#345") > strings.Index(got, "#12") {
		t.Error("most recent identifiers come first")
	}

	var many []message.Message
	for i := 0; i < 200; i++ {
		many = append(many, um(message.User, fmt.Sprintf("see pkg/dir%d/file.go", i)))
	}
	capped := buildAnchorIndex(many)
	if n := strings.Count(capped, "pkg/dir"); n != maxAnchorItems {
		t.Fatalf("anchor cap = %d, want %d", n, maxAnchorItems)
	}
	if !strings.Contains(capped, "pkg/dir199/file.go") || strings.Contains(capped, "pkg/dir0/file.go") {
		t.Fatal("cap must keep the newest items")
	}
}

func TestUserRequestsCapsAndExclusions(t *testing.T) {
	long := strings.Repeat("a", 1000)
	region := []message.Message{
		um(message.User, "first request"),
		um(message.Assistant, "answer"),
		um(message.User, "<system-update>\nnotice\n</system-update>"),
		um(message.User, long),
	}
	got := buildUserRequests(region)
	if !strings.Contains(got, "> first request") {
		t.Fatalf("missing request:\n%s", got)
	}
	if strings.Contains(got, "notice") || strings.Contains(got, "answer") {
		t.Fatal("system updates and assistant text must be excluded")
	}
	if strings.Contains(got, strings.Repeat("a", maxUserRequestChars+10)) {
		t.Fatal("per-message cap not applied")
	}

	var many []message.Message
	for i := 0; i < 40; i++ {
		many = append(many, um(message.User, fmt.Sprintf("req-%02d %s", i, strings.Repeat("z", 500))))
	}
	got = buildUserRequests(many)
	if len(got) > maxUserRequestsChars+600 {
		t.Fatalf("total cap exceeded: %d", len(got))
	}
	if !strings.Contains(got, "req-39") || strings.Contains(got, "req-00") || !strings.Contains(got, "older omitted") {
		t.Fatal("newest requests must be kept when over the cap")
	}
}

func TestUserRequestsCarryOverFromPreviousCheckpoint(t *testing.T) {
	prev := um(message.Assistant, "checkpoint\n\n"+userRequestsHeading+"\nx:\n\n> line one\n>\n> line two\n\n> second\n\n## Anchor index\n- Files: a/b.go")
	got := buildUserRequests([]message.Message{prev, um(message.User, "newer")})
	for _, want := range []string{"> line one", "> line two", "> second", "> newer"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q:\n%s", want, got)
		}
	}
	if strings.Index(got, "> second") > strings.Index(got, "> newer") {
		t.Fatal("carried-over requests are older")
	}
}

func bigConversation(t *testing.T, env *autoEnv, sid string, n, chars int) {
	t.Helper()
	ctx := context.Background()
	for i := 0; i < n; i++ {
		role := message.User
		text := fmt.Sprintf("user request %d internal/pkg/file%d.go ", i, i)
		if i%2 == 1 {
			role = message.Assistant
			text = fmt.Sprintf("assistant answer %d ", i)
		}
		if _, err := env.msgs.Create(ctx, sid, message.CreateMessageParams{
			Role: role, Parts: []message.ContentPart{message.TextContent{Text: text + strings.Repeat("x", chars)}},
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func snapshotTexts(msgs []message.Message) map[string]string {
	out := map[string]string{}
	for _, m := range msgs {
		out[m.ID] = m.Content().Text
	}
	return out
}

func TestRecallStrategyBoundaryBeforeTailNoSummarizerCall(t *testing.T) {
	env, _, sid := guardEnv(t, "s-recall", func(a *config.Agent) { a.ContextStrategy = "recall" })
	sessions := newPersistSessions()
	env.a.sessions = sessions
	env.a.tools = append(env.a.tools, historyStubTool{})
	sum := &recordingSummarizer{scriptedProvider: env.provs[autoTask], summary: "SHOULD NOT BE USED"}
	env.a.summarizeProvider = sum

	bigConversation(t, env, sid, 14, 20000) // ~5k tokens each, window 100k
	before := env.msgs.all(sid)
	snap := snapshotTexts(before)

	if err := env.a.compactContext(context.Background(), sid); err != nil {
		t.Fatal(err)
	}
	if sum.calls != 0 {
		t.Fatalf("recall must not call the summarizer, calls=%d", sum.calls)
	}
	after := env.msgs.all(sid)
	for id, text := range snap {
		var found bool
		for _, m := range after {
			if m.ID == id {
				found = true
				if m.Content().Text != text {
					t.Fatalf("message %s was edited", id)
				}
			}
		}
		if !found {
			t.Fatalf("message %s disappeared (history must be append-only)", id)
		}
	}
	if len(after) < len(before)+1 {
		t.Fatal("expected a checkpoint (and a system update) to be appended")
	}

	cpID := sessions.sess[sid].SummaryMessageID
	active := applySummaryBoundary(after, cpID)
	if active[0].ID != cpID {
		t.Fatal("active context must start at the checkpoint")
	}
	cpText := active[0].Content().Text
	for _, want := range []string{"Context checkpoint", "## User requests", "user request 0", "## Anchor index",
		"internal/pkg/file0.go", "## Last assistant message", recoveryFooter} {
		if !strings.Contains(cpText, want) {
			t.Errorf("checkpoint missing %q", want)
		}
	}
	if strings.Contains(cpText, history.TailMarkerOpen) {
		t.Fatal("tail marker must be stripped before the model sees it")
	}
	if len(active) < 2 || active[1].Role != message.User {
		t.Fatal("tail must start at a user message")
	}
	tailFirst := active[1].ID
	var origIdx int
	for i, m := range before {
		if m.ID == tailFirst {
			origIdx = i
		}
	}
	if origIdx == 0 || origIdx >= len(before)-1 {
		t.Fatalf("tail should start mid-history, got index %d of %d", origIdx, len(before))
	}
	// Active = checkpoint + the original tail in order + the post-compaction update (none here: no goal/todos).
	wantTail := before[origIdx:]
	for i, m := range wantTail {
		if active[1+i].ID != m.ID {
			t.Fatalf("tail message %d = %s, want %s", i, active[1+i].ID, m.ID)
		}
	}
	if est := estimateFullTokens(active); est > 40000 {
		t.Fatalf("active context still huge: %d tokens", est)
	}
	if sessions.sess[sid].PromptTokens <= 0 || sessions.sess[sid].CompletionTokens != 0 {
		t.Fatal("prompt tokens should estimate the new context size and completion tokens be zero")
	}

	// A second recall compaction chains cleanly: no duplicate of the old checkpoint.
	bigConversation(t, env, sid, 10, 20000)
	if err := env.a.compactContext(context.Background(), sid); err != nil {
		t.Fatal(err)
	}
	cp2 := sessions.sess[sid].SummaryMessageID
	if cp2 == cpID {
		t.Fatal("second boundary expected")
	}
	active2 := applySummaryBoundary(env.msgs.all(sid), cp2)
	seen := map[string]bool{}
	for _, m := range active2 {
		if seen[m.ID] {
			t.Fatalf("duplicate message %s in active context", m.ID)
		}
		seen[m.ID] = true
		if m.ID == cpID {
			t.Fatal("old checkpoint must not stay in the active context")
		}
	}
	if !strings.Contains(active2[0].Content().Text, "user request 0") {
		t.Fatal("older user requests must be carried over")
	}
	if sum.calls != 0 {
		t.Fatal("still no summarizer call expected")
	}
}

func TestRecallFallsBackToCompactWhenTailTooLarge(t *testing.T) {
	env, _, sid := guardEnv(t, "s-recall-big", func(a *config.Agent) { a.ContextStrategy = "recall" })
	sessions := newPersistSessions()
	env.a.sessions = sessions
	sum := &recordingSummarizer{scriptedProvider: env.provs[autoTask], summary: "LLM SUMMARY"}
	env.a.summarizeProvider = sum

	bigConversation(t, env, sid, 5, 100)
	// The last user turn alone is above half of the 100k window.
	if _, err := env.msgs.Create(context.Background(), sid, message.CreateMessageParams{
		Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: strings.Repeat("y", 240000)}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := env.a.compactContext(context.Background(), sid); err != nil {
		t.Fatal(err)
	}
	if sum.calls != 1 {
		t.Fatalf("expected a compact fallback with one summarizer call, got %d", sum.calls)
	}
	cp, _ := env.msgs.Get(context.Background(), sessions.sess[sid].SummaryMessageID)
	if !strings.Contains(cp.Content().Text, "LLM SUMMARY") {
		t.Fatal("fallback must produce the LLM summary")
	}
}

func TestHybridStrategyUsesLeanPromptAndCheckpointSections(t *testing.T) {
	env, _, sid := guardEnv(t, "s-hybrid", func(a *config.Agent) { a.ContextStrategy = "hybrid" })
	sessions := newPersistSessions()
	env.a.sessions = sessions
	env.a.tools = append(env.a.tools, historyStubTool{})
	sum := &recordingSummarizer{scriptedProvider: env.provs[autoTask], summary: "LEAN SUMMARY"}
	env.a.summarizeProvider = sum

	bigConversation(t, env, sid, 6, 400)
	if err := env.a.compactContext(context.Background(), sid); err != nil {
		t.Fatal(err)
	}
	if sum.calls != 1 || !strings.Contains(strings.Join(sum.prompts, "\n"), "Decisions") {
		t.Fatalf("hybrid must call the summarizer with the lean prompt (calls=%d)", sum.calls)
	}
	cp, _ := env.msgs.Get(context.Background(), sessions.sess[sid].SummaryMessageID)
	text := cp.Content().Text
	for _, want := range []string{"LEAN SUMMARY", "## User requests", "## Anchor index", recoveryFooter} {
		if !strings.Contains(text, want) {
			t.Errorf("hybrid summary missing %q", want)
		}
	}
	if strings.Contains(text, history.TailMarkerOpen) {
		t.Fatal("hybrid has no tail marker")
	}
}

func TestCompactStrategyFooterOnlyWithSessionHistoryTool(t *testing.T) {
	for _, withTool := range []bool{true, false} {
		t.Run(fmt.Sprintf("tool=%v", withTool), func(t *testing.T) {
			env, _, sid := guardEnv(t, fmt.Sprintf("s-compact-%v", withTool), nil)
			sessions := newPersistSessions()
			env.a.sessions = sessions
			if withTool {
				env.a.tools = append(env.a.tools, historyStubTool{})
			}
			sum := &recordingSummarizer{scriptedProvider: env.provs[autoTask], summary: "PLAIN SUMMARY"}
			env.a.summarizeProvider = sum
			bigConversation(t, env, sid, 6, 400)
			if err := env.a.compactContext(context.Background(), sid); err != nil {
				t.Fatal(err)
			}
			cp, _ := env.msgs.Get(context.Background(), sessions.sess[sid].SummaryMessageID)
			text := cp.Content().Text
			if !strings.Contains(text, "PLAIN SUMMARY") || !strings.Contains(text, "## User requests") {
				t.Fatalf("compact summary must keep the summary and add sections:\n%s", text)
			}
			if got := strings.Contains(text, recoveryFooter); got != withTool {
				t.Fatalf("footer present = %v, want %v", got, withTool)
			}
		})
	}
}

func TestPostCompactionUpdateCarriesGoalTodosAndSubagents(t *testing.T) {
	env, _, sid := guardEnv(t, "s-post-update", nil)
	sessions := newPersistSessions()
	env.a.sessions = sessions
	env.a.summarizeProvider = &recordingSummarizer{scriptedProvider: env.provs[autoTask], summary: "S"}
	SetSessionGoal(sid, "ship the feature")
	setTodos(t, sid, `[{"content":"write tests","status":"in_progress","id":"1"}]`)
	subagentListerMu.Lock()
	saved := subagentListers
	subagentListers = []SubagentLister{func(string) []SubagentInfo {
		return []SubagentInfo{{ID: "task-a", Status: "running", Purpose: "scan repo", Active: true}}
	}}
	subagentListerMu.Unlock()
	t.Cleanup(func() { subagentListerMu.Lock(); subagentListers = saved; subagentListerMu.Unlock() })

	bigConversation(t, env, sid, 6, 400)
	if err := env.a.compactContext(context.Background(), sid); err != nil {
		t.Fatal(err)
	}
	all := env.msgs.all(sid)
	last := all[len(all)-1]
	if !last.IsSystemUpdate() {
		t.Fatal("a system update must follow the boundary")
	}
	for _, want := range []string{"ship the feature", "write tests", "task-a"} {
		if !strings.Contains(last.Content().Text, want) {
			t.Errorf("post-compaction update missing %q:\n%s", want, last.Content().Text)
		}
	}
}

func umID(id string, role message.MessageRole, text string) message.Message {
	m := um(role, text)
	m.ID = id
	return m
}

func TestCheckpointTailMarkerIsStrict(t *testing.T) {
	marker := history.TailMarker("t1")
	cp := umID("cp", message.Assistant, "Context checkpoint.\n\n"+marker)
	if id, stripped := checkpointTail(cp); id != "t1" || strings.Contains(stripped, "pando:") {
		t.Fatalf("id=%q stripped=%q", id, stripped)
	}
	// Quoted by the user, or mid-text in an assistant message: not a checkpoint.
	for _, m := range []message.Message{
		umID("u", message.User, "see "+marker),
		umID("u2", message.User, "x\n"+marker),
		umID("a", message.Assistant, "I quote "+marker+" and keep talking"),
		umID("a2", message.Assistant, marker+"\nand then more"),
	} {
		if hasTailMarker(m) {
			t.Fatalf("message %s parsed as checkpoint", m.ID)
		}
	}
	msgs := []message.Message{
		umID("u0", message.User, "start"),
		umID("a", message.Assistant, "I quote "+marker+" and keep talking"),
		umID("u1", message.User, "quote: "+marker),
		umID("cp", message.Assistant, "Context checkpoint.\n"+history.TailMarker("u0")),
	}
	active, ok := activeMessages(msgs, "cp")
	if !ok || len(active) != 4 {
		t.Fatalf("non-checkpoint messages containing the marker were dropped: %d", len(active))
	}
}

func TestActiveMessagesMissingTailKeepsLatestUserMessage(t *testing.T) {
	msgs := []message.Message{
		umID("u0", message.User, "old request"),
		umID("a0", message.Assistant, "old answer"),
		umID("cp1", message.Assistant, "Context checkpoint one.\n"+history.TailMarker("u0")),
		umID("u1", message.User, "latest request"),
		umID("a1", message.Assistant, "working"),
		umID("cp2", message.Assistant, "Context checkpoint two.\n"+history.TailMarker("deleted")),
		umID("u2", message.User, "after boundary"),
	}
	active, ok := activeMessages(msgs, "cp2")
	if !ok {
		t.Fatal("boundary not found")
	}
	var got []string
	for _, m := range active {
		got = append(got, m.ID)
	}
	want := "cp2,cp1,u1,a1,u2"
	if strings.Join(got, ",") != want {
		t.Fatalf("active=%v want %s", got, want)
	}
	if strings.Contains(active[1].Content().Text, "pando:") {
		t.Fatal("previous checkpoint marker leaked")
	}
	// No previous checkpoint: everything before the boundary is kept.
	active, _ = activeMessages([]message.Message{
		umID("u", message.User, "q"),
		umID("cp", message.Assistant, "cp\n"+history.TailMarker("gone")),
	}, "cp")
	if len(active) != 2 || active[1].ID != "u" {
		t.Fatalf("fallback without previous checkpoint: %v", active)
	}
	// Tail listed after the boundary is "not before": same fallback.
	active, _ = activeMessages([]message.Message{
		umID("u", message.User, "q"),
		umID("cp", message.Assistant, "cp\n"+history.TailMarker("later")),
		umID("later", message.User, "r"),
	}, "cp")
	if len(active) != 3 || active[1].ID != "u" {
		t.Fatalf("tail after boundary: %v", active)
	}
}

func TestActiveMessagesSameSecondOrderFollowsInputOrder(t *testing.T) {
	// Messages sharing created_at keep list order (the DB sorts by rowid too).
	msgs := make([]message.Message, 0, 4)
	for _, id := range []string{"u0", "u1", "cp", "u2"} {
		m := umID(id, message.User, id)
		m.CreatedAt = 100
		msgs = append(msgs, m)
	}
	msgs[2].Role = message.Assistant
	msgs[2] = withText(msgs[2], "cp\n"+history.TailMarker("u1"))
	active, _ := activeMessages(msgs, "cp")
	var ids []string
	for _, m := range active {
		ids = append(ids, m.ID)
	}
	if strings.Join(ids, ",") != "cp,u1,u2" {
		t.Fatalf("active=%v", ids)
	}
}

func TestAnchorIndexNormalisesErrorsAndCarriesOverWithoutRescan(t *testing.T) {
	first := buildAnchorIndex([]message.Message{
		umID("m1", message.Assistant, "- > error: disk full at /tmp/a/b.go\n  * panic: boom"),
	})
	if strings.Contains(first, "- - ") || strings.Contains(first, "> error") || !strings.Contains(first, "  - error: disk full") {
		t.Fatalf("error anchors not normalised:\n%s", first)
	}
	cp := umID("cp", message.Assistant, "Context checkpoint.\n\n"+first+"\n\n---\nfooter")
	second := buildAnchorIndex([]message.Message{cp, umID("m2", message.User, "now error: new failure in /x/y/z.go")})
	if strings.Count(second, "error: disk full") != 1 || strings.Contains(second, "- error: disk full") && strings.Contains(second, "  - - ") {
		t.Fatalf("duplicated or prefixed anchors:\n%s", second)
	}
	third := buildAnchorIndex([]message.Message{umID("cp2", message.Assistant, "Context checkpoint.\n\n"+second), umID("m3", message.User, "nothing new")})
	if strings.Count(third, "error: disk full") != 1 || strings.Count(third, "panic: boom") != 1 || !strings.Contains(third, "/tmp/a/b.go") || !strings.Contains(third, "/x/y/z.go") {
		t.Fatalf("anchors lost or duplicated across compactions:\n%s", third)
	}
	if strings.Contains(third, "Exact identifiers from the compacted messages, most recent first. ") {
		t.Fatalf("intro leaked into anchors:\n%s", third)
	}
}
