package agent

import (
	"context"
	"testing"

	"github.com/digiogithub/pando/internal/llm/provider"
)

func TestCompactionGuardNilIsPermissive(t *testing.T) {
	var g *compactionGuard
	if !g.allow(10, 1, 1) {
		t.Fatal("nil guard must allow")
	}
	g.record(1, 1, 1, 1, 1) // must not panic
	if compactionGuardFrom(context.Background()) != nil {
		t.Fatal("no guard in a bare context")
	}
}

// Fixed overhead (~14k) near the 18.7k trigger: the summary cannot get below it,
// so compaction must stop for the run after the first attempt.
func TestCompactionGuardStopsWhenOverheadDominates(t *testing.T) {
	g := &compactionGuard{}
	const trigger = 18700
	if !g.allow(30, 19000, trigger) {
		t.Fatal("first compaction must be allowed")
	}
	// history estimate 5000 of 19000 real => 14000 overhead; after: 3000 -> 17000
	g.record(19000, 5000, 3000, trigger, 5)
	if !g.disabled {
		t.Fatal("compaction that ends near the trigger must disable further compaction")
	}
	if g.allow(100, 40000, trigger) {
		t.Fatal("disabled guard must refuse even with lots of growth")
	}
}

func TestCompactionGuardRequiresProgressBetweenCompactions(t *testing.T) {
	g := &compactionGuard{}
	const trigger = 80000
	g.record(90000, 85000, 6000, trigger, 4) // post ~11000, healthy
	if g.disabled {
		t.Fatal("effective compaction must not disable the guard")
	}
	if g.allow(5, 90000, trigger) {
		t.Fatal("too few new messages")
	}
	if g.allow(20, 12000, trigger) {
		t.Fatal("not enough token growth since the boundary")
	}
	if !g.allow(20, 90000, trigger) {
		t.Fatal("enough messages and growth must allow")
	}
}

func TestCompactionGuardNoShrinkDisables(t *testing.T) {
	g := &compactionGuard{}
	g.record(50000, 50000, 60000, 80000, 10)
	if !g.disabled {
		t.Fatal("a compaction that did not shrink the context must disable the guard")
	}
}

func TestSessionTokensFromUsage(t *testing.T) {
	p, c := sessionTokensFromUsage(provider.TokenUsage{InputTokens: 500, CacheCreationTokens: 100, CacheReadTokens: 13000, OutputTokens: 70})
	if p != 13600 || c != 70 {
		t.Fatalf("prompt=%d completion=%d", p, c)
	}
}

func TestEmitAutoSummarizeDone(t *testing.T) {
	env, _, _ := guardEnv(t, "s-emit", nil)
	ch := make(chan AgentEvent, 1)
	env.a.emitAutoSummarizeDone("s-emit", ch)
	ev := <-ch
	if ev.Type != AgentEventTypeSummarize || !ev.Done || ev.SessionID != "s-emit" {
		t.Fatalf("event = %+v", ev)
	}
	env.a.emitAutoSummarizeDone("s-emit", nil) // nil channel is fine
}

func TestShouldCompactUsesLastRequestContext(t *testing.T) {
	env, _, sid := guardEnv(t, "s-should", nil)
	at := env.a.autoCompactAt()
	if at <= 0 {
		t.Skip("auto compaction not enabled in this env")
	}
	sess, _ := env.a.sessions.Get(context.Background(), sid)
	p, c := sessionTokensFromUsage(provider.TokenUsage{InputTokens: 10, CacheReadTokens: at, OutputTokens: 50})
	sess.PromptTokens, sess.CompletionTokens = p, c
	if !env.a.shouldCompact(sess) {
		t.Fatal("cached input counts toward the context")
	}
	p, c = sessionTokensFromUsage(provider.TokenUsage{InputTokens: 10, CacheReadTokens: at / 2, OutputTokens: 50})
	sess.PromptTokens, sess.CompletionTokens = p, c
	if env.a.shouldCompact(sess) {
		t.Fatal("below the trigger must not compact")
	}
}
