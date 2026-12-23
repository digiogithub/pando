package tools

import (
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"time"

	"github.com/digiogithub/pando/internal/db"
	"github.com/digiogithub/pando/internal/logging"
)

// Durable tool output store.
//
// Auto-cached tool outputs (see InterceptToolResponse) reach the conversation
// only as a preview; the full text lives in the session's in-memory LRU. That
// LRU is lost on restart and evicts under memory pressure, so every auto-cached
// output is also written to the tool_output_store table, keyed by cache_id and
// session_id. SessionCache.GetPage / SearchInCache reload an entry from the
// store when the LRU misses, and the LRU stays the hot cache.
//
// Redaction: tool results are stored in messages exactly as the tool returned
// them (no internal/redact pass, no per-tool "sensitive" flag exists), so the
// store keeps the same bytes. cache_read therefore returns what the model would
// have received without auto-caching, nothing more.
//
// Retention:
//   - deleting a session deletes its rows (trigger on sessions, migration
//     20261223000001_add_tool_output_store.sql);
//   - per session, the oldest rows go once the session's stored (compressed)
//     bytes pass ToolOutputSessionCapBytes;
//   - across sessions, the oldest rows go once the table passes
//     ToolOutputGlobalCapBytes (sub-agent sessions, which are not rows of
//     sessions, age out this way).
const (
	// ToolOutputSessionCapBytes caps the stored (compressed) bytes kept per session.
	ToolOutputSessionCapBytes int64 = 64 * 1024 * 1024
	// ToolOutputGlobalCapBytes caps the stored (compressed) bytes of the whole table.
	ToolOutputGlobalCapBytes int64 = 512 * 1024 * 1024
	// toolOutputCompressMinBytes is the size below which content is stored raw.
	toolOutputCompressMinBytes = 1024
	// toolOutputStoreTimeout bounds one save or load.
	toolOutputStoreTimeout = 10 * time.Second

	toolOutputCodecRaw  = "raw"
	toolOutputCodecGzip = "gzip"
)

// ToolOutputRecord is one durable tool output.
type ToolOutputRecord struct {
	CacheID    string
	SessionID  string
	ToolCallID string
	ToolName   string
	Content    string
	CreatedAt  time.Time
}

// ToolOutputStore persists full tool outputs beyond the in-memory cache.
type ToolOutputStore interface {
	Save(ctx context.Context, rec ToolOutputRecord) error
	// Load returns the output stored under cacheID for sessionID; found is
	// false when there is none (never stored, trimmed or session deleted).
	Load(ctx context.Context, sessionID, cacheID string) (rec ToolOutputRecord, found bool, err error)
	DeleteSession(ctx context.Context, sessionID string) error
}

var toolOutputStore atomic.Pointer[ToolOutputStore]

// SetToolOutputStore installs the durable store used by every session cache.
// nil disables persistence (the LRU alone, as before).
func SetToolOutputStore(s ToolOutputStore) {
	if s == nil {
		toolOutputStore.Store(nil)
		return
	}
	toolOutputStore.Store(&s)
}

func currentToolOutputStore() ToolOutputStore {
	if p := toolOutputStore.Load(); p != nil {
		return *p
	}
	return nil
}

// SQLToolOutputStore is the SQLite ToolOutputStore (table tool_output_store).
type SQLToolOutputStore struct {
	conn       *sql.DB
	sessionCap int64
	globalCap  int64
}

// NewSQLToolOutputStore returns a store over conn with the default caps.
func NewSQLToolOutputStore(conn *sql.DB) *SQLToolOutputStore {
	return &SQLToolOutputStore{conn: conn, sessionCap: ToolOutputSessionCapBytes, globalCap: ToolOutputGlobalCapBytes}
}

// WithCaps overrides the per-session and global caps (tests).
func (s *SQLToolOutputStore) WithCaps(sessionCap, globalCap int64) *SQLToolOutputStore {
	s.sessionCap, s.globalCap = sessionCap, globalCap
	return s
}

// Save compresses and writes rec, then trims the session and the table to
// their caps, all in one transaction. An output larger than the session cap
// once encoded is not stored.
func (s *SQLToolOutputStore) Save(ctx context.Context, rec ToolOutputRecord) error {
	codec, blob, err := encodeToolOutput(rec.Content)
	if err != nil {
		return err
	}
	if int64(len(blob)) > s.sessionCap {
		return fmt.Errorf("tool output %s too large to persist: %d bytes stored > %d cap", rec.CacheID, len(blob), s.sessionCap)
	}
	created := rec.CreatedAt
	if created.IsZero() {
		created = time.Now()
	}
	row := db.ToolOutput{
		CacheID:     rec.CacheID,
		SessionID:   rec.SessionID,
		ToolCallID:  rec.ToolCallID,
		ToolName:    rec.ToolName,
		Codec:       codec,
		RawBytes:    int64(len(rec.Content)),
		StoredBytes: int64(len(blob)),
		TotalLines:  int64(strings.Count(rec.Content, "\n") + 1),
		Content:     blob,
		CreatedAt:   created.UnixMilli(),
	}
	return db.RunTx(ctx, s.conn, func(tx *sql.Tx) error {
		q := db.New(tx)
		if err := q.InsertToolOutput(ctx, row); err != nil {
			return err
		}
		if _, err := q.TrimSessionToolOutputs(ctx, rec.SessionID, s.sessionCap); err != nil {
			return err
		}
		_, err := q.TrimToolOutputs(ctx, s.globalCap)
		return err
	})
}

