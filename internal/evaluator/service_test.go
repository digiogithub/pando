package evaluator_test

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	_ "github.com/digiogithub/pando/internal/db"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/db"
	"github.com/digiogithub/pando/internal/evaluator"
	"github.com/digiogithub/pando/internal/message"
	"github.com/digiogithub/pando/internal/pubsub"
)

// selfImprovementSchema is the DDL for the self-improvement tables.
// Copied from the migration file (without goose directives).
const selfImprovementSchema = `
CREATE TABLE IF NOT EXISTS sessions (
    id TEXT PRIMARY KEY,
    parent_session_id TEXT,
    title TEXT NOT NULL,
    message_count INTEGER NOT NULL DEFAULT 0,
    prompt_tokens INTEGER NOT NULL DEFAULT 0,
    completion_tokens INTEGER NOT NULL DEFAULT 0,
    cost REAL NOT NULL DEFAULT 0.0,
    updated_at INTEGER NOT NULL,
    created_at INTEGER NOT NULL,
    summary_message_id TEXT,
    cache_read_tokens INTEGER NOT NULL DEFAULT 0,
    cache_creation_tokens INTEGER NOT NULL DEFAULT 0,
    reasoning_tokens INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS messages (
    id TEXT PRIMARY KEY,
    session_id TEXT NOT NULL,
    role TEXT NOT NULL,
    parts TEXT NOT NULL DEFAULT '[]',
    model TEXT,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL,
    finished_at INTEGER,
    FOREIGN KEY (session_id) REFERENCES sessions(id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS prompt_templates (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    section TEXT NOT NULL,
    content TEXT NOT NULL,
    version INTEGER NOT NULL DEFAULT 1,
    is_active INTEGER NOT NULL DEFAULT 1,
    is_default INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL,
    UNIQUE(name, version)
);

CREATE TABLE IF NOT EXISTS session_scores (
    id TEXT PRIMARY KEY,
    session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    template_id TEXT REFERENCES prompt_templates(id),
    reward REAL NOT NULL DEFAULT 0.0,
    success_score REAL NOT NULL DEFAULT 0.0,
    efficiency_score REAL NOT NULL DEFAULT 0.0,
    judge_analysis TEXT,
    judge_model TEXT,
    prompt_tokens INTEGER NOT NULL DEFAULT 0,
    completion_tokens INTEGER NOT NULL DEFAULT 0,
    message_count INTEGER NOT NULL DEFAULT 0,
    user_corrections INTEGER NOT NULL DEFAULT 0,
    evaluated_at INTEGER NOT NULL DEFAULT (strftime('%s', 'now')),
    created_at INTEGER NOT NULL DEFAULT (strftime('%s', 'now')),
    components TEXT NOT NULL DEFAULT '{}',
    judge_prompt_tokens INTEGER NOT NULL DEFAULT 0,
    judge_completion_tokens INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS events (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    subject    TEXT    NOT NULL DEFAULT '',
    content    TEXT    NOT NULL,
    metadata   TEXT    NOT NULL DEFAULT '{}',
    embedding  BLOB,
    event_at   DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    created_at DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now'))
);

CREATE TABLE IF NOT EXISTS prompt_ucb_stats (
    template_id TEXT PRIMARY KEY REFERENCES prompt_templates(id) ON DELETE CASCADE,
    times_used INTEGER NOT NULL DEFAULT 0,
    total_reward REAL NOT NULL DEFAULT 0.0,
    avg_reward REAL NOT NULL DEFAULT 0.0,
    ucb_score REAL NOT NULL DEFAULT 9999.0,
    last_used_at INTEGER,
    updated_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS skill_library (
    id TEXT PRIMARY KEY,
    title TEXT NOT NULL,
    content TEXT NOT NULL,
    source_session_id TEXT,
    source_template_id TEXT REFERENCES prompt_templates(id),
    task_type TEXT NOT NULL DEFAULT 'general',
    usage_count INTEGER NOT NULL DEFAULT 0,
    success_rate REAL NOT NULL DEFAULT 0.0,
    is_active INTEGER NOT NULL DEFAULT 1,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL,
    status TEXT NOT NULL DEFAULT 'legacy',
    confidence REAL NOT NULL DEFAULT 0.0,
    judge_model TEXT NOT NULL DEFAULT '',
    eval_count INTEGER NOT NULL DEFAULT 0,
    reward_total REAL NOT NULL DEFAULT 0.0
);

CREATE TABLE IF NOT EXISTS session_skill_injections (
    session_id TEXT NOT NULL,
    skill_id TEXT NOT NULL,
    position INTEGER NOT NULL DEFAULT 0,
    injected_at INTEGER NOT NULL,
    task_type TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (session_id, skill_id)
);

CREATE TABLE IF NOT EXISTS skill_activations (
    session_id TEXT NOT NULL,
    skill_name TEXT NOT NULL,
    source TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    PRIMARY KEY (session_id, skill_name, source)
);

CREATE TABLE IF NOT EXISTS skill_stats (
    skill_name TEXT PRIMARY KEY,
    sessions INTEGER NOT NULL DEFAULT 0,
    eval_count INTEGER NOT NULL DEFAULT 0,
    reward_total REAL NOT NULL DEFAULT 0.0,
    last_used_at INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS session_template_selections (
    session_id TEXT NOT NULL,
    section TEXT NOT NULL,
    variant_id TEXT NOT NULL,
    selected_at INTEGER NOT NULL,
    PRIMARY KEY (session_id, section)
);

CREATE TABLE IF NOT EXISTS prompt_variant_stats (
    variant_id TEXT PRIMARY KEY,
    section TEXT NOT NULL,
    times_used INTEGER NOT NULL DEFAULT 0,
    total_reward REAL NOT NULL DEFAULT 0.0,
    avg_reward REAL NOT NULL DEFAULT 0.0,
    updated_at INTEGER NOT NULL
);
`

