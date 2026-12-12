package agent

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/llm/prompt"
	"github.com/digiogithub/pando/internal/llm/provider"
	"github.com/digiogithub/pando/internal/message"
	"github.com/digiogithub/pando/internal/session"
)

type voiceEnricher struct{ calls int }

func (e *voiceEnricher) EnrichContext(context.Context, string) string {
	e.calls++
	return "ENRICHED"
}

type voiceMemory struct{ calls int }

func (m *voiceMemory) BuildMemoryBlock(context.Context, string) string {
	m.calls++
	return "<memories>x</memories>"
}

func (e *autoEnv) runVoice(sessionID string, model models.ModelID) []AgentEvent {
	e.t.Helper()
	ctx := WithVoiceProfile(context.Background(), sessionID, model)
	ch, err := e.a.Run(ctx, sessionID, "hello there")
	if err != nil {
		e.t.Fatalf("Run: %v", err)
	}
	return drainAutoEvents(e.t, ch)
}

func TestVoiceRunSkipsRouterAndEnricherAndRestoresModel(t *testing.T) {
	env := newAutoEnv(t)
	sid := env.session("voice-skip", autoCoder)
	env.decide("implementation", 0.93)
	enricher := &voiceEnricher{}
	prev := globalContextEnricher
	globalContextEnricher = enricher
	t.Cleanup(func() { globalContextEnricher = prev })

	if final := finalEvent(env.runVoice(sid, autoPlan)); final.Type != AgentEventTypeResponse {
		t.Fatalf("final event = %+v", final)
	}
	if got := env.routerCalls(); got != 0 {
		t.Fatalf("router requests = %d, want 0", got)
	}
	if enricher.calls != 0 {
		t.Fatalf("enricher calls = %d, want 0", enricher.calls)
	}
	if got := env.provs[autoPlan].callCount(); got != 1 {
		t.Fatalf("voice model calls = %d, want 1", got)
	}
	for _, m := range env.provs[autoPlan].history(0) {
		for _, part := range m.Parts {
			if _, ok := part.(message.ReasoningContent); ok {
				t.Fatal("reasoning of the previous model must not be replayed")
			}
		}
	}
	if got := SessionModelOverrideID(sid); got != "" {
		t.Fatalf("override after the turn = %q, want cleared", got)
	}
	if !SessionAutoMode(sid) {
		t.Fatal("a voice run must not switch Auto mode off")
	}

	// The next normal turn is routed and enriched again.
	env.run(sid, "implement it")
	if env.routerCalls() != 1 || enricher.calls != 1 {
		t.Fatalf("normal turn: router=%d enricher=%d, want 1 and 1", env.routerCalls(), enricher.calls)
	}
}

func TestVoiceRunFallsBackToSessionModel(t *testing.T) {
	for name, model := range map[string]models.ModelID{"none": "", "unknown": "no-such-model"} {
		t.Run(name, func(t *testing.T) {
			env := newAutoEnv(t)
			sid := env.session("voice-fallback-"+name, autoCoder)
			env.runVoice(sid, model)
			if got := env.provs[autoCoder].callCount(); got != 1 {
				t.Fatalf("session model calls = %d, want 1", got)
			}
		})
	}
}

func TestVoiceProfileIsBoundToItsSession(t *testing.T) {
	ctx := WithVoiceProfile(context.Background(), "parent", "")
	if !isVoiceRun(ctx, "parent") || isVoiceRun(ctx, "child") || isVoiceRun(context.Background(), "parent") {
		t.Fatal("the voice flag must only match its own session")
	}
}

func TestVoiceRunSkipsMemoriesWithoutFreezingThem(t *testing.T) {
	const sid = "voice-memories"
	mem := &voiceMemory{}
	prev := globalMemoryInjector
	globalMemoryInjector = mem
	t.Cleanup(func() {
		globalMemoryInjector = prev
		invalidateSessionMemoryBlock(sid)
	})
	ctx := context.WithValue(context.Background(), prompt.SessionIDKey, sid)
	voice := WithVoiceProfile(ctx, sid, "")

	if got := sessionMemoryBlock(voice); got != "" || mem.calls != 0 {
		t.Fatalf("voice block = %q after %d searches, want none", got, mem.calls)
	}
	if got := sessionMemoryBlock(ctx); !strings.Contains(got, "memories") {
		t.Fatalf("normal block = %q", got)
	}
	// Once frozen it is free, and keeping it preserves the prompt prefix.
	if got := sessionMemoryBlock(voice); !strings.Contains(got, "memories") || mem.calls != 1 {
		t.Fatalf("frozen block = %q after %d searches", got, mem.calls)
	}
}

// gatedSnapshots blocks the baseline until released and records the order.
type gatedSnapshots struct {
	release chan struct{}
	mu      sync.Mutex
	kinds   []string
}

func (g *gatedSnapshots) CreateSessionSnapshot(_ context.Context, _, kind, _ string) error {
	if kind == "start" {
		<-g.release
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.kinds = append(g.kinds, kind)
	return nil
}

func (g *gatedSnapshots) recorded() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.kinds...)
}

func TestVoiceRunCallsModelBeforeBaselineButToolsWait(t *testing.T) {
	env := newAutoEnv(t)
	sid := env.session("voice-baseline", autoCoder)
	snaps := &gatedSnapshots{release: make(chan struct{})}
	session.SetSnapshotCreator(snaps)
	t.Cleanup(func() { session.SetSnapshotCreator(nil) })

	started := make(chan struct{}, 4)
	env.provs[autoPlan].started = started
	env.provs[autoPlan].respond = func(call int, _ []message.Message) []provider.ProviderEvent {
		if call == 0 {
			return toolReply("call-a", "echo")
		}
		return textReply("done")
	}

	ch, err := env.a.Run(WithVoiceProfile(context.Background(), sid, autoPlan), sid, "hi")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		close(snaps.release)
		t.Fatal("the provider was not called while the baseline was pending")
	}
	time.Sleep(50 * time.Millisecond)
	if got := env.tool.runs(); got != 0 {
		t.Errorf("tool ran %d times before the baseline was recorded", got)
	}
	close(snaps.release)
	drainAutoEvents(t, ch)
	if got := env.tool.runs(); got != 1 {
		t.Fatalf("tool runs = %d, want 1", got)
	}

	deadline := time.Now().Add(5 * time.Second)
	for len(snaps.recorded()) < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := strings.Join(snaps.recorded(), ","); got != "start,delta" {
		t.Fatalf("snapshots = %s, want start,delta", got)
	}
}

func TestVoiceRunKeepsSystemPrompt(t *testing.T) {
	env := newAutoEnv(t)
	ctx := WithVoiceProfile(context.Background(), "voice-tools", "")
	if isCleanModeContext(ctx) {
		t.Fatal("voice must not be clean mode")
	}
	sys := buildSystemMessage(context.WithValue(ctx, prompt.SessionIDKey, "voice-tools"),
		config.AgentCoder, models.ProviderMock, "mock", env.a.tools, nil, nil, "")
	if strings.TrimSpace(sys) == "" {
		t.Fatal("a voice run must keep the system prompt")
	}
}
