package events

import (
	"context"
	"database/sql"
	"fmt"
	"math/rand"
	"sort"
	"strings"
	"testing"
)

func sessionMeta(sessionID, title string, messages int) map[string]interface{} {
	return map[string]interface{}{
		"session_id":    sessionID,
		"title":         title,
		"message_count": messages,
		"source":        "pando_session",
		"updated_at":    int64(1000 + messages),
	}
}

func makeChunks(n int, prefix string) ([]string, [][]float32) {
	chunks := make([]string, n)
	embs := make([][]float32, n)
	for i := range chunks {
		chunks[i] = fmt.Sprintf("%s chunk number %d", prefix, i)
		embs[i] = []float32{float32(i + 1), 1, 0.5}
	}
	return chunks, embs
}

// sessionRowIDs returns chunk_index -> rowid for the session's rows.
func sessionRowIDs(t *testing.T, db *sql.DB, sessionID string) map[int]int64 {
	t.Helper()
	rows, err := db.Query(`SELECT id, CAST(json_extract(metadata, '$.chunk_index') AS INTEGER)
		FROM events WHERE subject = 'session' AND json_extract(metadata, '$.session_id') = ?`, sessionID)
	if err != nil {
		t.Fatalf("query rowids: %v", err)
	}
	defer rows.Close()
	out := map[int]int64{}
	for rows.Next() {
		var id int64
		var idx int
		if err := rows.Scan(&id, &idx); err != nil {
			t.Fatalf("scan: %v", err)
		}
		if _, dup := out[idx]; dup {
			t.Fatalf("duplicate chunk_index %d", idx)
		}
		out[idx] = id
	}
	return out
}

func checkFTSConsistent(t *testing.T, db *sql.DB) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO events_fts(events_fts) VALUES ('integrity-check')`); err != nil {
		t.Fatalf("fts integrity-check: %v", err)
	}
	var rows, fts int
	if err := db.QueryRow(`SELECT COUNT(*) FROM events`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM events_fts`).Scan(&fts); err != nil {
		t.Fatal(err)
	}
	if rows != fts {
		t.Fatalf("events rows = %d, fts rows = %d", rows, fts)
	}
}

func TestSyncSessionEventsWritesOnlyChangedChunks(t *testing.T) {
	db := openTestEventStoreDB(t)
	store := NewEventStore(db, nil)
	ctx := context.Background()

	// A 100-chunk session, then the same session grown by one message: the
	// last chunk changes (it is the open tail) and two new chunks follow.
	chunks, embs := makeChunks(100, "conv")
	st, err := store.SyncSessionEvents(ctx, "s1", "session", sessionMeta("s1", "T", 10), chunks, embs)
	if err != nil {
		t.Fatalf("first sync: %v", err)
	}
	if st.Inserted != 100 || st.Writes() != 100 {
		t.Fatalf("first sync stats = %+v", st)
	}
	before := sessionRowIDs(t, db, "s1")

	grown, grownEmbs := makeChunks(102, "conv")
	grown[99] = "conv chunk number 99 with more text"
	st, err = store.SyncSessionEvents(ctx, "s1", "session", sessionMeta("s1", "T", 11), grown, grownEmbs)
	if err != nil {
		t.Fatalf("second sync: %v", err)
	}
	// Before this change: 100 deletes + 102 inserts = 202 row writes (plus as
	// many FTS writes and every vector re-serialised).
	want := SessionWriteStats{Kept: 99, Deleted: 1, Inserted: 3}
	if st != want {
		t.Fatalf("second sync stats = %+v, want %+v", st, want)
	}
	if st.Writes() != 4 {
		t.Fatalf("writes = %d, want 4", st.Writes())
	}
	t.Logf("grow 100->102 chunks: %d row writes (full rewrite would be 202)", st.Writes())

	after := sessionRowIDs(t, db, "s1")
	if len(after) != 102 {
		t.Fatalf("rows after = %d, want 102", len(after))
	}
	for i := 0; i < 99; i++ {
		if after[i] != before[i] {
			t.Fatalf("chunk %d rowid changed: %d -> %d", i, before[i], after[i])
		}
	}
	if after[99] == before[99] {
		t.Fatalf("changed chunk 99 kept its rowid")
	}
	checkFTSConsistent(t, db)

	stored, err := store.SessionChunks(ctx, "session", "s1")
	if err != nil {
		t.Fatal(err)
	}
	for i := range grown {
		if stored[i].Content != grown[i] {
			t.Fatalf("stored chunk %d = %q, want %q", i, stored[i].Content, grown[i])
		}
	}

	// Identical pass: nothing written.
	st, err = store.SyncSessionEvents(ctx, "s1", "session", sessionMeta("s1", "T", 12), grown, grownEmbs)
	if err != nil {
		t.Fatal(err)
	}
	if st.Writes() != 0 || st.Kept != 102 {
		t.Fatalf("identical sync stats = %+v", st)
	}

	// Shrink: rows past the new end are removed.
	st, err = store.SyncSessionEvents(ctx, "s1", "session", sessionMeta("s1", "T", 12), grown[:50], grownEmbs[:50])
	if err != nil {
		t.Fatal(err)
	}
	if st.Deleted != 52 || st.Inserted != 0 || st.Kept != 50 {
		t.Fatalf("shrink stats = %+v", st)
	}
	checkFTSConsistent(t, db)
}

