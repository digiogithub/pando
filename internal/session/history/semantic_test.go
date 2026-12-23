package history

import (
	"context"
	"errors"
	"hash/fnv"
	"math"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// bowEmbedder is a deterministic bag-of-words embedder with optional synonyms
// (word -> shared token), a call counter and an optional gate that blocks
// EmbedDocuments until released.
type bowEmbedder struct {
	syn      map[string]string
	docs     atomic.Int64 // texts embedded by EmbedDocuments
	gate     chan struct{}
	failDocs error
	failQ    error
	mu       sync.Mutex
}

var bowWord = regexp.MustCompile(`[\p{L}\p{N}]+`)

func (e *bowEmbedder) vec(s string) []float32 {
	v := make([]float32, 128)
	for _, w := range bowWord.FindAllString(strings.ToLower(s), -1) {
		if t, ok := e.syn[w]; ok {
			w = t
		}
		h := fnv.New32a()
		h.Write([]byte(w))
		v[h.Sum32()%128]++
	}
	var n float64
	for _, x := range v {
		n += float64(x * x)
	}
	if n == 0 {
		v[0] = 1
		return v
	}
	for i := range v {
		v[i] /= float32(math.Sqrt(n))
	}
	return v
}

func (e *bowEmbedder) EmbedDocuments(ctx context.Context, texts []string) ([][]float32, error) {
	if e.gate != nil {
		select {
		case <-e.gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if e.failDocs != nil {
		return nil, e.failDocs
	}
	e.docs.Add(int64(len(texts)))
	out := make([][]float32, len(texts))
	for i, t := range texts {
		out[i] = e.vec(t)
	}
	return out, nil
}

func (e *bowEmbedder) EmbedQuery(_ context.Context, q string) ([]float32, error) {
	if e.failQ != nil {
		return nil, e.failQ
	}
	return e.vec(q), nil
}

func (e *bowEmbedder) Dimension() int { return 128 }

func toolResultParts(name, content string) string {
	return parts([2]any{"tool_result", map[string]any{"name": name, "content": content}})
}

func countRows(t *testing.T, s *SQLiteSearcher, q string, args ...any) int {
	t.Helper()
	var n int
	if err := s.conn.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestSemanticSyncIncremental(t *testing.T) {
	conn := openDB(t, 0)
	newSession(t, conn, "s1")
	addMsg(t, conn, "s1", "m1", "user", textParts("please fix the parser"), 10)
	addMsg(t, conn, "s1", "m2", "assistant", textParts("the parser is fixed"), 11)
	addMsg(t, conn, "s1", "m3", "tool", toolResultParts("bash", strings.Repeat("line of log output\n", 200)), 12)
	emb := &bowEmbedder{}
	idx := NewSemanticIndex(context.Background(), conn, emb, SemanticConfig{Model: "bow"})
	ctx := context.Background()

	st, err := idx.Sync(ctx, "s1")
	if err != nil {
		t.Fatal(err)
	}
	if st.Messages != 3 || st.Embedded < 5 { // the tool output is about 3800 chars: several chunks
		t.Fatalf("first pass: %+v", st)
	}
	first := emb.docs.Load()
	s := NewSQLiteSearcher(conn)
	if n := countRows(t, s, `SELECT COUNT(*) FROM message_embeddings WHERE message_id = 'm3' AND part = 'tools' AND tool_name = 'bash' AND role = 'tool'`); n < 3 {
		t.Fatalf("tool chunks: %d", n)
	}
	if n := countRows(t, s, `SELECT COUNT(DISTINCT char_offset) FROM message_embeddings WHERE message_id = 'm3'`); n < 3 {
		t.Fatalf("chunk offsets not distinct: %d", n)
	}

	// Nothing changed: nothing embedded, nothing rewritten.
	maxID := countRows(t, s, `SELECT MAX(id) FROM message_embeddings`)
	if st, err = idx.Sync(ctx, "s1"); err != nil || st.Embedded != 0 {
		t.Fatalf("idle pass: %+v %v", st, err)
	}
	if got := countRows(t, s, `SELECT MAX(id) FROM message_embeddings`); got != maxID {
		t.Fatalf("idle pass rewrote rows: %d -> %d", maxID, got)
	}

	// One message edited, one added: only their chunks are embedded.
	if _, err := conn.Exec(`UPDATE messages SET parts = ?, updated_at = 20 WHERE id = 'm2'`, textParts("the parser is fixed and tested")); err != nil {
		t.Fatal(err)
	}
	addMsg(t, conn, "s1", "m4", "user", textParts("now the lexer"), 21)
	if st, err = idx.Sync(ctx, "s1"); err != nil {
		t.Fatal(err)
	}
	if st.Embedded != 2 || emb.docs.Load() != first+2 {
		t.Fatalf("incremental pass: %+v (docs %d -> %d)", st, first, emb.docs.Load())
	}
	// The tool message was not touched.
	if got := countRows(t, s, `SELECT MIN(id) FROM message_embeddings WHERE message_id = 'm3'`); got > maxID {
		t.Fatal("unchanged message was rewritten")
	}

	// Another model: everything is embedded again.
	idx2 := NewSemanticIndex(context.Background(), conn, emb, SemanticConfig{Model: "bow-v2"})
	if st, err = idx2.Sync(ctx, "s1"); err != nil || st.Embedded < 6 {
		t.Fatalf("model change: %+v %v", st, err)
	}
	if n := countRows(t, s, `SELECT COUNT(*) FROM message_embeddings WHERE model <> 'bow-v2'`); n != 0 {
		t.Fatalf("old model rows left: %d", n)
	}
}

func TestSemanticRetentionAndSessionScope(t *testing.T) {
	conn := openDB(t, 0)
	ctx := context.Background()
	for _, sid := range []string{"s1", "s2"} {
		newSession(t, conn, sid)
		addMsg(t, conn, sid, sid+"-a", "user", textParts("the staging database listens on port 5544"), 10)
		addMsg(t, conn, sid, sid+"-b", "user", textParts("unrelated chatter about lunch"), 11)
	}
	idx := NewSemanticIndex(ctx, conn, &bowEmbedder{}, SemanticConfig{Model: "bow", EnsureWait: 10 * time.Second})
	s := NewSQLiteSearcher(conn).SetSemantic(idx)
	hits, info, err := s.SearchRanked(ctx, "s1", "database port", SearchOptions{Ranking: RankingHybrid, Limit: 10})
	if err != nil || info.Ranking != RankingHybrid {
		t.Fatalf("hybrid: %v %+v", err, info)
	}
	for _, h := range hits {
		if !strings.HasPrefix(h.MessageID, "s1-") {
			t.Fatalf("hit from another session: %s", h.MessageID)
		}
	}
	// Only s1 was searched: s2 has no vectors (lazy).
	if n := countRows(t, s, `SELECT COUNT(*) FROM message_embeddings WHERE session_id = 's2'`); n != 0 {
		t.Fatalf("s2 embedded without a search: %d", n)
	}
	// Deleting a message drops its vectors; deleting the session drops the rest.
	if _, err := conn.Exec(`DELETE FROM messages WHERE id = 's1-b'`); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, s, `SELECT COUNT(*) FROM message_embeddings WHERE message_id = 's1-b'`); n != 0 {
		t.Fatalf("vectors of a deleted message: %d", n)
	}
	if _, err := conn.Exec(`DELETE FROM sessions WHERE id = 's1'`); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, s, `SELECT COUNT(*) FROM message_embeddings WHERE session_id = 's1'`) +
		countRows(t, s, `SELECT COUNT(*) FROM message_embedding_state WHERE session_id = 's1'`); n != 0 {
		t.Fatalf("vectors or state of a deleted session: %d", n)
	}
}

func TestHybridSemanticRecencyAndOffset(t *testing.T) {
	conn := openDB(t, 0)
	ctx := context.Background()
	newSession(t, conn, "s1")
	emb := &bowEmbedder{syn: map[string]string{"guardia": "oncall", "duty": "oncall", "oncall": "oncall"}}
	addMsg(t, conn, "s1", "old", "assistant", textParts("I set the max batch size to 1000."), 10)
	addMsg(t, conn, "s1", "fact", "user", textParts("Marisol is oncall this week."), 11)
	for i := 0; i < 20; i++ {
		addMsg(t, conn, "s1", "f"+string(rune('a'+i)), "assistant", textParts("refactored the ledger module again"), int64(12+i))
	}
	addMsg(t, conn, "s1", "new", "assistant", textParts("The max batch size is now 4093."), 40)
	log := strings.Repeat("INFO worker processed job\n", 300) + "FATAL disk quota exceeded on /var/lib/data\n" + strings.Repeat("INFO idle\n", 20)
	addMsg(t, conn, "s1", "log", "tool", toolResultParts("bash", log), 41)
	idx := NewSemanticIndex(ctx, conn, emb, SemanticConfig{Model: "bow", EnsureWait: 10 * time.Second})
	s := NewSQLiteSearcher(conn).SetSemantic(idx)

	// Lexical ranks the older statement first (bm25 has no recency).
	lex, _, err := s.SearchRanked(ctx, "s1", "max batch size", SearchOptions{Ranking: RankingLexical})
	if err != nil || len(lex) < 2 {
		t.Fatalf("lexical: %v %v", lex, err)
	}
	hyb, info, err := s.SearchRanked(ctx, "s1", "max batch size", SearchOptions{Ranking: RankingAuto})
	if err != nil || info.Ranking != RankingHybrid || len(hyb) == 0 || hyb[0].MessageID != "new" {
		t.Fatalf("hybrid latest value: %s %+v %v", ids(hyb), info, err)
	}
	// Meaning without shared words (synonym), which lexical cannot find.
	if hits, _ := s.Search(ctx, "s1", "guardia duty", SearchOptions{Ranking: RankingLexical}); len(hits) != 0 && hits[0].MessageID == "fact" {
		t.Fatalf("lexical should not find the synonym: %s", ids(hits))
	}
	hits, info, err := SearchAutoWidenRanked(ctx, s, "s1", "guardia duty", SearchOptions{})
	if err != nil || info.Ranking != RankingHybrid || len(hits) == 0 || hits[0].MessageID != "fact" {
		t.Fatalf("semantic hit: %s %+v %v", ids(hits), info, err)
	}
	// A fact deep in a tool output reports the chunk offset, and Read from it
	// shows the line.
	hits, _, err = s.SearchRanked(ctx, "s1", "quota exceeded", SearchOptions{Ranking: RankingHybrid, Roles: []string{"tool"}})
	if err != nil || len(hits) == 0 || hits[0].MessageID != "log" || hits[0].Offset == 0 {
		t.Fatalf("deep tool hit: %+v %v", hits, err)
	}
	ex, err := s.Read(ctx, "s1", "log", ReadOptions{Offset: hits[0].Offset})
	if err != nil || !strings.Contains(ex[0].Text, "disk quota exceeded") {
		t.Fatalf("read from offset %d: %v", hits[0].Offset, err)
	}
}

func TestHybridFallbacks(t *testing.T) {
	conn := openDB(t, 0)
	ctx := context.Background()
	newSession(t, conn, "s1")
	addMsg(t, conn, "s1", "m1", "user", textParts("rollback token RBK-1"), 10)

	// No semantic index: auto is lexical without a note, hybrid says why.
	s := NewSQLiteSearcher(conn)
	if _, info, _ := s.SearchRanked(ctx, "s1", "rollback", SearchOptions{}); info.Ranking != RankingLexical || info.Note != "" {
		t.Fatalf("auto without index: %+v", info)
	}
	if hits, info, _ := s.SearchRanked(ctx, "s1", "rollback", SearchOptions{Ranking: RankingHybrid}); info.Ranking != RankingLexical ||
		!strings.Contains(info.Note, "not available") || len(hits) != 1 {
		t.Fatalf("hybrid without index: %+v", info)
	}
	if _, _, err := s.SearchRanked(ctx, "s1", "rollback", SearchOptions{Ranking: "vector"}); err == nil {
		t.Fatal("invalid ranking accepted")
	}

	// Embeddings still building: the search waits EnsureWait at most, answers
	// lexically with a note, and the pass finishes in the background.
	emb := &bowEmbedder{gate: make(chan struct{})}
	idx := NewSemanticIndex(ctx, conn, emb, SemanticConfig{Model: "bow", EnsureWait: 50 * time.Millisecond})
	s.SetSemantic(idx)
	start := time.Now()
	hits, info, err := s.SearchRanked(ctx, "s1", "rollback", SearchOptions{})
	if err != nil || info.Ranking != RankingLexical || !strings.Contains(info.Note, "still building") || len(hits) != 1 {
		t.Fatalf("building: %+v %v", info, err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("search blocked for %s", time.Since(start))
	}
	close(emb.gate)
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, info, _ = s.SearchRanked(ctx, "s1", "rollback", SearchOptions{})
		if info.Ranking == RankingHybrid || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if info.Ranking != RankingHybrid {
		t.Fatalf("never became hybrid: %+v", info)
	}
	if !idx.IsActive("s1") {
		t.Fatal("searched session not marked active")
	}

	// Query embedding failure: lexical with a note.
	emb.failQ = errors.New("boom")
	if _, info, _ = s.SearchRanked(ctx, "s1", "rollback", SearchOptions{}); info.Ranking != RankingLexical || !strings.Contains(info.Note, "query embedding failed") {
		t.Fatalf("query failure: %+v", info)
	}

	// Backend down while building: lexical with a note, then a cooldown during
	// which searches do not retry the backend.
	conn2 := openDB(t, 0)
	newSession(t, conn2, "s1")
	addMsg(t, conn2, "s1", "m1", "user", textParts("rollback token RBK-1"), 10)
	down := &bowEmbedder{failDocs: errors.New("embedding backend unavailable: connection refused")}
	s2 := NewSQLiteSearcher(conn2).SetSemantic(NewSemanticIndex(ctx, conn2, down, SemanticConfig{Model: "bow", EnsureWait: time.Second}))
	for i := 0; i < 2; i++ {
		hits, info, err = s2.SearchRanked(ctx, "s1", "rollback", SearchOptions{})
		if err != nil || info.Ranking != RankingLexical || !strings.Contains(info.Note, "unavailable") || len(hits) != 1 {
			t.Fatalf("backend down #%d: %+v %v", i, info, err)
		}
	}
}

func TestRenderSegmentsMatchFull(t *testing.T) {
	p := parts(
		[2]any{"text", map[string]string{"text": "héllo"}},
		[2]any{"reasoning", map[string]string{"thinking": "hidden"}},
		[2]any{"tool_call", map[string]any{"name": "bash", "input": `{"cmd":"ls"}`}},
		[2]any{"tool_result", map[string]any{"name": "bash", "content": "a\nb", "is_error": true}},
	)
	full := []rune(renderParts(p).full)
	segs := renderSegments(p)
	if len(segs) != 3 {
		t.Fatalf("segments: %+v", segs)
	}
	for _, sg := range segs {
		r := []rune(sg.text)
		if string(full[sg.offset:sg.offset+len(r)]) != sg.text {
			t.Fatalf("segment %q not at offset %d of %q", sg.text, sg.offset, string(full))
		}
	}
	if segs[2].tool != "bash" || segs[2].part != "tools" || segs[0].part != "text" {
		t.Fatalf("segment kinds: %+v", segs)
	}
}

func TestChunkSpans(t *testing.T) {
	r := []rune(strings.Repeat("word ", 1000))
	spans := chunkSpans(r, 300, 50)
	if spans[0][0] != 0 || spans[len(spans)-1][1] != len(r) {
		t.Fatalf("spans do not cover the text: %v", spans)
	}
	for i, sp := range spans {
		if sp[1]-sp[0] > 300 || sp[1] <= sp[0] {
			t.Fatalf("span %d bad: %v", i, sp)
		}
		if i > 0 && sp[0] >= spans[i-1][1] {
			t.Fatalf("no overlap at %d: %v %v", i, spans[i-1], sp)
		}
	}
	if chunkSpans(nil, 300, 50) != nil {
		t.Fatal("empty input")
	}
}

// failAfterEmbedder embeds `left` texts, then fails, to leave a session half
// re-embedded.
type failAfterEmbedder struct {
	*bowEmbedder
	left atomic.Int64
}

func (e *failAfterEmbedder) EmbedDocuments(ctx context.Context, texts []string) ([][]float32, error) {
	if e.left.Add(-int64(len(texts))) < 0 {
		return nil, errors.New("embedding backend unavailable")
	}
	return e.bowEmbedder.EmbedDocuments(ctx, texts)
}

// TestSemanticModelSwitchLazyNoMix: switching the session search model (the
// sessionSearch.embeddingModel option) embeds nothing until the session is
// searched; a half re-embedded session is searched with vectors of the new
// model only (the SQL filter), and the next pass finishes the switch, reusing
// what the interrupted pass already wrote.
func TestSemanticModelSwitchLazyNoMix(t *testing.T) {
	conn := openDB(t, 0)
	ctx := context.Background()
	newSession(t, conn, "s1")
	for i, txt := range []string{"deploy the parser", "the parser is deployed", "rollback the lexer", "lexer rolled back"} {
		addMsg(t, conn, "s1", "m"+string(rune('1'+i)), "user", textParts(txt), int64(10+i))
	}
	old := NewSemanticIndex(ctx, conn, &bowEmbedder{}, SemanticConfig{Model: "ollama/nomic-embed-text"})
	if _, err := old.Sync(ctx, "s1"); err != nil {
		t.Fatal(err)
	}
	s := NewSQLiteSearcher(conn)

	// New model: nothing is embedded until a search asks for it.
	newEmb := &failAfterEmbedder{bowEmbedder: &bowEmbedder{}}
	newEmb.left.Store(2)
	idx := NewSemanticIndex(ctx, conn, newEmb, SemanticConfig{Model: "ollama/bge-m3", BatchSize: 1})
	time.Sleep(20 * time.Millisecond)
	if newEmb.docs.Load() != 0 || countRows(t, s, `SELECT COUNT(*) FROM message_embeddings WHERE model = 'ollama/bge-m3'`) != 0 {
		t.Fatal("switching the model embedded eagerly")
	}
	if done, _ := idx.Progress(ctx, "s1"); done != 0 {
		t.Fatalf("progress counts old-model vectors: %d", done)
	}

	// Interrupted pass: two messages carry the new model, two the old one.
	if _, err := idx.Sync(ctx, "s1"); err == nil {
		t.Fatal("expected the backend failure")
	}
	if n := countRows(t, s, `SELECT COUNT(*) FROM message_embeddings WHERE model = 'ollama/bge-m3'`); n != 2 {
		t.Fatalf("new-model rows after interruption: %d", n)
	}
	if n := countRows(t, s, `SELECT COUNT(*) FROM message_embeddings WHERE model = 'ollama/nomic-embed-text'`); n != 2 {
		t.Fatalf("old-model rows after interruption: %d", n)
	}
	q, _ := newEmb.EmbedQuery(ctx, "lexer")
	hits, err := idx.search(ctx, "s1", q, vecFilter{roles: []string{"user"}}, 10)
	if err != nil || len(hits) != 2 {
		t.Fatalf("search must see only new-model vectors: %+v %v", hits, err)
	}
	for _, h := range hits {
		if h.messageID != "m1" && h.messageID != "m2" {
			t.Fatalf("old-model vector used: %s", h.messageID)
		}
	}
	// A wrong-dimension query matches nothing rather than mixing.
	if hits, _ := idx.search(ctx, "s1", q[:64], vecFilter{roles: []string{"user"}}, 10); len(hits) != 0 {
		t.Fatalf("dimension filter: %+v", hits)
	}

	// Next pass completes the switch and reuses the two vectors already written.
	newEmb.left.Store(100)
	before := newEmb.docs.Load()
	st, err := idx.Sync(ctx, "s1")
	if err != nil || newEmb.docs.Load()-before != 2 || st.Reused != 0 {
		t.Fatalf("resume: %+v %v (embedded %d)", st, err, newEmb.docs.Load()-before)
	}
	if n := countRows(t, s, `SELECT COUNT(*) FROM message_embeddings WHERE model <> 'ollama/bge-m3'`); n != 0 {
		t.Fatalf("old-model rows left: %d", n)
	}
	if done, _ := idx.Progress(ctx, "s1"); done != 4 {
		t.Fatalf("progress %d", done)
	}
}