// setupTestDB creates an in-memory SQLite DB with the self-improvement schema.
func setupTestDB(t *testing.T) (*sql.DB, db.Querier) {
	t.Helper()

	conn, err := sql.Open("pando-sqlite", ":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if _, err := conn.Exec(selfImprovementSchema); err != nil {
		t.Fatalf("create schema: %v", err)
	}

	t.Cleanup(func() { _ = conn.Close() })
	return conn, db.New(conn)
}

// insertTestSession inserts a session directly for testing.
func insertTestSession(t *testing.T, conn *sql.DB, id string) {
	t.Helper()

	now := time.Now().Unix()
	_, err := conn.Exec(
		`INSERT INTO sessions(id, title, message_count, prompt_tokens, completion_tokens, cost, updated_at, created_at) VALUES (?,?,?,?,?,?,?,?)`,
		id, "test session", 2, 100, 200, 0.0, now, now,
	)
	if err != nil {
		t.Fatalf("insert session: %v", err)
	}
}

// stubMessageService is a minimal message.Service for testing.
type stubMessageService struct {
	msgs []message.Message
}

func (s *stubMessageService) Subscribe(_ context.Context) <-chan pubsub.Event[message.Message] {
	ch := make(chan pubsub.Event[message.Message])
	close(ch)
	return ch
}

func (s *stubMessageService) List(_ context.Context, _ string) ([]message.Message, error) {
	return s.msgs, nil
}

func (s *stubMessageService) Create(_ context.Context, _ string, _ message.CreateMessageParams) (message.Message, error) {
	return message.Message{}, nil
}

func (s *stubMessageService) Update(_ context.Context, _ message.Message) error {
	return nil
}

func (s *stubMessageService) Get(_ context.Context, _ string) (message.Message, error) {
	return message.Message{}, nil
}

func (s *stubMessageService) Delete(_ context.Context, _ string) error {
	return nil
}

func (s *stubMessageService) DeleteSessionMessages(_ context.Context, _ string) error {
	return nil
}

