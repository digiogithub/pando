package agent

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/llm/provider"
	"github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/message"
	"github.com/digiogithub/pando/internal/session"
)

func finishOnly(reason message.FinishReason, text, details string) []provider.ProviderEvent {
	return []provider.ProviderEvent{{Type: provider.EventComplete, Response: &provider.ProviderResponse{
		Content: text, FinishReason: reason, StopDetails: details,
	}}}
}

func TestRefusalEndsRunWithVisibleMessage(t *testing.T) {
	env, prov, sid := guardEnv(t, "s-refusal", nil)
	prov.respond = func(int, []message.Message) []provider.ProviderEvent {
		return finishOnly(message.FinishReasonRefusal, "", "bio: declined")
	}
	events := env.run(sid, "go")
	if got := prov.callCount(); got != 1 {
		t.Fatalf("calls = %d, want 1", got)
	}
	joined := strings.Join(notices(events), "\n")
	if !strings.Contains(joined, "declined this request") || !strings.Contains(joined, "bio: declined") {
		t.Fatalf("refusal must be surfaced with its details, got %q", joined)
	}
}

func TestEmptyReplyAfterToolsAskedOnce(t *testing.T) {
	env, prov, sid := guardEnv(t, "s-empty-once", nil)
	prov.respond = func(call int, _ []message.Message) []provider.ProviderEvent {
		if call == 0 {
			return distinctToolReply(call)
		}
		return finishOnly(message.FinishReasonEndTurn, "", "") // always empty
	}
	env.run(sid, "go")
	if got := prov.callCount(); got != 3 {
		t.Fatalf("calls = %d, want 3 (tool, empty, one nudged retry that is also empty)", got)
	}
	if !historyHasUpdate(prov.history(2), "Your last reply was empty") {
		t.Fatal("the nudge must reach the third request as a system update")
	}
}

func TestEmptyReplyNudgeRecovers(t *testing.T) {
	env, prov, sid := guardEnv(t, "s-empty-recover", nil)
	prov.respond = func(call int, _ []message.Message) []provider.ProviderEvent {
		switch call {
		case 0:
			return distinctToolReply(call)
		case 1:
			return finishOnly(message.FinishReasonEndTurn, "", "")
		}
		return textReply("final answer")
	}
	final := finalEvent(env.run(sid, "go"))
	if got := prov.callCount(); got != 3 {
		t.Fatalf("calls = %d, want 3", got)
	}
	if final.Message.Content().Text != "final answer" {
		t.Fatalf("final = %q", final.Message.Content().Text)
	}
}

func TestEmptyReplyWithoutToolsIsNotNudged(t *testing.T) {
	env, prov, sid := guardEnv(t, "s-empty-notools", nil)
	prov.respond = func(int, []message.Message) []provider.ProviderEvent {
		return finishOnly(message.FinishReasonEndTurn, "", "")
	}
	env.run(sid, "go")
	if got := prov.callCount(); got != 1 {
		t.Fatalf("calls = %d, want 1", got)
	}
}

func TestPauseTurnResendsAndContinues(t *testing.T) {
	env, prov, sid := guardEnv(t, "s-pause", nil)
	prov.respond = func(call int, _ []message.Message) []provider.ProviderEvent {
		if call == 0 {
			return finishOnly(message.FinishReasonPauseTurn, "", "")
		}
		return textReply("done")
	}
	final := finalEvent(env.run(sid, "go"))
	if got := prov.callCount(); got != 2 {
		t.Fatalf("calls = %d, want 2", got)
	}
	if final.Message.Content().Text != "done" {
		t.Fatalf("final = %q", final.Message.Content().Text)
	}
}

func TestContextExceededWithoutSummarizerStopsWithNotice(t *testing.T) {
	env, prov, sid := guardEnv(t, "s-ctx-exceeded", nil)
	prov.respond = func(int, []message.Message) []provider.ProviderEvent {
		return finishOnly(message.FinishReasonContextExceeded, "partial", "")
	}
	events := env.run(sid, "go")
	if got := prov.callCount(); got != 1 {
		t.Fatalf("calls = %d, want 1", got)
	}
	if !strings.Contains(strings.Join(notices(events), "\n"), "context window is exhausted") {
		t.Fatalf("expected an exhausted-context notice, got %v", notices(events))
	}
}

// ---- compaction before trimming (D4) ----

