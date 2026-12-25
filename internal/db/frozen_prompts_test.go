package db

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
)

func TestSessionFrozenPromptQueriesAndCascade(t *testing.T) {
	conn, err := Open(filepath.Join(t.TempDir(), "pando.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = Close(conn) })
	ctx := context.Background()
	q := New(conn)
	if _, err := q.CreateSession(ctx, CreateSessionParams{ID: "s1", Title: "t"}); err != nil {
		t.Fatal(err)
	}

	if _, err := q.GetSessionFrozenPrompt(ctx, "s1", "coder"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("empty table: err = %v, want ErrNoRows", err)
	}
	up := func(key, prompt string) {
		t.Helper()
		if err := q.UpsertSessionFrozenPrompt(ctx, UpsertSessionFrozenPromptParams{SessionID: "s1", AgentName: "coder", BuildKey: key, Prompt: prompt}); err != nil {
			t.Fatal(err)
		}
	}
	up("k1", "prompt 1")
	up("k2", "prompt 2") // another key overwrites the agent's row
	p, err := q.GetSessionFrozenPrompt(ctx, "s1", "coder")
	if err != nil || p.BuildKey != "k2" || p.Prompt != "prompt 2" {
		t.Fatalf("after overwrite: %+v (%v)", p, err)
	}

	set := func(fn func(context.Context, string, sql.NullString) error, v sql.NullString) {
		t.Helper()
		if err := fn(ctx, "s1", v); err != nil {
			t.Fatal(err)
		}
	}
	set(q.SetSessionPromptStartInputs, sql.NullString{String: `{"persona":"p"}`, Valid: true})
	set(q.SetSessionMemoryBlock, sql.NullString{String: "", Valid: true})
	set(q.SetSessionUpdateBaseline, sql.NullString{String: `{"modes":{}}`, Valid: true})
	st, err := q.GetSessionPromptState(ctx, "s1")
	if err != nil || st.StartInputs.String != `{"persona":"p"}` || !st.MemoryBlock.Valid || st.MemoryBlock.String != "" || !st.UpdateBaseline.Valid {
		t.Fatalf("state = %+v (%v)", st, err)
	}
	// Clearing one column keeps the others.
	set(q.SetSessionMemoryBlock, sql.NullString{})
	st, _ = q.GetSessionPromptState(ctx, "s1")
	if st.MemoryBlock.Valid || !st.StartInputs.Valid || !st.UpdateBaseline.Valid {
		t.Fatalf("after clearing memory_block: %+v", st)
	}
	// Clearing for an unknown session is a no-op, not an FK error.
	if err := q.SetSessionPromptStartInputs(ctx, "gone", sql.NullString{}); err != nil {
		t.Fatalf("clear on unknown session: %v", err)
	}

	if err := q.DeleteSession(ctx, "s1"); err != nil {
		t.Fatal(err)
	}
	if _, err := q.GetSessionFrozenPrompt(ctx, "s1", "coder"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("frozen prompt must be deleted with its session, err = %v", err)
	}
	if _, err := q.GetSessionPromptState(ctx, "s1"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("prompt state must be deleted with its session, err = %v", err)
	}
}

func TestSessionNestedContextFilesQueriesAndCascade(t *testing.T) {
	conn, err := Open(filepath.Join(t.TempDir(), "pando.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = Close(conn) })
	ctx := context.Background()
	q := New(conn)
	if _, err := q.CreateSession(ctx, CreateSessionParams{ID: "s1", Title: "t"}); err != nil {
		t.Fatal(err)
	}
	rows, err := q.ListSessionNestedContextFiles(ctx, "s1")
	if err != nil || len(rows) != 0 {
		t.Fatalf("empty: %+v (%v)", rows, err)
	}
	up := func(path, hash string) {
		t.Helper()
		if err := q.UpsertSessionNestedContextFile(ctx, UpsertSessionNestedContextFileParams{SessionID: "s1", AbsPath: path, ContentHash: hash}); err != nil {
			t.Fatal(err)
		}
	}
	up("/p/b/AGENTS.md", "h1")
	up("/p/a/AGENTS.md", "h1")
	up("/p/b/AGENTS.md", "h2") // edited file replaces its hash
	rows, err = q.ListSessionNestedContextFiles(ctx, "s1")
	if err != nil || len(rows) != 2 || rows[0].AbsPath != "/p/a/AGENTS.md" || rows[1].ContentHash != "h2" {
		t.Fatalf("rows = %+v (%v)", rows, err)
	}
	if err := q.DeleteSessionNestedContextFile(ctx, DeleteSessionNestedContextFileParams{SessionID: "s1", AbsPath: "/p/b/AGENTS.md"}); err != nil {
		t.Fatal(err)
	}
	if rows, _ = q.ListSessionNestedContextFiles(ctx, "s1"); len(rows) != 1 || rows[0].AbsPath != "/p/a/AGENTS.md" {
		t.Fatalf("after single delete: %+v", rows)
	}
	if err := q.DeleteSessionNestedContextFiles(ctx, "s1"); err != nil {
		t.Fatal(err)
	}
	if rows, _ = q.ListSessionNestedContextFiles(ctx, "s1"); len(rows) != 0 {
		t.Fatalf("after delete: %+v", rows)
	}

	up("/p/a/AGENTS.md", "h1")
	if err := q.DeleteSession(ctx, "s1"); err != nil {
		t.Fatal(err)
	}
	if rows, _ = q.ListSessionNestedContextFiles(ctx, "s1"); len(rows) != 0 {
		t.Fatalf("rows must cascade with the session: %+v", rows)
	}
}
