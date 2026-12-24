package agent

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sync/atomic"
	"time"

	"github.com/digiogithub/pando/internal/db"
	"github.com/digiogithub/pando/internal/logging"
)

// Persistence of the session-stable system prompt
//
// The frozen state of system_prompt_freeze.go, memory_block.go and the notice
// baselines of system_updates.go is mirrored to the database, so the first turn
// after a process restart serves the same system prompt bytes as the turn
// before it and the provider prompt cache (Anthropic cache_control, OpenAI
// prefix cache) stays warm:
//
//   - session_frozen_prompts: one prompt per (session, agent) with its build
//     key. A different key (model, provider, agent, tools, persona, Pando
//     version) rebuilds and overwrites the row, the same rule the in-memory
//     cache applies.
//   - session_prompt_state: the start persona/policies the prompt was built
//     from, the frozen <memories> block and the baseline the <system-update>
//     notices are computed against (modes and instruction files the model
//     already knows about), so notices delivered before the restart are not
//     re-sent and changes made around the restart are still announced.
//
// The memory cache is the source of truth while the process runs; the database
// is read only on a memory miss. Every store error is logged and ignored: the
// worst case is the pre-persistence behaviour (one rebuild, one cache miss).
// Rows go away with their session (ON DELETE CASCADE).

// FrozenPromptStore persists the frozen system prompt state. *db.Queries
// implements it.
type FrozenPromptStore interface {
	GetSessionFrozenPrompt(ctx context.Context, sessionID, agentName string) (db.SessionFrozenPrompt, error)
	UpsertSessionFrozenPrompt(ctx context.Context, arg db.UpsertSessionFrozenPromptParams) error
	DeleteSessionFrozenPrompts(ctx context.Context, sessionID string) error
	GetSessionPromptState(ctx context.Context, sessionID string) (db.SessionPromptState, error)
	SetSessionPromptStartInputs(ctx context.Context, sessionID string, v sql.NullString) error
	SetSessionMemoryBlock(ctx context.Context, sessionID string, v sql.NullString) error
	SetSessionUpdateBaseline(ctx context.Context, sessionID string, v sql.NullString) error
}

var frozenPromptStore atomic.Pointer[FrozenPromptStore]

// SetFrozenPromptStore wires the persistence of frozen system prompts. Passing
// nil keeps the state in memory only.
func SetFrozenPromptStore(s FrozenPromptStore) {
	if s == nil {
		frozenPromptStore.Store(nil)
		return
	}
	frozenPromptStore.Store(&s)
}

func currentFrozenPromptStore() FrozenPromptStore {
	if p := frozenPromptStore.Load(); p != nil {
		return *p
	}
	return nil
}

// promptStoreTimeout bounds one store call; it runs on the request path.
const promptStoreTimeout = 5 * time.Second

func withPromptStore(ctx context.Context, op string, sessionID string, fn func(context.Context, FrozenPromptStore) error) bool {
	s := currentFrozenPromptStore()
	if s == nil || sessionID == "" {
		return false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), promptStoreTimeout)
	defer cancel()
	if err := fn(ctx, s); err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			logging.Debug("frozen prompt store", "op", op, "sessionID", sessionID, "error", err)
		}
		return false
	}
	return true
}

func loadPromptState(ctx context.Context, sessionID string) (db.SessionPromptState, bool) {
	var st db.SessionPromptState
	ok := withPromptStore(ctx, "get-state", sessionID, func(ctx context.Context, s FrozenPromptStore) error {
		var err error
		st, err = s.GetSessionPromptState(ctx, sessionID)
		return err
	})
	return st, ok
}

// persistedStart is the JSON form of sessionPromptStart.
type persistedStart struct {
	Persona     string   `json:"persona"`
	Policies    []string `json:"policies"`
	OverrideSig string   `json:"override_sig"`
}

func loadStartInputs(ctx context.Context, sessionID string) (sessionPromptStart, bool) {
	st, ok := loadPromptState(ctx, sessionID)
	if !ok || !st.StartInputs.Valid {
		return sessionPromptStart{}, false
	}
	var p persistedStart
	if err := json.Unmarshal([]byte(st.StartInputs.String), &p); err != nil {
		return sessionPromptStart{}, false
	}
	return sessionPromptStart{persona: p.Persona, policies: p.Policies, overrideSig: p.OverrideSig}, true
}