// persistSessions is a session.Service stub that keeps saved sessions.
type persistSessions struct {
	*resumeStubSessions
	mu   sync.Mutex
	sess map[string]session.Session
}

func newPersistSessions() *persistSessions {
	return &persistSessions{resumeStubSessions: newResumeStubSessions(), sess: map[string]session.Session{}}
}

func (s *persistSessions) Get(_ context.Context, id string) (session.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if v, ok := s.sess[id]; ok {
		return v, nil
	}
	return session.Session{ID: id}, nil
}

func (s *persistSessions) Save(_ context.Context, v session.Session) (session.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sess[v.ID] = v
	return v, nil
}

// summaryProvider answers SendMessages with a fixed summary.
type summaryProvider struct {
	*scriptedProvider
	summary string
}

func (p *summaryProvider) SendMessages(context.Context, []message.Message, []tools.BaseTool) (*provider.ProviderResponse, error) {
	return &provider.ProviderResponse{Content: p.summary}, nil
}

func seedLongHistory(t *testing.T, env *autoEnv, sid string, n, chars int) []message.Message {
	t.Helper()
	ctx := context.Background()
	for i := 0; i < n; i++ {
		role := message.User
		if i%2 == 1 {
			role = message.Assistant
		}
		_, err := env.msgs.Create(ctx, sid, message.CreateMessageParams{
			Role: role, Parts: []message.ContentPart{message.TextContent{Text: strings.Repeat("x", chars)}},
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return env.msgs.all(sid)
}

// A history larger than the (smaller) window of a switched-to model is
// compacted before send; it is not silently front-trimmed.
func TestEnsureHistoryFitsCompactsBeforeTrimming(t *testing.T) {
	env, _, sid := guardEnv(t, "s-fit-compact", nil)
	sessions := newPersistSessions()
	env.a.sessions = sessions
	env.a.summarizeProvider = &summaryProvider{scriptedProvider: env.provs[autoTask], summary: "SUMMARY OF EVERYTHING"}

	hist := seedLongHistory(t, env, sid, 8, 4000) // ~8k tokens of history
	small := &scriptedProvider{model: models.Model{ID: "small", ContextWindow: 6_000, DefaultMaxTokens: 1000}}

	ch := make(chan AgentEvent, 32)
	got, err := env.a.ensureHistoryFitsBeforeSend(context.Background(), sid, hist, small, ch)
	if err != nil {
		t.Fatalf("ensureHistoryFitsBeforeSend: %v", err)
	}
	sum := sessions.sess[sid].SummaryMessageID
	if sum == "" {
		t.Fatal("compaction must run (a summary boundary was expected)")
	}
	if got[0].ID != sum || !strings.Contains(got[0].Content().Text, "SUMMARY OF EVERYTHING") {
		t.Fatalf("history must restart from the summary, first message = %q", got[0].Content().Text)
	}
}

func TestEnsureHistoryFitsLeavesFittingHistoryUntouched(t *testing.T) {
	env, _, sid := guardEnv(t, "s-fit-ok", nil)
	hist := seedLongHistory(t, env, sid, 6, 400)
	big := &scriptedProvider{model: models.Model{ID: "big", ContextWindow: 200_000, DefaultMaxTokens: 1000}}
	got, err := env.a.ensureHistoryFitsBeforeSend(context.Background(), sid, hist, big, make(chan AgentEvent, 8))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(hist) {
		t.Fatalf("history must not be edited when it fits: %d -> %d", len(hist), len(got))
	}
}

// When compaction fails, front-trimming is the fallback and is reachable.
func TestEnsureHistoryFitsFallsBackToTrimWhenCompactionFails(t *testing.T) {
	env, _, sid := guardEnv(t, "s-fit-fallback", nil)
	env.a.summarizeProvider = nil
	env.a.summarizeFallbackProvider = nil
	hist := seedLongHistory(t, env, sid, 8, 4000)
	small := &scriptedProvider{model: models.Model{ID: "small2", ContextWindow: 6_000, DefaultMaxTokens: 1000}}
	got, err := env.a.ensureHistoryFitsBeforeSend(context.Background(), sid, hist, small, make(chan AgentEvent, 32))
	if err != nil {
		t.Fatalf("expected trimmed fallback, got error %v", err)
	}
	if len(got) >= len(hist) || len(got) == 0 {
		t.Fatalf("expected a trimmed, non-empty history: %d -> %d", len(hist), len(got))
	}
}
