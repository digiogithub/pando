package db

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/pressly/goose/v3"
)

// TestSkillLiftMigrationAndQuery checks the task_type column of
// session_skill_injections and the lift inputs: sessions with the rule vs
// comparable sessions (same task type, scored since the rule's first
// injection) without it.
func TestSkillLiftMigrationAndQuery(t *testing.T) {
	conn, err := sql.Open(DriverName, filepath.Join(t.TempDir(), "pando.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	goose.SetBaseFS(FS)
	if err := goose.SetDialect("sqlite3"); err != nil {
		t.Fatal(err)
	}
	if err := goose.Up(conn, "migrations"); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	q := New(conn)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(query, args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	exec(`INSERT INTO skill_library(id,title,content,task_type,is_active,status,created_at,updated_at) VALUES ('r','t','c','debug',1,'approved',1,1)`)
	exec(`INSERT INTO skill_library(id,title,content,task_type,is_active,status,created_at,updated_at) VALUES ('g','t','c','general',1,'approved',1,1)`)
	score := func(sid string, reward float64) {
		exec(`INSERT INTO sessions(id,title,updated_at,created_at) VALUES (?,?,1,1)`, sid, sid)
		exec(`INSERT INTO session_scores(id,session_id,reward,evaluated_at,created_at) VALUES (?,?,?,strftime('%s','now'),1)`, "sc-"+sid, sid, reward)
	}
	// With r: 2 debug sessions, reward 0.8. Without r: 2 debug sessions
	// (reward 0.5) and 1 code session (0.1, not comparable to a debug rule).
	for i := 0; i < 2; i++ {
		sid := fmt.Sprintf("with%d", i)
		score(sid, 0.8)
		if err := q.InsertSessionSkillInjection(ctx, InsertSessionSkillInjectionParams{SessionID: sid, SkillID: "r", TaskType: "debug"}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 2; i++ {
		sid := fmt.Sprintf("ctl%d", i)
		score(sid, 0.5)
		_ = q.InsertSessionSkillInjection(ctx, InsertSessionSkillInjectionParams{SessionID: sid, SkillID: "g", TaskType: "debug"})
	}
	score("code", 0.1)
	_ = q.InsertSessionSkillInjection(ctx, InsertSessionSkillInjectionParams{SessionID: "code", TaskType: "code"})

	lifts, err := q.ListSkillLift(ctx)
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]SkillLift{}
	for _, l := range lifts {
		by[l.SkillID] = l
	}
	r := by["r"]
	if r.WithCount != 2 || r.WithMean != 0.8 || r.ControlN != 2 || r.ControlMean != 0.5 {
		t.Fatalf("lift r = %+v", r)
	}
	// A general rule compares against every task type.
	g := by["g"]
	if g.WithCount != 2 || g.ControlN != 3 {
		t.Fatalf("lift g = %+v", g)
	}
	if err := goose.Down(conn, "migrations"); err != nil {
		t.Fatal(err)
	}
}
