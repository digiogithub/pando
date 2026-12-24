package events

import (
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/digiogithub/pando/internal/db"
	"github.com/digiogithub/pando/internal/rag/embeddings"
)

// EventStore manages temporal events with semantic search capabilities.
type EventStore struct {
	db       *sql.DB
	embedder embeddings.Embedder
}

// NewEventStore creates a new EventStore backed by db.
// The embedder is used to generate embeddings for event content.
func NewEventStore(db *sql.DB, embedder embeddings.Embedder) *EventStore {
	return &EventStore{
		db:       db,
		embedder: embedder,
	}
}

// SaveEvent stores a new event with its embedding and updates the FTS index.
// The embedding is generated from the content using the configured embedder.
// Returns the auto-assigned event ID.
func (s *EventStore) SaveEvent(ctx context.Context, subject, content string, metadata map[string]interface{}) (int64, error) {
	// Generate embedding for the content.
	embedding, err := s.embedder.EmbedQuery(ctx, content)
	if err != nil {
		return 0, fmt.Errorf("events: embed content: %w", err)
	}

	return s.SaveEventWithEmbedding(ctx, subject, content, metadata, embedding)
}

// SaveEventWithEmbedding inserts an event using a pre-computed embedding.
// No embedding generation is performed; the provided embedding is stored directly.
func (s *EventStore) SaveEventWithEmbedding(ctx context.Context, subject, content string, metadata map[string]interface{}, embedding []float32) (int64, error) {
	var id int64
	err := db.RunTx(ctx, s.db, func(tx *sql.Tx) error {
		var err error
		id, err = s.insertEventTx(ctx, tx, subject, content, metadata, embedding, time.Now().UTC())
		return err
	})
	if err != nil {
		return 0, err
	}
	return id, nil
}

func (s *EventStore) insertEventTx(ctx context.Context, tx *sql.Tx, subject, content string, metadata map[string]interface{}, embedding []float32, now time.Time) (int64, error) {
	metaJSON := []byte("{}")
	if metadata != nil {
		var err error
		metaJSON, err = json.Marshal(metadata)
		if err != nil {
			return 0, fmt.Errorf("events: marshal metadata: %w", err)
		}
	}

	embBlob := serializeFloat32(embedding)
	res, err := tx.ExecContext(ctx, `
		INSERT INTO events (subject, content, metadata, embedding, event_at, created_at)
		VALUES (?, ?, ?, ?, ?, ?)`,
		subject, content, string(metaJSON), embBlob, now, now,
	)
	if err != nil {
		return 0, fmt.Errorf("events: insert event: %w", err)
	}

	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("events: last insert id: %w", err)
	}

	if _, err = tx.ExecContext(ctx, `
		INSERT INTO events_fts(rowid, subject, content)
		VALUES (?, ?, ?)`,
		id, subject, content,
	); err != nil {
		return 0, fmt.Errorf("events: insert fts: %w", err)
	}

	return id, nil
}

func cloneMetadata(metadata map[string]interface{}) map[string]interface{} {
	cloned := make(map[string]interface{}, len(metadata)+2)
	for key, value := range metadata {
		cloned[key] = value
	}
	return cloned
}