// Load reads and decodes the output stored under cacheID for sessionID.
func (s *SQLToolOutputStore) Load(ctx context.Context, sessionID, cacheID string) (ToolOutputRecord, bool, error) {
	row, found, err := db.New(s.conn).GetToolOutput(ctx, sessionID, cacheID)
	if err != nil || !found {
		return ToolOutputRecord{}, false, err
	}
	content, err := decodeToolOutput(row.Codec, row.Content)
	if err != nil {
		return ToolOutputRecord{}, false, fmt.Errorf("decode tool output %s: %w", cacheID, err)
	}
	return ToolOutputRecord{
		CacheID:    row.CacheID,
		SessionID:  row.SessionID,
		ToolCallID: row.ToolCallID,
		ToolName:   row.ToolName,
		Content:    content,
		CreatedAt:  time.UnixMilli(row.CreatedAt),
	}, true, nil
}

// DeleteSession removes every stored output of sessionID.
func (s *SQLToolOutputStore) DeleteSession(ctx context.Context, sessionID string) error {
	return db.RunTx(ctx, s.conn, func(tx *sql.Tx) error {
		return db.New(tx).DeleteSessionToolOutputs(ctx, sessionID)
	})
}

func encodeToolOutput(content string) (string, []byte, error) {
	if len(content) < toolOutputCompressMinBytes {
		return toolOutputCodecRaw, []byte(content), nil
	}
	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
	if err != nil {
		return "", nil, err
	}
	if _, err := io.WriteString(zw, content); err != nil {
		return "", nil, err
	}
	if err := zw.Close(); err != nil {
		return "", nil, err
	}
	if buf.Len() >= len(content) {
		return toolOutputCodecRaw, []byte(content), nil
	}
	return toolOutputCodecGzip, buf.Bytes(), nil
}

func decodeToolOutput(codec string, blob []byte) (string, error) {
	switch codec {
	case toolOutputCodecRaw, "":
		return string(blob), nil
	case toolOutputCodecGzip:
		zr, err := gzip.NewReader(bytes.NewReader(blob))
		if err != nil {
			return "", err
		}
		defer zr.Close()
		out, err := io.ReadAll(zr)
		if err != nil {
			return "", err
		}
		return string(out), nil
	default:
		return "", fmt.Errorf("unknown codec %q", codec)
	}
}

// persistToolOutput writes an auto-cached output to the durable store, if one
// is installed. Failures are logged: the LRU copy still serves this process.
func persistToolOutput(cache *SessionCache, cacheID, toolCallID, toolName, content string) {
	st := currentToolOutputStore()
	if st == nil || cache == nil || cache.sessionID == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), toolOutputStoreTimeout)
	defer cancel()
	err := st.Save(ctx, ToolOutputRecord{
		CacheID:    cacheID,
		SessionID:  cache.sessionID,
		ToolCallID: toolCallID,
		ToolName:   toolName,
		Content:    content,
		CreatedAt:  time.Now(),
	})
	if err != nil {
		logging.Warn("tool output not persisted", "cache_id", cacheID, "session_id", cache.sessionID, "error", err)
	}
}

// ensureLoaded puts cacheID back into the LRU from the durable store when it is
// missing (restart, eviction). It is a no-op when the entry is in memory, no
// store is installed, or the store does not have it.
func (c *SessionCache) ensureLoaded(cacheID string) {
	c.mu.RLock()
	_, ok := c.entries[cacheID]
	c.mu.RUnlock()
	if ok {
		return
	}
	st := currentToolOutputStore()
	if st == nil || c.sessionID == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), toolOutputStoreTimeout)
	defer cancel()
	rec, found, err := st.Load(ctx, c.sessionID, cacheID)
	if err != nil {
		logging.Warn("tool output not reloaded", "cache_id", cacheID, "session_id", c.sessionID, "error", err)
		return
	}
	if !found {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.entries[cacheID]; ok {
		return
	}
	c.insertLocked(cacheID, rec.ToolCallID, rec.ToolName, rec.Content, rec.CreatedAt)
}
