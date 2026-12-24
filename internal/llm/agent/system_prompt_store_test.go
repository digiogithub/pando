package agent

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/digiogithub/pando/internal/caveman"
	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/db"
	"github.com/digiogithub/pando/internal/llm/models"
)

// installFrozenPromptDB wires a fresh database as the frozen prompt store and
// creates the session rows the store's foreign keys need.
func installFrozenPromptDB(t *testing.T, sessionIDs ...string) *db.Queries {
	t.Helper()
	conn, err := db.Open(filepath.Join(t.TempDir(), "pando.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(conn) })
	q := db.New(conn)
	for _, id := range sessionIDs {
		if _, err := q.CreateSession(context.Background(), db.CreateSessionParams{ID: id, Title: id}); err != nil {
			t.Fatal(err)
		}
	}
	prev := currentFrozenPromptStore()
	SetFrozenPromptStore(q)
	t.Cleanup(func() { SetFrozenPromptStore(prev) })
	return q
}

// simulateRestart drops every in-process piece of frozen state of a session,
// as a new process would start with: only the database survives.
func simulateRestart(sessionID string) {
	frozenPrompts.Lock()
	frozenPrompts.start = make(map[string]sessionPromptStart)
	frozenPrompts.prompts = make(map[string]map[string]string)
	frozenPrompts.stored = make(map[string]string)
	frozenPrompts.Unlock()
	frozenMemoryBlocks.Lock()
	frozenMemoryBlocks.bySession = make(map[string]string)
	frozenMemoryBlocks.Unlock()
	sysUpdates.forget(sessionID)
}

// TestFrozenSystemPromptSurvivesRestart: after a restart the session's first
// turn serves the same bytes (same memory block, AGENTS.md as of the session
// start), changes made around the restart arrive as notices, and notices
// already delivered before the restart are not sent again.
func TestFrozenSystemPromptSurvivesRestart(t *testing.T) {
	e := newFreezeEnv(t, "persist-s1")
	installFrozenPromptDB(t, e.sid)
	t.Cleanup(func() { cavemanModes.Delete(e.sid) })

	sys1, _ := e.turn("hello", "")
	SetCavemanMode(e.sid, caveman.ModeFull)
	if _, n := e.turn("next", ""); !strings.Contains(joined(n), "Now active: caveman (full)") {
		t.Fatalf("mode switch must be announced, got %q", n)
	}

	// Restart; AGENTS.md is edited while the process is down.
	simulateRestart(e.sid)
	if err := os.WriteFile(filepath.Join(e.wd, "AGENTS.md"), []byte("AGENTS-V2 rules"), 0o644); err != nil {
		t.Fatal(err)
	}
	sys2, n2 := e.turn("after restart", "")
	if sys2 != sys1 {
		t.Fatalf("system prompt changed across restart:\n--- before\n%s\n--- after\n%s", sys1, sys2)
	}
	if !strings.HasSuffix(sys2, "<memories>build 1</memories>") {
		t.Fatalf("the frozen memory block must be reused, not rebuilt: %q", sys2[max(0, len(sys2)-60):])
	}
	if strings.Contains(joined(n2), "caveman") {
		t.Fatalf("a notice delivered before the restart was sent again: %q", n2)
	}
	if !strings.Contains(joined(n2), "AGENTS-V2 rules") {
		t.Fatalf("an AGENTS.md edit made during the restart must be announced against the persisted baseline, got %q", n2)
	}

	// A second restart with no changes: same bytes, no notices.
	simulateRestart(e.sid)
	sys3, n3 := e.turn("again", "")
	if sys3 != sys1 || len(n3) != 0 {
		t.Fatalf("second restart: prompt equal=%v, notices=%q", sys3 == sys1, n3)
	}
}

// TestFrozenSystemPromptModelChangeRebuildsAndOverwrites: a model switch
// builds a new prompt (same frozen memory block), the stored row follows it,
// and a restart serves the new model's bytes.
func TestFrozenSystemPromptModelChangeRebuildsAndOverwrites(t *testing.T) {
	installCountingMemoryInjector(t)
	prevCfg := config.Get()
	config.SetForTests(&config.Config{WorkingDir: t.TempDir()})
	t.Cleanup(func() { config.SetForTests(prevCfg) })
	const sid = "persist-s2"
	q := installFrozenPromptDB(t, sid)
	t.Cleanup(func() { simulateRestart(sid) })
	ctx := sessionPromptCtx(sid, "q")

	build := func(p models.ModelProvider, model string) string {
		return buildSystemMessage(ctx, config.AgentCoder, p, model, nil, nil, nil, "")
	}
	a := build(models.ProviderAnthropic, "claude-sonnet-4-6")
	row, err := q.GetSessionFrozenPrompt(ctx, sid, string(config.AgentCoder))
	if err != nil || row.Prompt != a {
		t.Fatalf("first build not persisted: %v", err)
	}

	b := build(models.ProviderOpenAI, "gpt-5.4")
	if a == b {
		t.Fatal("a model switch must select its own prompt")
	}
	row2, _ := q.GetSessionFrozenPrompt(ctx, sid, string(config.AgentCoder))
	if row2.BuildKey == row.BuildKey || row2.Prompt != b {
		t.Fatal("the stored row must be overwritten by the new model's prompt")
	}
	if !strings.HasSuffix(b, "<memories>build 1</memories>") {
		t.Fatal("a model switch must reuse the frozen memory block")
	}

	simulateRestart(sid)
	if got := build(models.ProviderOpenAI, "gpt-5.4"); got != b {
		t.Fatal("after restart the current model's persisted prompt must be served")
	}

	// Switching back to a prompt still in memory also moves the stored row.
	if got := build(models.ProviderAnthropic, "claude-sonnet-4-6"); !strings.HasSuffix(got, "<memories>build 1</memories>") {
		t.Fatal("memory block must stay frozen across restart and model switches")
	}
	row3, _ := q.GetSessionFrozenPrompt(ctx, sid, string(config.AgentCoder))
	if row3.BuildKey != row.BuildKey {
		t.Fatal("the stored row must follow the model in use")
	}
}

// TestFrozenSystemPromptCompactionAndDeleteClearStore: a compaction drops the
// stored prompt, start inputs and memory block; deleting the session removes
// every row.
func TestFrozenSystemPromptCompactionAndDeleteClearStore(t *testing.T) {
	e := newFreezeEnv(t, "persist-s3")
	q := installFrozenPromptDB(t, e.sid)
	ctx := context.Background()

	e.turn("hello", "")
	st, err := q.GetSessionPromptState(ctx, e.sid)
	if err != nil || !st.StartInputs.Valid || !st.MemoryBlock.Valid || !st.UpdateBaseline.Valid {
		t.Fatalf("state after first turn = %+v (%v)", st, err)
	}

	invalidateSessionSystemPrompt(e.sid)
	invalidateSessionMemoryBlock(e.sid)
	if _, err := q.GetSessionFrozenPrompt(ctx, e.sid, string(config.AgentCoder)); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("compaction must drop the stored prompt, err = %v", err)
	}
	st, _ = q.GetSessionPromptState(ctx, e.sid)
	if st.StartInputs.Valid || st.MemoryBlock.Valid || !st.UpdateBaseline.Valid {
		t.Fatalf("compaction must clear start inputs and memory block only: %+v", st)
	}

	e.turn("after compaction", "")
	if err := q.DeleteSession(ctx, e.sid); err != nil {
		t.Fatal(err)
	}
	if _, err := q.GetSessionFrozenPrompt(ctx, e.sid, string(config.AgentCoder)); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("session delete must remove the stored prompt, err = %v", err)
	}
	if _, err := q.GetSessionPromptState(ctx, e.sid); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("session delete must remove the prompt state, err = %v", err)
	}
	// The app's delete hook still runs afterwards; it must not fail or recreate rows.
	ForgetSessionPersona(e.sid)
	if _, err := q.GetSessionPromptState(ctx, e.sid); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("delete hook recreated prompt state, err = %v", err)
	}
}