// SearchEvents performs hybrid search with temporal filters.
// The search combines vector similarity and FTS using RRF, then applies time filters.
func (s *EventStore) SearchEvents(ctx context.Context, opts SearchOptions) ([]SearchResult, error) {
	opts = defaultSearchOptions(opts)

	// Build the time filter SQL clause.
	var timeFilter string
	var timeArgs []interface{}
	if opts.FromDate != nil || opts.ToDate != nil {
		var conditions []string
		if opts.FromDate != nil {
			conditions = append(conditions, "event_at >= ?")
			timeArgs = append(timeArgs, opts.FromDate.Format(time.RFC3339))
		}
		if opts.ToDate != nil {
			conditions = append(conditions, "event_at <= ?")
			timeArgs = append(timeArgs, opts.ToDate.Format(time.RFC3339))
		}
		if len(conditions) > 0 {
			timeFilter = " AND " + conditions[0]
			if len(conditions) > 1 {
				timeFilter += " AND " + conditions[1]
			}
		}
	}

	// Scope filter: subject and session. Both are applied in SQL, before any
	// vector is read, so a scoped search only scores the rows in its scope.
	var subjectFilter string
	var subjectArgs []interface{}
	if opts.Subject != "" {
		subjectFilter = " AND subject = ?"
		subjectArgs = append(subjectArgs, opts.Subject)
	}
	if opts.SessionID != "" {
		subjectFilter += " AND json_extract(metadata, '$.session_id') = ?"
		subjectArgs = append(subjectArgs, opts.SessionID)
	}

	// If no query, just list events with filters.
	if opts.Query == "" {
		return s.listEventsFiltered(ctx, opts, timeFilter, timeArgs, subjectFilter, subjectArgs)
	}

	// Generate query embedding.
	queryEmbed, err := s.embedder.EmbedQuery(ctx, opts.Query)
	if err != nil {
		return nil, fmt.Errorf("events: embed query: %w", err)
	}

	// Fetch more candidates from each sub-search to improve fusion quality.
	subLimit := opts.Limit * 3

	type result struct {
		items []SearchResult
		err   error
	}
	vecCh := make(chan result, 1)
	ftsCh := make(chan result, 1)

	go func() {
		items, err := s.searchVector(ctx, queryEmbed, subLimit, timeFilter, timeArgs, subjectFilter, subjectArgs)
		vecCh <- result{items, err}
	}()

	go func() {
		items, err := s.searchFTS(ctx, opts.Query, subLimit, timeFilter, timeArgs, opts.Subject, opts.SessionID)
		ftsCh <- result{items, err}
	}()

	vec := <-vecCh
	fts := <-ftsCh

	if vec.err != nil {
		return nil, fmt.Errorf("events: hybrid vector: %w", vec.err)
	}
	if fts.err != nil {
		return nil, fmt.Errorf("events: hybrid fts: %w", fts.err)
	}

	return rrfFuse(vec.items, fts.items, opts.Limit), nil
}

// searchVector performs vector similarity search with temporal and scope
// (subject, session) filters. The filters run in SQL, so only rows in scope
// are read. Rows are streamed: the first pass reads only id and vector, scores
// each vector straight from the row buffer and keeps a bounded top-k heap, so
// memory stays O(limit) whatever the number of events. The second pass loads
// content and metadata for the top-k rows only.
func (s *EventStore) searchVector(ctx context.Context, embedding []float32, limit int, timeFilter string, timeArgs []interface{}, subjectFilter string, subjectArgs []interface{}) ([]SearchResult, error) {
	queryNorm := l2norm(embedding)
	if queryNorm == 0 {
		return nil, fmt.Errorf("events: query embedding is a zero vector")
	}
	if limit <= 0 {
		return nil, nil
	}

	q := `SELECT id, embedding
	      FROM events
	      WHERE embedding IS NOT NULL`
	args := make([]interface{}, 0, len(timeArgs)+len(subjectArgs))
	if timeFilter != "" {
		q += timeFilter
		args = append(args, timeArgs...)
	}
	if subjectFilter != "" {
		q += subjectFilter
		args = append(args, subjectArgs...)
	}

	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("events: load embeddings: %w", err)
	}
	defer rows.Close()

	top := newTopK(limit)
	wantBytes := len(embedding) * 4
	for rows.Next() {
		var id int64
		var blob sql.RawBytes
		if err := rows.Scan(&id, &blob); err != nil {
			return nil, fmt.Errorf("events: scan embedding row: %w", err)
		}
		if len(blob) != wantBytes {
			continue // skip malformed embeddings or another model's size
		}
		top.offer(id, cosineBytes(embedding, queryNorm, blob))
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()

	ranked := top.sorted()
	if len(ranked) == 0 {
		return nil, nil
	}
	loaded, err := s.loadEvents(ctx, ranked)
	if err != nil {
		return nil, err
	}

	results := make([]SearchResult, 0, len(ranked))
	for _, c := range ranked {
		e, ok := loaded[c.id]
		if !ok {
			continue // deleted between the two reads
		}
		results = append(results, SearchResult{Event: e, Score: c.score, Rank: len(results) + 1})
	}
	return results, nil
}