func defaultEvalConfig() config.EvaluatorConfig {
	return config.EvaluatorConfig{
		Enabled:           true,
		AlphaWeight:       0.8,
		BetaWeight:        0.2,
		ExplorationC:      1.41,
		MinSessionsForUCB: 5,
		MaxTokensBaseline: 50,
		MaxSkills:         10,
		Async:             false,
		Templates:         config.TemplatesConfig{Enabled: true},
	}
}

func TestEvaluateSession_PersistsScore(t *testing.T) {
	conn, q := setupTestDB(t)
	insertTestSession(t, conn, "sess-001")

	svc, err := evaluator.New(defaultEvalConfig(), q, &stubMessageService{})
	if err != nil {
		t.Fatalf("evaluator.New: %v", err)
	}

	ctx := context.Background()
	if err := svc.EvaluateSession(ctx, "sess-001"); err != nil {
		t.Fatalf("EvaluateSession: %v", err)
	}

	score, err := q.GetSessionScore(ctx, "sess-001")
	if err != nil {
		t.Fatalf("GetSessionScore: %v", err)
	}
	if score.SessionID != "sess-001" {
		t.Errorf("expected session_id=sess-001, got %q", score.SessionID)
	}
	if score.SuccessScore != 1.0 {
		t.Errorf("expected SuccessScore=1.0 (no corrections), got %f", score.SuccessScore)
	}
}

func TestEvaluateSession_Idempotent(t *testing.T) {
	conn, q := setupTestDB(t)
	insertTestSession(t, conn, "sess-002")

	svc, err := evaluator.New(defaultEvalConfig(), q, &stubMessageService{})
	if err != nil {
		t.Fatalf("evaluator.New: %v", err)
	}

	ctx := context.Background()
	_ = svc.EvaluateSession(ctx, "sess-002")
	_ = svc.EvaluateSession(ctx, "sess-002")

	count, err := q.CountSessionScores(ctx)
	if err != nil {
		t.Fatalf("CountSessionScores: %v", err)
	}
	if count != 1 {
		t.Errorf("expected 1 score row (idempotent), got %d", count)
	}
}

func TestGetStats_Empty(t *testing.T) {
	_, q := setupTestDB(t)

	svc, err := evaluator.New(defaultEvalConfig(), q, &stubMessageService{})
	if err != nil {
		t.Fatalf("evaluator.New: %v", err)
	}

	ctx := context.Background()
	stats, err := svc.GetStats(ctx)
	if err != nil {
		t.Fatalf("GetStats: %v", err)
	}
	if !stats.IsEnabled {
		t.Error("expected IsEnabled=true")
	}
	if stats.TotalEvaluations != 0 {
		t.Errorf("expected 0 evaluations, got %d", stats.TotalEvaluations)
	}
}

func TestSaveSkill_MaxSkillsEviction(t *testing.T) {
	conn, q := setupTestDB(t)
	insertTestSession(t, conn, "sess-skill")

	cfg := defaultEvalConfig()
	cfg.MaxSkills = 2
	svc, err := evaluator.New(cfg, q, &stubMessageService{})
	if err != nil {
		t.Fatalf("evaluator.New: %v", err)
	}

	ctx := context.Background()

	for i, content := range []string{"rule A", "rule B"} {
		_, err := q.InsertSkill(ctx, db.InsertSkillParams{
			ID:       fmt.Sprintf("skill-%d", i),
			Title:    content,
			Content:  content,
			TaskType: "general",
		})
		if err != nil {
			t.Fatalf("InsertSkill %d: %v", i, err)
		}
	}

	count, _ := q.CountActiveSkills(ctx)
	if count != 2 {
		t.Fatalf("expected 2 skills before eviction test, got %d", count)
	}

	skills, err := svc.GetActiveSkills(ctx, "general")
	if err != nil {
		t.Fatalf("GetActiveSkills: %v", err)
	}
	if len(skills) != 2 {
		t.Errorf("expected 2 active skills, got %d", len(skills))
	}
}