func TestSyncSessionEventsRefreshesStableMetadataOnKeptRows(t *testing.T) {
	db := openTestEventStoreDB(t)
	store := NewEventStore(db, nil)
	ctx := context.Background()

	chunks, embs := makeChunks(3, "c")
	if _, err := store.SyncSessionEvents(ctx, "s1", "session", sessionMeta("s1", "Old", 1), chunks, embs); err != nil {
		t.Fatal(err)
	}
	before := sessionRowIDs(t, db, "s1")
	st, err := store.SyncSessionEvents(ctx, "s1", "session", sessionMeta("s1", "New", 2), chunks, embs)
	if err != nil {
		t.Fatal(err)
	}
	if st.MetadataUpdated != 3 || st.Inserted != 0 || st.Deleted != 0 {
		t.Fatalf("stats = %+v", st)
	}
	after := sessionRowIDs(t, db, "s1")
	for i := range before {
		if before[i] != after[i] {
			t.Fatalf("rowid of chunk %d changed on metadata refresh", i)
		}
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM events WHERE json_extract(metadata, '$.title') = 'New'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Fatalf("rows with new title = %d, want 3", n)
	}
}

func TestSyncSessionEventsLeavesOtherSessionsAlone(t *testing.T) {
	db := openTestEventStoreDB(t)
	store := NewEventStore(db, nil)
	ctx := context.Background()

	a, ae := makeChunks(4, "a")
	b, be := makeChunks(4, "b")
	if _, err := store.SyncSessionEvents(ctx, "sa", "session", sessionMeta("sa", "A", 1), a, ae); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SyncSessionEvents(ctx, "sb", "session", sessionMeta("sb", "B", 1), b, be); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SyncSessionEvents(ctx, "sa", "session", sessionMeta("sa", "A", 2), a[:1], ae[:1]); err != nil {
		t.Fatal(err)
	}
	if got := len(sessionRowIDs(t, db, "sb")); got != 4 {
		t.Fatalf("session sb rows = %d, want 4", got)
	}
	checkFTSConsistent(t, db)
}

func TestSessionQueriesUseSessionIndex(t *testing.T) {
	db := openTestEventStoreDB(t)
	rows, err := db.Query(`EXPLAIN QUERY PLAN SELECT id FROM events WHERE `+sessionEventsWhere, "session", "s1")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if !strings.Contains(strings.Join(plan, "\n"), "idx_events_subject_session") {
		t.Fatalf("session query does not use idx_events_subject_session: %v", plan)
	}
}