// loadEvents reads the full rows of the scored candidates.
func (s *EventStore) loadEvents(ctx context.Context, cands []scored) (map[int64]Event, error) {
	placeholders := make([]string, len(cands))
	args := make([]interface{}, len(cands))
	for i, c := range cands {
		placeholders[i] = "?"
		args[i] = c.id
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, subject, content, metadata, event_at, created_at
		FROM events
		WHERE id IN (`+strings.Join(placeholders, ",")+`)`, args...)
	if err != nil {
		return nil, fmt.Errorf("events: load vector results: %w", err)
	}
	defer rows.Close()

	out := make(map[int64]Event, len(cands))
	for rows.Next() {
		var e Event
		var metaJSON string
		if err := rows.Scan(&e.ID, &e.Subject, &e.Content, &metaJSON, &e.EventAt, &e.CreatedAt); err != nil {
			return nil, fmt.Errorf("events: scan vector result: %w", err)
		}
		if err := json.Unmarshal([]byte(metaJSON), &e.Metadata); err != nil {
			e.Metadata = make(map[string]interface{})
		}
		out[e.ID] = e
	}
	return out, rows.Err()
}

// sanitizeFTSQuery converts a natural language query to a safe FTS5 MATCH expression.
// Each word is wrapped in double quotes to prevent FTS5 syntax errors from
// special characters such as ., (, ), *, ^, :, AND, OR, NOT.
func sanitizeFTSQuery(query string) string {
	words := strings.Fields(query)
	if len(words) == 0 {
		return ""
	}
	parts := make([]string, 0, len(words))
	for _, w := range words {
		w = strings.ReplaceAll(w, `"`, `""`)
		if w != "" {
			parts = append(parts, `"`+w+`"`)
		}
	}
	return strings.Join(parts, " ")
}

