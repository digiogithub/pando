package history

import (
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/fnv"
	"math"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/digiogithub/pando/internal/db"
)

// Embedder is the part of an embedding backend the semantic index uses. The
// remembrances document embedder (internal/rag/embeddings) satisfies it.
type Embedder interface {
	EmbedDocuments(ctx context.Context, texts []string) ([][]float32, error)
	EmbedQuery(ctx context.Context, text string) ([]float32, error)
	Dimension() int
}

// SemanticConfig tunes a SemanticIndex. Zero values take the defaults below.
type SemanticConfig struct {
	// Model identifies the embedder (provider/model). It is stored with every
	// vector; vectors of another model are ignored and replaced.
	Model        string
	ChunkRunes   int           // default 1000
	ChunkOverlap int           // default 150
	BatchSize    int           // texts per embedding call, default 32
	EnsureWait   time.Duration // how long a search waits for pending embeddings, default 3s
	QueryTimeout time.Duration // query embedding timeout, default 5s
	BuildTimeout time.Duration // one background embedding pass, default 5m
	Cooldown     time.Duration // pause after a backend failure, default 2m
}

const (
	defaultChunkRunes      = 1000
	defaultChunkOverlap    = 150
	defaultEmbedBatch      = 32
	defaultEnsureWait      = 3 * time.Second
	defaultQueryTimeout    = 5 * time.Second
	defaultBuildTimeout    = 5 * time.Minute
	defaultSemanticCool    = 2 * time.Minute
	maxSegmentIndexedRunes = maxIndexedBytes // same 32 K cap as the lexical index, per part
	maxChunksPerMessage    = 96
)

func (c SemanticConfig) withDefaults() SemanticConfig {
	if c.ChunkRunes <= 0 {
		c.ChunkRunes = defaultChunkRunes
	}
	if c.ChunkOverlap < 0 || c.ChunkOverlap >= c.ChunkRunes {
		c.ChunkOverlap = defaultChunkOverlap
	}
	if c.ChunkOverlap == 0 {
		c.ChunkOverlap = defaultChunkOverlap
	}
	if c.BatchSize <= 0 {
		c.BatchSize = defaultEmbedBatch
	}
	if c.EnsureWait <= 0 {
		c.EnsureWait = defaultEnsureWait
	}
	if c.QueryTimeout <= 0 {
		c.QueryTimeout = defaultQueryTimeout
	}
	if c.BuildTimeout <= 0 {
		c.BuildTimeout = defaultBuildTimeout
	}
	if c.Cooldown <= 0 {
		c.Cooldown = defaultSemanticCool
	}
	return c
}

// SemanticIndex keeps message-aligned embeddings of sessions in
// message_embeddings and answers session-scoped vector searches. Embedding is
// lazy: a session is embedded on its first semantic search, incrementally
// (only messages created or changed since the last pass, and within them only
// chunks whose text changed), in a background pass that a search waits for at
// most EnsureWait. Sessions searched once are kept warm through Warm.
type SemanticIndex struct {
	conn *sql.DB
	emb  Embedder
	cfg  SemanticConfig
	base context.Context

	mu            sync.Mutex
	building      map[string]chan struct{} // session -> closed when its pass ends
	active        map[string]bool          // sessions searched semantically in this process
	lastErr       map[string]error
	cooldownUntil time.Time
}

// NewSemanticIndex returns an index over conn using emb. base bounds the
// background passes (cancel it on shutdown); nil means context.Background().
func NewSemanticIndex(base context.Context, conn *sql.DB, emb Embedder, cfg SemanticConfig) *SemanticIndex {
	if base == nil {
		base = context.Background()
	}
	return &SemanticIndex{
		conn:     conn,
		emb:      emb,
		cfg:      cfg.withDefaults(),
		base:     base,
		building: map[string]chan struct{}{},
		active:   map[string]bool{},
		lastErr:  map[string]error{},
	}
}

// Model returns the embedder identity stored with the vectors.
func (x *SemanticIndex) Model() string { return x.cfg.Model }

// chunkRec is one chunk of a message to embed.
type chunkRec struct {
	chunk  int
	part   string
	tool   string
	offset int // rune offset inside the full rendering
	length int // runes
	text   string
	hash   string
}

