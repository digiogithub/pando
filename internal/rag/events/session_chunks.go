package events

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/digiogithub/pando/internal/db"
)

// StoredChunk is one indexed chunk of a session conversation.
type StoredChunk struct {
	Content   string
	Embedding []float32
}

// SessionWriteStats reports what one ReplaceSessionEvents call wrote.
type SessionWriteStats struct {
	// Kept is the number of chunks whose row was left as it was (same
	// position, same text): no vector, FTS or row write.
	Kept int
	// MetadataUpdated is the number of kept rows whose metadata was rewritten
	// because a non-volatile field (title, user_id, ...) changed.
	MetadataUpdated int
	// EmbeddingUpdated is the number of kept rows whose stored vector had a
	// different size than the one supplied and was replaced in place.
	EmbeddingUpdated int
	// Inserted is the number of new rows (row + vector + FTS entry).
	Inserted int
	// Deleted is the number of rows removed (row + FTS entry).
	Deleted int
}

// Writes is the number of row writes the call performed.
func (st SessionWriteStats) Writes() int {
	return st.MetadataUpdated + st.EmbeddingUpdated + st.Inserted + st.Deleted
}

// sessionVolatileMetadataKeys are session-level metadata fields that change on
// nearly every indexing pass. They are written with new chunks but a change in
// them alone does not rewrite a kept chunk: rewriting a row rewrites its
// vector too, which is the cost the incremental write exists to avoid. They
// therefore describe the session as of the pass that wrote the chunk.
var sessionVolatileMetadataKeys = map[string]struct{}{
	"chunk_count":   {},
	"message_count": {},
	"updated_at":    {},
}

// sessionEventsWhere selects the rows of one session. The json_extract
// expression must match idx_events_subject_session (migration
// 20261224000002) exactly for SQLite to use the index.
const sessionEventsWhere = `subject = ? AND json_extract(metadata, '$.session_id') = ?`