// searchFTS performs full-text search with temporal and subject filters.
func (s *EventStore) searchFTS(ctx context.Context, query string, limit int, timeFilter string, timeArgs []interface{}, subject, sessionID string) ([]SearchResult, error) {
	q := `
		SELECT e.id, e.subject, e.content, e.metadata, e.event_at, e.created_at,
		       -bm25(events_fts) AS score
		FROM events_fts
		JOIN events e ON e.id = events_fts.rowid
		WHERE events_fts MATCH ?`
	args := []interface{}{sanitizeFTSQuery(query)}

	if timeFilter != "" {
		q += timeFilter
		args = append(args, timeArgs...)
	}
	if subject != "" {
		q += " AND e.subject = ?"
		args = append(args, subject)
	}
	if sessionID != "" {
		q += " AND json_extract(e.metadata, '$.session_id') = ?"
		args = append(args, sessionID)
	}

	q += " ORDER BY score DESC LIMIT ?"
	args = append(args, limit)

	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("events: fts search: %w", err)
	}
	defer rows.Close()

	var results []SearchResult
	for rows.Next() {
		var e Event
		var metaJSON string
		var rawScore float64
		if err := rows.Scan(
			&e.ID, &e.Subject, &e.Content, &metaJSON,
			&e.EventAt, &e.CreatedAt, &rawScore,
		); err != nil {
			return nil, fmt.Errorf("events: scan fts result: %w", err)
		}

		// Parse metadata.
		if err := json.Unmarshal([]byte(metaJSON), &e.Metadata); err != nil {
			e.Metadata = make(map[string]interface{})
		}

		results = append(results, SearchResult{
			Event: e,
			Score: rawScore,
			Rank:  len(results) + 1,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Normalise scores to [0, 1] relative to the top result.
	if len(results) > 0 && results[0].Score > 0 {
		max := results[0].Score
		for i := range results {
			results[i].Score /= max
		}
	}
	return results, nil
}

// listEventsFiltered lists events with filters but no search query.
func (s *EventStore) listEventsFiltered(ctx context.Context, opts SearchOptions, timeFilter string, timeArgs []interface{}, subjectFilter string, subjectArgs []interface{}) ([]SearchResult, error) {
	q := `SELECT id, subject, content, metadata, event_at, created_at
	      FROM events
	      WHERE 1=1`
	args := make([]interface{}, 0)

	if timeFilter != "" {
		q += timeFilter
		args = append(args, timeArgs...)
	}
	if subjectFilter != "" {
		q += subjectFilter
		args = append(args, subjectArgs...)
	}

	q += " ORDER BY event_at DESC LIMIT ?"
	args = append(args, opts.Limit)

	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("events: list filtered: %w", err)
	}
	defer rows.Close()

	var results []SearchResult
	for rows.Next() {
		var e Event
		var metaJSON string
		if err := rows.Scan(
			&e.ID, &e.Subject, &e.Content, &metaJSON,
			&e.EventAt, &e.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("events: scan event: %w", err)
		}

		if err := json.Unmarshal([]byte(metaJSON), &e.Metadata); err != nil {
			e.Metadata = make(map[string]interface{})
		}

		results = append(results, SearchResult{
			Event: e,
			Score: 1.0, // no ranking when listing
			Rank:  len(results) + 1,
		})
	}
	return results, rows.Err()
}

// ListEvents returns paginated events filtered by subject (all when subject="").
func (s *EventStore) ListEvents(ctx context.Context, subject string, limit, offset int) ([]Event, error) {
	const sel = `
		SELECT id, subject, content, metadata, event_at, created_at
		FROM events`

	var (
		rows *sql.Rows
		err  error
	)
	if subject == "" {
		rows, err = s.db.QueryContext(ctx, sel+` ORDER BY event_at DESC LIMIT ? OFFSET ?`, limit, offset)
	} else {
		rows, err = s.db.QueryContext(ctx,
			sel+` WHERE subject = ? ORDER BY event_at DESC LIMIT ? OFFSET ?`,
			subject, limit, offset)
	}
	if err != nil {
		return nil, fmt.Errorf("events: list: %w", err)
	}
	defer rows.Close()

	var events []Event
	for rows.Next() {
		var e Event
		var metaJSON string
		if err := rows.Scan(&e.ID, &e.Subject, &e.Content, &metaJSON,
			&e.EventAt, &e.CreatedAt); err != nil {
			return nil, fmt.Errorf("events: scan event: %w", err)
		}

		if err := json.Unmarshal([]byte(metaJSON), &e.Metadata); err != nil {
			e.Metadata = make(map[string]interface{})
		}
		events = append(events, e)
	}
	return events, rows.Err()
}

// DeleteEvent removes an event and its FTS entry. It is a no-op when the event
// does not exist.
func (s *EventStore) DeleteEvent(ctx context.Context, id int64) error {
	return db.RunTx(ctx, s.db, func(tx *sql.Tx) error {
		var subject, content string
		err := tx.QueryRowContext(ctx,
			`SELECT subject, content FROM events WHERE id = ?`, id,
		).Scan(&subject, &content)
		if err != nil {
			if err == sql.ErrNoRows {
				return nil // already gone
			}
			return fmt.Errorf("events: read event for delete: %w", err)
		}

		if _, err = tx.ExecContext(ctx, `
			INSERT INTO events_fts(events_fts, rowid, subject, content)
			VALUES ('delete', ?, ?, ?)`,
			id, subject, content,
		); err != nil {
			return fmt.Errorf("events: fts delete: %w", err)
		}

		if _, err = tx.ExecContext(ctx, `DELETE FROM events WHERE id = ?`, id); err != nil {
			return fmt.Errorf("events: delete: %w", err)
		}
		return nil
	})
}

// CountEvents returns the total number of events.
func (s *EventStore) CountEvents(ctx context.Context) (int64, error) {
	var count int64
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM events`).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("events: count: %w", err)
	}
	return count, nil
}

// RebuildFTS rebuilds the FTS5 index from the events content table.
// Use this to recover from index corruption or after bulk inserts that bypassed
// the normal SaveEvent path.
func (s *EventStore) RebuildFTS(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `INSERT INTO events_fts(events_fts) VALUES ('rebuild')`); err != nil {
		return fmt.Errorf("events: fts rebuild: %w", err)
	}
	return nil
}

// rrfFuse merges two ranked result lists using Reciprocal Rank Fusion.
func rrfFuse(vecResults, ftsResults []SearchResult, limit int) []SearchResult {
	const rrfK = 60.0

	type entry struct {
		event Event
		rrf   float64
	}
	byID := make(map[int64]*entry)

	for rank, r := range vecResults {
		e := &entry{event: r.Event}
		e.rrf += 1.0 / (rrfK + float64(rank+1))
		byID[r.Event.ID] = e
	}
	for rank, r := range ftsResults {
		if e, ok := byID[r.Event.ID]; ok {
			e.rrf += 1.0 / (rrfK + float64(rank+1))
		} else {
			byID[r.Event.ID] = &entry{
				event: r.Event,
				rrf:   1.0 / (rrfK + float64(rank+1)),
			}
		}
	}

	fused := make([]*entry, 0, len(byID))
	for _, e := range byID {
		fused = append(fused, e)
	}
	sort.Slice(fused, func(i, j int) bool {
		return fused[i].rrf > fused[j].rrf
	})

	results := make([]SearchResult, 0, limit)
	for i, e := range fused {
		if i >= limit {
			break
		}
		results = append(results, SearchResult{
			Event: e.event,
			Score: e.rrf,
			Rank:  i + 1,
		})
	}
	return results
}

// cosine computes the cosine similarity between query and v.
// queryNorm must be pre-computed as l2norm(query) for efficiency.
func cosine(query []float32, queryNorm float64, v []float32) float64 {
	var dot float64
	var vNormSq float64
	for i := range query {
		dot += float64(query[i]) * float64(v[i])
		vNormSq += float64(v[i]) * float64(v[i])
	}
	vNorm := math.Sqrt(vNormSq)
	if vNorm == 0 {
		return 0
	}
	return dot / (queryNorm * vNorm)
}

// cosineBytes is cosine over a vector still encoded as a little-endian
// float32 blob, so scoring a row allocates nothing. len(b) must be
// len(query)*4.
func cosineBytes(query []float32, queryNorm float64, b []byte) float64 {
	var dot float64
	var vNormSq float64
	for i := range query {
		x := float64(math.Float32frombits(binary.LittleEndian.Uint32(b[i*4:])))
		dot += float64(query[i]) * x
		vNormSq += x * x
	}
	vNorm := math.Sqrt(vNormSq)
	if vNorm == 0 {
		return 0
	}
	return dot / (queryNorm * vNorm)
}

// l2norm computes the L2 norm of a float32 vector.
func l2norm(v []float32) float64 {
	var sum float64
	for _, x := range v {
		sum += float64(x) * float64(x)
	}
	return math.Sqrt(sum)
}

// serializeFloat32 encodes a []float32 as a little-endian byte blob.
func serializeFloat32(v []float32) []byte {
	buf := make([]byte, len(v)*4)
	for i, f := range v {
		binary.LittleEndian.PutUint32(buf[i*4:], math.Float32bits(f))
	}
	return buf
}

// deserializeFloat32 decodes a little-endian byte blob back into []float32.
func deserializeFloat32(b []byte) []float32 {
	if len(b)%4 != 0 {
		return nil
	}
	v := make([]float32, len(b)/4)
	for i := range v {
		v[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[i*4:]))
	}
	return v
}