// messageChunks splits a message into embedding chunks. Text parts carry the
// role so a short user statement and an assistant answer embed differently.
func (x *SemanticIndex) messageChunks(role, partsJSON string) []chunkRec {
	var out []chunkRec
	for _, seg := range renderSegments(partsJSON) {
		r := []rune(seg.text)
		if len(r) > maxSegmentIndexedRunes {
			r = r[:maxSegmentIndexedRunes]
		}
		for _, span := range chunkSpans(r, x.cfg.ChunkRunes, x.cfg.ChunkOverlap) {
			body := strings.TrimSpace(string(r[span[0]:span[1]]))
			if body == "" {
				continue
			}
			if seg.part == "text" {
				body = role + ": " + body
			}
			out = append(out, chunkRec{
				chunk:  len(out),
				part:   seg.part,
				tool:   seg.tool,
				offset: seg.offset + span[0],
				length: span[1] - span[0],
				text:   body,
				hash:   textHash(body),
			})
			if len(out) >= maxChunksPerMessage {
				return out
			}
		}
	}
	return out
}

// chunkSpans cuts r into windows of at most size runes overlapping by overlap,
// preferring to end a window at a line break or a space in its last fifth.
func chunkSpans(r []rune, size, overlap int) [][2]int {
	if len(r) == 0 {
		return nil
	}
	var out [][2]int
	start := 0
	for start < len(r) {
		end := start + size
		if end >= len(r) {
			out = append(out, [2]int{start, len(r)})
			break
		}
		cut := end
		for i := end; i > end-size/5; i-- {
			if r[i-1] == '\n' {
				cut = i
				break
			}
		}
		if cut == end {
			for i := end; i > end-size/5; i-- {
				if unicode.IsSpace(r[i-1]) {
					cut = i
					break
				}
			}
		}
		out = append(out, [2]int{start, cut})
		next := cut - overlap
		if next <= start {
			next = cut
		}
		start = next
	}
	return out
}

func textHash(s string) string {
	h := fnv.New64a()
	h.Write([]byte(s))
	return fmt.Sprintf("%016x%x", h.Sum64(), len(s))
}

// SyncStats reports what one embedding pass did.
type SyncStats struct {
	Messages int // messages looked at
	Embedded int // chunks sent to the embedder
	Reused   int // chunks whose vector was kept
	Removed  int // messages whose vectors were removed (no longer indexed)
}