// SessionChunks returns the chunks currently indexed for a session, in chunk
// order, with their embeddings. The session indexer uses it to embed only the
// chunks that changed since the last run and to skip the write entirely when
// nothing changed. Reads go to the local connection, so it works on secondary
// instances too.
func (s *EventStore) SessionChunks(ctx context.Context, subject, sessionID string) ([]StoredChunk, error) {
	if strings.TrimSpace(sessionID) == "" {
		return nil, fmt.Errorf("events: session_id cannot be empty")
	}
	if strings.TrimSpace(subject) == "" {
		subject = "session"
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT content, embedding
		FROM events
		WHERE `+sessionEventsWhere+`
		ORDER BY CAST(json_extract(metadata, '$.chunk_index') AS INTEGER), id`,
		subject, sessionID,
	)
	if err != nil {
		return nil, fmt.Errorf("events: query session chunks: %w", err)
	}
	defer rows.Close()

	var out []StoredChunk
	for rows.Next() {
		var content string
		var blob []byte
		if err := rows.Scan(&content, &blob); err != nil {
			return nil, fmt.Errorf("events: scan session chunk: %w", err)
		}
		out = append(out, StoredChunk{Content: content, Embedding: deserializeFloat32(blob)})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("events: iterate session chunks: %w", err)
	}
	return out, nil
}

// ReplaceSessionEvents makes the indexed chunks of a session equal to chunks,
// atomically. It writes incrementally: a chunk is identified by session id,
// chunk index and text, and a stored row with the same identity is kept
// untouched (no vector, FTS or row rewrite). Rows whose text changed or whose
// index is past the new end are deleted (row + FTS entry) and the new chunks
// inserted. Embeddings must already be computed; if embedding generation fails
// before this method is called, the previous indexed version remains
// untouched.
func (s *EventStore) ReplaceSessionEvents(ctx context.Context, sessionID, subject string, metadata map[string]interface{}, chunks []string, embeddings [][]float32) error {
	_, err := s.SyncSessionEvents(ctx, sessionID, subject, metadata, chunks, embeddings)
	return err
}

// SyncSessionEvents is ReplaceSessionEvents that also reports what it wrote.
func (s *EventStore) SyncSessionEvents(ctx context.Context, sessionID, subject string, metadata map[string]interface{}, chunks []string, embeddings [][]float32) (SessionWriteStats, error) {
	if strings.TrimSpace(sessionID) == "" {
		return SessionWriteStats{}, fmt.Errorf("events: session_id cannot be empty")
	}
	if strings.TrimSpace(subject) == "" {
		subject = "session"
	}
	if len(chunks) != len(embeddings) {
		return SessionWriteStats{}, fmt.Errorf("events: chunk embedding count mismatch: got %d embeddings for %d chunks", len(embeddings), len(chunks))
	}

	var stats SessionWriteStats
	err := db.RunTx(ctx, s.db, func(tx *sql.Tx) error {
		stats = SessionWriteStats{} // RunTx may run the function again
		return s.syncSessionEventsTx(ctx, tx, sessionID, subject, metadata, chunks, embeddings, &stats)
	})
	if err != nil {
		return SessionWriteStats{}, fmt.Errorf("events: replace session events: %w", err)
	}
	return stats, nil
}

type storedSessionRow struct {
	id         int64
	content    string
	metadata   map[string]interface{}
	chunkIndex int
	hasIndex   bool
	embBytes   int64
}

func (s *EventStore) syncSessionEventsTx(ctx context.Context, tx *sql.Tx, sessionID, subject string, metadata map[string]interface{}, chunks []string, embeddings [][]float32, stats *SessionWriteStats) error {
	// length(embedding) reads the size from the record header, not the blob,
	// so the stored vectors are never loaded here.
	rows, err := tx.QueryContext(ctx, `
		SELECT id, content, metadata, COALESCE(length(embedding), 0)
		FROM events
		WHERE `+sessionEventsWhere+`
		ORDER BY id`,
		subject, sessionID,
	)
	if err != nil {
		return fmt.Errorf("events: query session events: %w", err)
	}
	var stored []storedSessionRow
	for rows.Next() {
		var r storedSessionRow
		var metaJSON string
		if err := rows.Scan(&r.id, &r.content, &metaJSON, &r.embBytes); err != nil {
			rows.Close()
			return fmt.Errorf("events: scan session event: %w", err)
		}
		if err := json.Unmarshal([]byte(metaJSON), &r.metadata); err != nil || r.metadata == nil {
			r.metadata = map[string]interface{}{}
		}
		if idx, ok := r.metadata["chunk_index"].(float64); ok && idx >= 0 && idx == float64(int(idx)) {
			r.chunkIndex, r.hasIndex = int(idx), true
		}
		stored = append(stored, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("events: iterate session events: %w", err)
	}
	rows.Close()

	// Match stored rows to new chunks by (chunk index, text). The first row of
	// an index wins; duplicates and rows without a usable index are removed.
	byIndex := make(map[int]*storedSessionRow, len(stored))
	var toDelete []*storedSessionRow
	for i := range stored {
		r := &stored[i]
		if !r.hasIndex || r.chunkIndex >= len(chunks) || r.content != chunks[r.chunkIndex] {
			toDelete = append(toDelete, r)
			continue
		}
		if _, dup := byIndex[r.chunkIndex]; dup {
			toDelete = append(toDelete, r)
			continue
		}
		byIndex[r.chunkIndex] = r
	}

	for _, r := range toDelete {
		if err := deleteEventTx(ctx, tx, r.id, subject, r.content); err != nil {
			return err
		}
		stats.Deleted++
	}

	now := time.Now().UTC()
	for i, chunk := range chunks {
		chunkMetadata := cloneMetadata(metadata)
		chunkMetadata["chunk_index"] = i
		chunkMetadata["chunk_count"] = len(chunks)

		kept, ok := byIndex[i]
		if !ok {
			if _, err := s.insertEventTx(ctx, tx, subject, chunk, chunkMetadata, embeddings[i], now); err != nil {
				return err
			}
			stats.Inserted++
			continue
		}

		stats.Kept++
		if int64(len(embeddings[i])*4) != kept.embBytes {
			var blob []byte
			if len(embeddings[i]) > 0 {
				blob = serializeFloat32(embeddings[i])
			}
			if _, err := tx.ExecContext(ctx, `UPDATE events SET embedding = ? WHERE id = ?`, blob, kept.id); err != nil {
				return fmt.Errorf("events: update session event embedding: %w", err)
			}
			stats.EmbeddingUpdated++
		}
		if !sameStableMetadata(kept.metadata, chunkMetadata) {
			metaJSON, err := json.Marshal(chunkMetadata)
			if err != nil {
				return fmt.Errorf("events: marshal metadata: %w", err)
			}
			if _, err := tx.ExecContext(ctx, `UPDATE events SET metadata = ? WHERE id = ?`, string(metaJSON), kept.id); err != nil {
				return fmt.Errorf("events: update session event metadata: %w", err)
			}
			stats.MetadataUpdated++
		}
	}
	return nil
}

// sameStableMetadata compares two metadata maps ignoring the volatile
// session-level keys. Values are compared by their JSON encoding, so an int
// written now equals the float64 it decodes to from the stored row.
func sameStableMetadata(stored, desired map[string]interface{}) bool {
	return stableMetadataJSON(stored) == stableMetadataJSON(desired)
}

func stableMetadataJSON(m map[string]interface{}) string {
	stable := make(map[string]interface{}, len(m))
	for k, v := range m {
		if _, volatile := sessionVolatileMetadataKeys[k]; volatile {
			continue
		}
		stable[k] = v
	}
	b, err := json.Marshal(stable) // map keys are sorted
	if err != nil {
		return ""
	}
	return string(b)
}

// deleteEventTx removes one event row and its FTS entry. content must be the
// row's current text: the external-content FTS table needs it to remove the
// right terms.
func deleteEventTx(ctx context.Context, tx *sql.Tx, id int64, subject, content string) error {
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO events_fts(events_fts, rowid, subject, content)
		VALUES ('delete', ?, ?, ?)`,
		id, subject, content,
	); err != nil {
		return fmt.Errorf("events: fts delete: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM events WHERE id = ?`, id); err != nil {
		return fmt.Errorf("events: delete event: %w", err)
	}
	return nil
}