func saveStartInputs(ctx context.Context, sessionID string, st sessionPromptStart) {
	data, err := json.Marshal(persistedStart{Persona: st.persona, Policies: st.policies, OverrideSig: st.overrideSig})
	if err != nil {
		return
	}
	withPromptStore(ctx, "set-start", sessionID, func(ctx context.Context, s FrozenPromptStore) error {
		return s.SetSessionPromptStartInputs(ctx, sessionID, sql.NullString{String: string(data), Valid: true})
	})
}

func loadFrozenPrompt(ctx context.Context, sessionID, agentName, key string) (string, bool) {
	var row db.SessionFrozenPrompt
	ok := withPromptStore(ctx, "get-prompt", sessionID, func(ctx context.Context, s FrozenPromptStore) error {
		var err error
		row, err = s.GetSessionFrozenPrompt(ctx, sessionID, agentName)
		return err
	})
	if !ok || row.BuildKey != key {
		return "", false
	}
	return row.Prompt, true
}

func saveFrozenPrompt(ctx context.Context, sessionID, agentName, key, prompt string) {
	withPromptStore(ctx, "set-prompt", sessionID, func(ctx context.Context, s FrozenPromptStore) error {
		return s.UpsertSessionFrozenPrompt(ctx, db.UpsertSessionFrozenPromptParams{
			SessionID: sessionID, AgentName: agentName, BuildKey: key, Prompt: prompt,
		})
	})
}

// clearPersistedSystemPrompt drops the persisted prompts and start inputs.
func clearPersistedSystemPrompt(sessionID string) {
	withPromptStore(context.Background(), "clear-prompt", sessionID, func(ctx context.Context, s FrozenPromptStore) error {
		if err := s.DeleteSessionFrozenPrompts(ctx, sessionID); err != nil {
			return err
		}
		return s.SetSessionPromptStartInputs(ctx, sessionID, sql.NullString{})
	})
}

func loadMemoryBlock(ctx context.Context, sessionID string) (string, bool) {
	st, ok := loadPromptState(ctx, sessionID)
	if !ok || !st.MemoryBlock.Valid {
		return "", false
	}
	return st.MemoryBlock.String, true
}

func saveMemoryBlock(ctx context.Context, sessionID, block string) {
	withPromptStore(ctx, "set-memory", sessionID, func(ctx context.Context, s FrozenPromptStore) error {
		return s.SetSessionMemoryBlock(ctx, sessionID, sql.NullString{String: block, Valid: true})
	})
}

func clearPersistedMemoryBlock(sessionID string) {
	withPromptStore(context.Background(), "clear-memory", sessionID, func(ctx context.Context, s FrozenPromptStore) error {
		return s.SetSessionMemoryBlock(ctx, sessionID, sql.NullString{})
	})
}

// persistedBaseline is the JSON form of the notice baselines that describe
// what the model already knows. The todo signature is not persisted: the todo
// list itself lives in memory, so after a restart it is re-seeded from the
// current list instead of reporting a spurious "cleared".
type persistedBaseline struct {
	Modes map[string]string `json:"modes"`
	Files map[string]string `json:"files"` // nil: instruction files not seeded yet
}

func loadUpdateBaseline(ctx context.Context, sessionID string) *persistedBaseline {
	st, ok := loadPromptState(ctx, sessionID)
	if !ok || !st.UpdateBaseline.Valid {
		return nil
	}
	var b persistedBaseline
	if err := json.Unmarshal([]byte(st.UpdateBaseline.String), &b); err != nil {
		return nil
	}
	return &b
}

func saveUpdateBaseline(ctx context.Context, sessionID, data string) bool {
	return withPromptStore(ctx, "set-baseline", sessionID, func(ctx context.Context, s FrozenPromptStore) error {
		return s.SetSessionUpdateBaseline(ctx, sessionID, sql.NullString{String: data, Valid: true})
	})
}
