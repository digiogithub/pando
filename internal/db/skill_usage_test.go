package db

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/pressly/goose/v3"
)

func TestSkillUsageMigrationAndQueries(t *testing.T) {
	conn, err := sql.Open(DriverName, filepath.Join(t.TempDir(), "pando.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	goose.SetBaseFS(FS)
	if err := goose.SetDialect("sqlite3"); err != nil {
		t.Fatal(err)
	}
	if err := goose.UpTo(conn, "migrations", 20260929000004); err != nil {
		t.Fatal(err)
	}
	if err := goose.Up(conn, "migrations"); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	q := New(conn)
	ins := func(session, skill, source string) {
		t.Helper()
		if err := q.InsertSkillActivation(ctx, InsertSkillActivationParams{SessionID: session, SkillName: skill, Source: source}); err != nil {
			t.Fatal(err)
		}
	}
	// Same session twice, same source: one row. Another source in the same
	// session adds a row but not a second session.
	ins("s1", "demo", "tool")
	ins("s1", "demo", "tool")
	ins("s1", "demo", "auto")
	ins("s2", "demo", "auto")

	acts, err := q.ListSkillActivationsBySession(ctx, "s1")
	if err != nil || len(acts) != 2 {
		t.Fatalf("activations = %v (%v), want 2 rows", acts, err)
	}
	stats, err := q.ListSkillStats(ctx)
	if err != nil || len(stats) != 1 || stats[0].Sessions != 2 || stats[0].LastUsedAt == 0 {
		t.Fatalf("stats = %+v (%v), want sessions=2", stats, err)
	}

	if err := q.ApplySessionRewardToSkillStatsByName(ctx, ApplySessionRewardToSkillStatsByNameParams{Reward: 0.5, SessionID: "s1"}); err != nil {
		t.Fatal(err)
	}
	// A session with two rows for the skill counts once.
	stats, _ = q.ListSkillStats(ctx)
	if stats[0].EvalCount != 1 || stats[0].RewardTotal != 0.5 {
		t.Fatalf("after reward: %+v", stats[0])
	}
	if err := q.ApplyRewardDeltaToSkillStatsByName(ctx, ApplyRewardDeltaToSkillStatsByNameParams{Delta: -0.25, SessionID: "s1"}); err != nil {
		t.Fatal(err)
	}
	stats, _ = q.ListSkillStats(ctx)
	if stats[0].EvalCount != 1 || stats[0].RewardTotal != 0.25 {
		t.Fatalf("after delta: %+v", stats[0])
	}

	if err := goose.DownTo(conn, "migrations", 20261001214000); err != nil {
		t.Fatalf("rollback: %v", err)
	}
	if _, err := conn.Exec(`SELECT 1 FROM skill_activations`); err == nil {
		t.Fatal("skill_activations should be dropped by the rollback")
	}
}