// Sync embeds the session's messages created or changed since the last pass.
// It blocks until done or ctx ends; progress is committed per batch, so an
// interrupted pass resumes where it stopped.
func (x *SemanticIndex) Sync(ctx context.Context, sessionID string) (SyncStats, error) {
	var st SyncStats
	if sessionID == "" {
		return st, errors.New("session id is required")
	}
	through := int64(-1)
	var model string
	err := x.conn.QueryRowContext(ctx, `SELECT model, embedded_through FROM message_embedding_state WHERE session_id = ?`, sessionID).Scan(&model, &through)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return st, err
	}
	if model != x.cfg.Model {
		through = -1
	}
	rows, err := x.conn.QueryContext(ctx, `SELECT id, role, parts, created_at, updated_at, rowid FROM messages
WHERE session_id = ? AND updated_at >= ? ORDER BY created_at, rowid`, sessionID, through)
	if err != nil {
		return st, err
	}
	type cand struct {
		id, role      string
		created, seq  int64
		chunks        []chunkRec
		skip          bool
		vecs          [][]float32
		needEmbedding []int
	}
	var cands []*cand
	maxUpdated := through
	for rows.Next() {
		var c cand
		var parts string
		var updated int64
		if err := rows.Scan(&c.id, &c.role, &parts, &c.created, &updated, &c.seq); err != nil {
			rows.Close()
			return st, err
		}
		if updated > maxUpdated {
			maxUpdated = updated
		}
		if !indexedText(c.role, renderParts(parts).text) {
			c.skip = true
		} else {
			c.chunks = x.messageChunks(c.role, parts)
			if len(c.chunks) == 0 {
				c.skip = true
			}
		}
		cands = append(cands, &c)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return st, err
	}
	rows.Close()
	st.Messages = len(cands)

	// Stored vectors of the candidates, by message: chunk -> hash and the
	// reusable vectors by text hash.
	type stored struct {
		hashes []string
		byHash map[string][]float32
		any    bool
	}
	storedOf := func(messageID string) (stored, error) {
		s := stored{byHash: map[string][]float32{}}
		r, err := x.conn.QueryContext(ctx, `SELECT chunk, text_hash, model, dim, embedding FROM message_embeddings
WHERE message_id = ? ORDER BY chunk`, messageID)
		if err != nil {
			return s, err
		}
		defer r.Close()
		for r.Next() {
			var chunk, dim int
			var hash, m string
			var blob []byte
			if err := r.Scan(&chunk, &hash, &m, &dim, &blob); err != nil {
				return s, err
			}
			s.any = true
			if m != x.cfg.Model {
				s.hashes = append(s.hashes, "")
				continue
			}
			s.hashes = append(s.hashes, hash)
			if v := decodeVector(blob); len(v) == dim && dim > 0 {
				s.byHash[hash] = v
			}
		}
		return s, r.Err()
	}

	var dirty []*cand
	for _, c := range cands {
		s, err := storedOf(c.id)
		if err != nil {
			return st, err
		}
		if c.skip {
			if s.any {
				dirty = append(dirty, c)
				st.Removed++
			}
			continue
		}
		same := len(s.hashes) == len(c.chunks)
		c.vecs = make([][]float32, len(c.chunks))
		for i, ch := range c.chunks {
			if same && s.hashes[i] != ch.hash {
				same = false
			}
			if v, ok := s.byHash[ch.hash]; ok {
				c.vecs[i] = v
			} else {
				c.needEmbedding = append(c.needEmbedding, i)
			}
		}
		if same && len(c.needEmbedding) == 0 {
			continue
		}
		st.Reused += len(c.chunks) - len(c.needEmbedding)
		dirty = append(dirty, c)
	}

	// Embed and write in batches of whole messages, committing as we go.
	for len(dirty) > 0 {
		var batch []*cand
		n := 0
		for len(dirty) > 0 && (len(batch) == 0 || n+len(dirty[0].needEmbedding) <= x.cfg.BatchSize) {
			batch = append(batch, dirty[0])
			n += len(dirty[0].needEmbedding)
			dirty = dirty[1:]
		}
		var texts []string
		for _, c := range batch {
			for _, i := range c.needEmbedding {
				texts = append(texts, c.chunks[i].text)
			}
		}
		if len(texts) > 0 {
			vecs, err := x.embedAll(ctx, texts)
			if err != nil {
				return st, err
			}
			k := 0
			for _, c := range batch {
				for _, i := range c.needEmbedding {
					c.vecs[i] = vecs[k]
					k++
				}
			}
			st.Embedded += len(texts)
		}
		err := db.RunTx(ctx, x.conn, func(tx *sql.Tx) error {
			for _, c := range batch {
				if _, err := tx.ExecContext(ctx, `DELETE FROM message_embeddings WHERE message_id = ?`, c.id); err != nil {
					return err
				}
				if c.skip {
					continue
				}
				for i, ch := range c.chunks {
					v := c.vecs[i]
					if len(v) == 0 {
						continue // the backend failed this one text; retried next pass
					}
					if _, err := tx.ExecContext(ctx, `INSERT INTO message_embeddings
(session_id, message_id, chunk, role, part, tool_name, char_offset, char_len, created_at, seq, text_hash, model, dim, embedding)
VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
						sessionID, c.id, ch.chunk, c.role, ch.part, ch.tool, ch.offset, ch.length, c.created, c.seq,
						ch.hash, x.cfg.Model, len(v), encodeVector(v)); err != nil {
						return err
					}
				}
			}
			return nil
		})
		if err != nil {
			return st, err
		}
	}
	err = db.RunTx(ctx, x.conn, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO message_embedding_state (session_id, model, embedded_through) VALUES (?, ?, ?)
ON CONFLICT(session_id) DO UPDATE SET model = excluded.model, embedded_through = excluded.embedded_through`,
			sessionID, x.cfg.Model, maxUpdated)
		return err
	})
	return st, err
}

// embedAll embeds texts in BatchSize calls.
func (x *SemanticIndex) embedAll(ctx context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, 0, len(texts))
	for i := 0; i < len(texts); i += x.cfg.BatchSize {
		end := i + x.cfg.BatchSize
		if end > len(texts) {
			end = len(texts)
		}
		vecs, err := x.emb.EmbedDocuments(ctx, texts[i:end])
		if err != nil {
			return nil, err
		}
		if len(vecs) != end-i {
			return nil, fmt.Errorf("embedding count mismatch: got %d, want %d", len(vecs), end-i)
		}
		out = append(out, vecs...)
	}
	return out, nil
}

// start launches a background pass for the session unless one is running or
// the backend is cooling down. It returns the pass's done channel, or nil.
func (x *SemanticIndex) start(sessionID string) chan struct{} {
	x.mu.Lock()
	defer x.mu.Unlock()
	if ch := x.building[sessionID]; ch != nil {
		return ch
	}
	if time.Now().Before(x.cooldownUntil) || x.base.Err() != nil {
		return nil
	}
	ch := make(chan struct{})
	x.building[sessionID] = ch
	go func() {
		ctx, cancel := context.WithTimeout(x.base, x.cfg.BuildTimeout)
		_, err := x.Sync(ctx, sessionID)
		cancel()
		x.mu.Lock()
		delete(x.building, sessionID)
		if err != nil {
			x.lastErr[sessionID] = err
			if isBackendDown(err) {
				x.cooldownUntil = time.Now().Add(x.cfg.Cooldown)
			}
		} else {
			delete(x.lastErr, sessionID)
		}
		x.mu.Unlock()
		close(ch)
	}()
	return ch
}

// isBackendDown mirrors embeddings.IsBackendUnavailable without importing it.
func isBackendDown(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unavailable") || strings.Contains(msg, "connection refused") ||
		strings.Contains(msg, "timeout") || strings.Contains(msg, "connection reset")
}

// Warm starts a background pass for a session that was searched semantically
// before in this process. It never blocks. The app calls it, debounced, when a
// session's messages change, so the next search finds the vectors ready.
func (x *SemanticIndex) Warm(sessionID string) {
	x.mu.Lock()
	active := x.active[sessionID]
	x.mu.Unlock()
	if active {
		x.start(sessionID)
	}
}

// Refresh runs (or joins) a pass for a session that was searched semantically
// before in this process and waits for it. Sessions never searched
// semantically are left alone: embedding stays lazy.
func (x *SemanticIndex) Refresh(ctx context.Context, sessionID string) error {
	if !x.IsActive(sessionID) {
		return nil
	}
	ch := x.start(sessionID)
	if ch == nil {
		return nil // cooling down after a backend failure
	}
	select {
	case <-ch:
	case <-ctx.Done():
		return ctx.Err()
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.lastErr[sessionID]
}

// IsActive reports whether the session was searched semantically in this process.
func (x *SemanticIndex) IsActive(sessionID string) bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.active[sessionID]
}

// Ensure brings the session's vectors up to date, waiting at most wait (0 =
// EnsureWait). ready is false while the pass is still running (it continues in
// the background) or when it failed; err then says why it failed.
func (x *SemanticIndex) Ensure(ctx context.Context, sessionID string, wait time.Duration) (ready bool, err error) {
	if wait <= 0 {
		wait = x.cfg.EnsureWait
	}
	x.mu.Lock()
	x.active[sessionID] = true
	cooling := time.Now().Before(x.cooldownUntil)
	prev := x.lastErr[sessionID]
	x.mu.Unlock()
	ch := x.start(sessionID)
	if ch == nil {
		if cooling && prev != nil {
			return false, fmt.Errorf("embedding backend unavailable, retrying later: %w", prev)
		}
		return false, errors.New("embedding backend unavailable, retrying later")
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-ch:
	case <-t.C:
		return false, nil
	case <-ctx.Done():
		return false, ctx.Err()
	}
	x.mu.Lock()
	err = x.lastErr[sessionID]
	x.mu.Unlock()
	return err == nil, err
}

// Progress reports how many indexed messages of the session have vectors of
// the current model, out of the messages in the lexical index.
func (x *SemanticIndex) Progress(ctx context.Context, sessionID string) (embedded, total int) {
	_ = x.conn.QueryRowContext(ctx, `SELECT COUNT(DISTINCT message_id) FROM message_embeddings WHERE session_id = ? AND model = ?`,
		sessionID, x.cfg.Model).Scan(&embedded)
	_ = x.conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM message_search_docs WHERE session_id = ?`, sessionID).Scan(&total)
	return embedded, total
}

// EmbedQuery embeds a search query within QueryTimeout.
func (x *SemanticIndex) EmbedQuery(ctx context.Context, q string) ([]float32, error) {
	ctx, cancel := context.WithTimeout(ctx, x.cfg.QueryTimeout)
	defer cancel()
	v, err := x.emb.EmbedQuery(ctx, q)
	if err != nil {
		return nil, err
	}
	if l2(v) == 0 {
		return nil, errors.New("query embedding is a zero vector")
	}
	return v, nil
}

// vecHit is the best chunk of one message for a query vector.
type vecHit struct {
	messageID    string
	role         string
	created, seq int64
	offset       int
	length       int
	score        float64
}

// vecFilter mirrors the lexical search filters.
type vecFilter struct {
	roles     []string
	withTools bool
	region    string
	b         boundary
	toolName  string
}

// search scores every chunk of one session (and only that session: the
// session filter runs in SQL before any vector is decoded) and returns the
// best `limit` messages, each with its best chunk.
func (x *SemanticIndex) search(ctx context.Context, sessionID string, q []float32, f vecFilter, limit int) ([]vecHit, error) {
	qn := l2(q)
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(f.roles)), ",")
	sqlText := `SELECT e.message_id, e.role, e.created_at, e.seq, e.char_offset, e.char_len, e.embedding
FROM message_embeddings e
WHERE e.session_id = ? AND e.model = ? AND e.dim = ? AND e.role IN (` + placeholders + `)
  AND e.message_id <> COALESCE((SELECT summary_message_id FROM sessions WHERE id = e.session_id), '')`
	args := []any{sessionID, x.cfg.Model, len(q)}
	for _, r := range f.roles {
		args = append(args, r)
	}
	if !f.withTools {
		sqlText += ` AND e.part = 'text'`
	}
	switch {
	case f.region == RegionCompacted:
		sqlText += ` AND (e.created_at < ? OR (e.created_at = ? AND e.seq < ?))`
		args = append(args, f.b.created, f.b.created, f.b.seq)
	case f.region == RegionActive && f.b.set:
		sqlText += ` AND (e.created_at > ? OR (e.created_at = ? AND e.seq >= ?))`
		args = append(args, f.b.created, f.b.created, f.b.seq)
	}
	if f.toolName != "" {
		sqlText += ` AND EXISTS (SELECT 1 FROM messages m, json_each(m.parts) j
  WHERE m.id = e.message_id AND json_extract(j.value, '$.type') IN ('tool_call', 'tool_result')
    AND lower(json_extract(j.value, '$.data.name')) = lower(?))`
		args = append(args, f.toolName)
	}
	rows, err := x.conn.QueryContext(ctx, sqlText, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	best := map[string]*vecHit{}
	for rows.Next() {
		var h vecHit
		var blob []byte
		if err := rows.Scan(&h.messageID, &h.role, &h.created, &h.seq, &h.offset, &h.length, &blob); err != nil {
			return nil, err
		}
		h.score = cosineBlob(q, qn, blob)
		if cur := best[h.messageID]; cur == nil || h.score > cur.score {
			hh := h
			best[h.messageID] = &hh
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]vecHit, 0, len(best))
	for _, h := range best {
		out = append(out, *h)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].score != out[j].score {
			return out[i].score > out[j].score
		}
		return out[i].seq > out[j].seq
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func encodeVector(v []float32) []byte {
	b := make([]byte, len(v)*4)
	for i, f := range v {
		binary.LittleEndian.PutUint32(b[i*4:], math.Float32bits(f))
	}
	return b
}

func decodeVector(b []byte) []float32 {
	if len(b)%4 != 0 {
		return nil
	}
	v := make([]float32, len(b)/4)
	for i := range v {
		v[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[i*4:]))
	}
	return v
}

// cosineBlob scores an encoded vector against q without allocating it.
func cosineBlob(q []float32, qn float64, blob []byte) float64 {
	if len(blob) != len(q)*4 || qn == 0 {
		return 0
	}
	var dot, vn float64
	for i := range q {
		f := float64(math.Float32frombits(binary.LittleEndian.Uint32(blob[i*4:])))
		dot += float64(q[i]) * f
		vn += f * f
	}
	if vn == 0 {
		return 0
	}
	return dot / (qn * math.Sqrt(vn))
}

func l2(v []float32) float64 {
	var s float64
	for _, f := range v {
		s += float64(f) * float64(f)
	}
	return math.Sqrt(s)
}