// referenceVectorSearch is the previous implementation: load every candidate
// and sort by similarity.
func referenceVectorSearch(t *testing.T, db *sql.DB, q []float32, limit int, subject, sessionID string) []int64 {
	t.Helper()
	sqlq := `SELECT id, embedding, subject, COALESCE(json_extract(metadata, '$.session_id'), '') FROM events WHERE embedding IS NOT NULL`
	rows, err := db.Query(sqlq)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	type cand struct {
		id    int64
		score float64
	}
	var cands []cand
	qn := l2norm(q)
	for rows.Next() {
		var id int64
		var blob []byte
		var subj, sid string
		if err := rows.Scan(&id, &blob, &subj, &sid); err != nil {
			t.Fatal(err)
		}
		if (subject != "" && subj != subject) || (sessionID != "" && sid != sessionID) {
			continue
		}
		v := deserializeFloat32(blob)
		if len(v) != len(q) {
			continue
		}
		cands = append(cands, cand{id, cosine(q, qn, v)})
	}
	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].score != cands[j].score {
			return cands[i].score > cands[j].score
		}
		return cands[i].id < cands[j].id
	})
	var out []int64
	for i := 0; i < len(cands) && i < limit; i++ {
		out = append(out, cands[i].id)
	}
	return out
}

func TestSearchVectorMatchesFullScanReference(t *testing.T) {
	db := openTestEventStoreDB(t)
	store := NewEventStore(db, nil)
	ctx := context.Background()
	rng := rand.New(rand.NewSource(42))

	const dim = 16
	randVec := func() []float32 {
		v := make([]float32, dim)
		for i := range v {
			v[i] = rng.Float32()*2 - 1
		}
		return v
	}
	for s := 0; s < 5; s++ {
		sid := fmt.Sprintf("s%d", s)
		chunks := make([]string, 40)
		embs := make([][]float32, 40)
		for i := range chunks {
			chunks[i] = fmt.Sprintf("session %d chunk %d", s, i)
			embs[i] = randVec()
		}
		if _, err := store.SyncSessionEvents(ctx, sid, "session", sessionMeta(sid, sid, 1), chunks, embs); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 30; i++ {
		if _, err := store.SaveEventWithEmbedding(ctx, "notes", fmt.Sprintf("note %d", i), nil, randVec()); err != nil {
			t.Fatal(err)
		}
	}
	// A malformed vector of another size must be skipped.
	if _, err := store.SaveEventWithEmbedding(ctx, "notes", "short", nil, []float32{1, 2}); err != nil {
		t.Fatal(err)
	}

	cases := []struct{ subject, session string }{{"", ""}, {"session", ""}, {"notes", ""}, {"session", "s3"}, {"", "s1"}}
	for trial := 0; trial < 5; trial++ {
		q := randVec()
		for _, c := range cases {
			for _, limit := range []int{1, 7, 30, 500} {
				want := referenceVectorSearch(t, db, q, limit, c.subject, c.session)
				filter, args := "", []interface{}{}
				if c.subject != "" {
					filter += " AND subject = ?"
					args = append(args, c.subject)
				}
				if c.session != "" {
					filter += " AND json_extract(metadata, '$.session_id') = ?"
					args = append(args, c.session)
				}
				got, err := store.searchVector(ctx, q, limit, "", nil, filter, args)
				if err != nil {
					t.Fatal(err)
				}
				if len(got) != len(want) {
					t.Fatalf("case %+v limit %d: got %d results, want %d", c, limit, len(got), len(want))
				}
				for i := range want {
					if got[i].Event.ID != want[i] || got[i].Rank != i+1 {
						t.Fatalf("case %+v limit %d: result %d = id %d, want %d", c, limit, i, got[i].Event.ID, want[i])
					}
					if got[i].Event.Content == "" {
						t.Fatalf("result %d has no content loaded", i)
					}
					if c.session != "" && got[i].Event.Metadata["session_id"] != c.session {
						t.Fatalf("result outside session scope: %v", got[i].Event.Metadata)
					}
				}
			}
		}
	}
}
