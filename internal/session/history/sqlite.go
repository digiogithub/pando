package history

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"github.com/digiogithub/pando/internal/db"
	"github.com/digiogithub/pando/internal/message"
)

// SQLiteSearcher implements Searcher over pando.db. The FTS index
// (message_search) is brought up to date for the session at the start of every
// Search, so a message created a moment ago is already searchable; there is no
// background debounce. Read goes straight to the messages table.
type SQLiteSearcher struct {
	conn *sql.DB
	sem  atomic.Pointer[SemanticIndex]
}

// SetSemantic attaches the semantic index used by hybrid ranking (nil detaches
// it: auto ranking is then lexical). It returns s for chaining.
func (s *SQLiteSearcher) SetSemantic(idx *SemanticIndex) *SQLiteSearcher {
	s.sem.Store(idx)
	return s
}

// Semantic returns the attached semantic index, or nil.
func (s *SQLiteSearcher) Semantic() *SemanticIndex { return s.sem.Load() }

// NewSQLiteSearcher returns a Searcher backed by conn.
func NewSQLiteSearcher(conn *sql.DB) *SQLiteSearcher { return &SQLiteSearcher{conn: conn} }

var _ Searcher = (*SQLiteSearcher)(nil)

// indexedText reports whether a message belongs in the search index. Recall
// checkpoints and harness notices are not conversation: indexing them would
// let them take result slots from the real messages.
func indexedText(role, text string) bool {
	switch role {
	case "assistant":
		return !HasTailMarker(text)
	case "user":
		return !message.IsSystemUpdateText(text)
	}
	return true
}

// Sync indexes the session's messages created or changed since the last sync.
// It is idempotent and cheap when nothing changed: the check runs read-only and
// a write transaction is opened only when a document or the high-water mark
// actually has to change. Deleted messages leave the index through a trigger on
// messages.
func (s *SQLiteSearcher) Sync(ctx context.Context, sessionID string) error {
	through := int64(-1)
	err := s.conn.QueryRowContext(ctx, `SELECT indexed_through FROM message_search_state WHERE session_id = ?`, sessionID).Scan(&through)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	rows, err := s.conn.QueryContext(ctx,
		`SELECT m.id, m.role, m.parts, m.created_at, m.updated_at, m.rowid, d.role, d.text, d.tools
FROM messages m LEFT JOIN message_search_docs d ON d.message_id = m.id
WHERE m.session_id = ? AND m.updated_at >= ?`, sessionID, through)
	if err != nil {
		return err
	}
	type row struct {
		id, role, rtext, rtools string
		created, seq            int64
		skip                    bool // not indexed: remove any existing document
	}
	var dirty []row
	maxUpdated := through
	for rows.Next() {
		var (
			id, role, parts       string
			created, updated, seq int64
			dRole, dText, dTools  sql.NullString
		)
		if err := rows.Scan(&id, &role, &parts, &created, &updated, &seq, &dRole, &dText, &dTools); err != nil {
			rows.Close()
			return err
		}
		if updated > maxUpdated {
			maxUpdated = updated
		}
		rd := renderParts(parts)
		r := row{id: id, role: role, rtext: rd.text, rtools: rd.tools, created: created, seq: seq}
		r.skip = !indexedText(role, rd.text)
		switch {
		case r.skip:
			if dRole.Valid {
				dirty = append(dirty, r)
			}
		case !dRole.Valid || dRole.String != role || dText.String != rd.text || dTools.String != rd.tools:
			dirty = append(dirty, r)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	if len(dirty) == 0 && maxUpdated == through {
		return nil
	}
	return db.RunTx(ctx, s.conn, func(tx *sql.Tx) error {
		for _, r := range dirty {
			if r.skip {
				if _, err := tx.ExecContext(ctx, `DELETE FROM message_search_docs WHERE message_id = ?`, r.id); err != nil {
					return err
				}
				continue
			}
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO message_search_docs (message_id, session_id, role, created_at, seq, text, tools)
VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(message_id) DO UPDATE SET role = excluded.role, created_at = excluded.created_at,
  seq = excluded.seq, text = excluded.text, tools = excluded.tools
WHERE message_search_docs.text <> excluded.text OR message_search_docs.tools <> excluded.tools
  OR message_search_docs.role <> excluded.role`,
				r.id, sessionID, r.role, r.created, r.seq, r.rtext, r.rtools); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx,
			`INSERT INTO message_search_state (session_id, indexed_through) VALUES (?, ?)
ON CONFLICT(session_id) DO UPDATE SET indexed_through = excluded.indexed_through`, sessionID, maxUpdated)
		return err
	})
}

var wordRe = regexp.MustCompile(`[\p{L}\p{N}_]+`)

// matchExpressions turns free text into FTS5 MATCH expressions, most precise
// first: exact phrase, all terms (prefix for >= 3 chars), any term. Tokens are
// always quoted so FTS5 operators in the query are inert.
func matchExpressions(query string) []string {
	words := wordRe.FindAllString(strings.ToLower(query), -1)
	if len(words) == 0 {
		return nil
	}
	if len(words) > 24 {
		words = words[:24]
	}
	terms := make([]string, len(words))
	for i, w := range words {
		terms[i] = `"` + w + `"`
		if len([]rune(w)) >= 3 {
			terms[i] += "*"
		}
	}
	var out []string
	if len(words) > 1 {
		out = append(out, `"`+strings.Join(words, " ")+`"`)
	}
	out = append(out, strings.Join(terms, " "))
	if len(words) > 1 {
		out = append(out, strings.Join(terms, " OR "))
	}
	return out
}

func normalizeRoles(in []string) (roles []string, withTools bool) {
	if len(in) == 0 {
		in = []string{"user", "assistant"}
	}
	seen := map[string]bool{}
	for _, r := range in {
		r = strings.ToLower(strings.TrimSpace(r))
		if r == "user" || r == "assistant" || r == "tool" {
			if !seen[r] {
				seen[r] = true
				roles = append(roles, r)
			}
		}
	}
	return roles, seen["tool"]
}

type boundary struct {
	set     bool
	created int64
	seq     int64
}

// boundary resolves where the active context starts. For a recall checkpoint
// that is the first message of its verbatim tail (those messages are still in
// context); otherwise it is the boundary message itself.
func (s *SQLiteSearcher) boundary(ctx context.Context, sessionID string) (boundary, error) {
	var b boundary
	var parts string
	err := s.conn.QueryRowContext(ctx,
		`SELECT m.created_at, m.rowid, m.parts FROM sessions s JOIN messages m ON m.id = s.summary_message_id AND m.session_id = s.id
WHERE s.id = ?`, sessionID).Scan(&b.created, &b.seq, &parts)
	if errors.Is(err, sql.ErrNoRows) {
		return boundary{}, nil
	}
	if err != nil {
		return boundary{}, err
	}
	b.set = true
	if tailID, _ := SplitTailMarker(renderParts(parts).text); tailID != "" {
		var tc, ts int64
		err := s.conn.QueryRowContext(ctx, `SELECT created_at, rowid FROM messages WHERE id = ? AND session_id = ?`,
			tailID, sessionID).Scan(&tc, &ts)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return boundary{}, err
		}
		if err == nil && (tc < b.created || (tc == b.created && ts < b.seq)) {
			b.created, b.seq = tc, ts
		}
	}
	return b, nil
}

func (b boundary) before(created, seq int64) bool {
	return b.set && (created < b.created || (created == b.created && seq < b.seq))
}

// searchParams are the validated search options.
type searchParams struct {
	limit     int
	region    string
	toolName  string
	roles     []string
	withTools bool
	ranking   string
}

func parseSearchOptions(query string, opts SearchOptions) (searchParams, []string, error) {
	var p searchParams
	exprs := matchExpressions(query)
	if len(exprs) == 0 {
		return p, nil, errors.New("query has no searchable words")
	}
	p.limit = opts.Limit
	if p.limit <= 0 {
		p.limit = DefaultSearchLimit
	}
	if p.limit > MaxSearchLimit {
		p.limit = MaxSearchLimit
	}
	p.region = opts.Region
	if opts.BeforeBoundaryOnly {
		p.region = RegionCompacted
	}
	if !ValidRegion(p.region) {
		return p, nil, fmt.Errorf("region must be all, compacted or active, got %q", opts.Region)
	}
	p.ranking = strings.ToLower(strings.TrimSpace(opts.Ranking))
	if !ValidRanking(p.ranking) {
		return p, nil, fmt.Errorf("ranking must be auto, lexical or hybrid, got %q", opts.Ranking)
	}
	p.toolName = strings.TrimSpace(opts.ToolName)
	reqRoles := opts.Roles
	if p.toolName != "" && len(reqRoles) == 0 {
		reqRoles = []string{"user", "assistant", "tool"}
	}
	p.roles, p.withTools = normalizeRoles(reqRoles)
	if len(p.roles) == 0 {
		return p, nil, errors.New("roles must contain user, assistant or tool")
	}
	if p.toolName != "" {
		p.withTools = true
	}
	return p, exprs, nil
}

// Search implements Searcher. opts.Ranking picks lexical or hybrid ranking;
// SearchRanked also reports which one ran.
func (s *SQLiteSearcher) Search(ctx context.Context, sessionID, query string, opts SearchOptions) ([]Hit, error) {
	hits, _, err := s.SearchRanked(ctx, sessionID, query, opts)
	return hits, err
}

// lexicalSearch runs the FTS5 search. With union=false it returns the hits of
// the most precise expression that matches (phrase, all terms, any term), as
// session_history always did; with union=true it appends the hits of the
// looser expressions after them, up to limit, for rank fusion.
func (s *SQLiteSearcher) lexicalSearch(ctx context.Context, sessionID string, exprs []string, p searchParams, b boundary, limit int, union bool) ([]Hit, error) {
	if p.region == RegionCompacted && !b.set {
		return nil, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(p.roles)), ",")
	sqlText := `SELECT d.message_id, d.role, d.created_at, d.seq,
  snippet(message_search, -1, '[', ']', '...', 32), bm25(message_search),
  COALESCE((SELECT group_concat(DISTINCT json_extract(j.value, '$.data.name'))
    FROM messages m, json_each(m.parts) j
    WHERE m.id = d.message_id AND json_extract(j.value, '$.type') IN ('tool_call', 'tool_result')), '')
FROM message_search JOIN message_search_docs d ON d.id = message_search.rowid
WHERE message_search MATCH ? AND d.session_id = ? AND d.role IN (` + placeholders + `)
  AND d.message_id <> COALESCE((SELECT summary_message_id FROM sessions WHERE id = d.session_id), '')`
	switch {
	case p.region == RegionCompacted:
		sqlText += ` AND (d.created_at < ? OR (d.created_at = ? AND d.seq < ?))`
	case p.region == RegionActive && b.set:
		sqlText += ` AND (d.created_at > ? OR (d.created_at = ? AND d.seq >= ?))`
	}
	if p.toolName != "" {
		sqlText += ` AND EXISTS (SELECT 1 FROM messages m, json_each(m.parts) j
  WHERE m.id = d.message_id AND json_extract(j.value, '$.type') IN ('tool_call', 'tool_result')
    AND lower(json_extract(j.value, '$.data.name')) = lower(?))`
	}
	sqlText += ` ORDER BY bm25(message_search) LIMIT ?`

	var out []Hit
	seen := map[string]bool{}
	for ei, expr := range exprs {
		// The last expression of a multi-word query matches any term: weak
		// evidence. Phrase and all-terms matches are strong.
		strong := len(exprs) == 1 || ei < len(exprs)-1
		match := expr
		if !p.withTools {
			match = "text : (" + expr + ")"
		}
		args := []any{match, sessionID}
		for _, r := range p.roles {
			args = append(args, r)
		}
		if p.region == RegionCompacted || (p.region == RegionActive && b.set) {
			args = append(args, b.created, b.created, b.seq)
		}
		if p.toolName != "" {
			args = append(args, p.toolName)
		}
		args = append(args, limit)
		hits, err := s.runSearch(ctx, sqlText, args, b)
		if err != nil {
			return nil, err
		}
		if !union {
			if len(hits) > 0 {
				return hits, nil
			}
			continue
		}
		for _, h := range hits {
			if !seen[h.MessageID] && len(out) < limit {
				seen[h.MessageID] = true
				h.strong = strong
				out = append(out, h)
			}
		}
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (s *SQLiteSearcher) runSearch(ctx context.Context, q string, args []any, b boundary) ([]Hit, error) {
	rows, err := s.conn.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var hits []Hit
	for rows.Next() {
		var (
			id, role, snip, tools string
			created, seq          int64
			rank                  float64
		)
		if err := rows.Scan(&id, &role, &created, &seq, &snip, &rank, &tools); err != nil {
			return nil, err
		}
		snip = strings.Join(strings.Fields(snip), " ")
		snip, cut := capRunes(snip, maxSnippetChars)
		if cut {
			snip += "..."
		}
		hits = append(hits, Hit{
			MessageID:      id,
			Role:           role,
			CreatedAt:      time.Unix(created, 0).UTC(),
			Snippet:        snip,
			Score:          -rank,
			BeforeBoundary: b.before(created, seq),
			Tools:          splitNames(tools),
			seq:            seq,
		})
	}
	return hits, rows.Err()
}

// Read implements Searcher: the anchor message plus its neighbours in
// created_at order, all from the given session.
func (s *SQLiteSearcher) Read(ctx context.Context, sessionID, messageID string, opts ReadOptions) ([]Excerpt, error) {
	if sessionID == "" || messageID == "" {
		return nil, errors.New("session id and message id are required")
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = DefaultReadLimit
	}
	if limit > MaxReadLimit {
		limit = MaxReadLimit
	}
	if opts.Offset < 0 {
		return nil, errors.New("offset must be >= 0")
	}
	if opts.Offset > 0 {
		// Continuation of one long message: the anchor only, full cap.
		var role, parts string
		var c int64
		err := s.conn.QueryRowContext(ctx, `SELECT role, parts, created_at FROM messages WHERE id = ? AND session_id = ?`,
			messageID, sessionID).Scan(&role, &parts, &c)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("message %q not found in this session", messageID)
		}
		if err != nil {
			return nil, err
		}
		ex := excerptAt(messageID, role, parts, c, opts.Offset, FullExcerptCap)
		if opts.Offset >= ex.Total {
			return nil, fmt.Errorf("offset %d is past the end of message %q (%d chars)", opts.Offset, messageID, ex.Total)
		}
		return []Excerpt{ex}, nil
	}
	var created, seq int64
	err := s.conn.QueryRowContext(ctx, `SELECT created_at, rowid FROM messages WHERE id = ? AND session_id = ?`,
		messageID, sessionID).Scan(&created, &seq)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("message %q not found in this session", messageID)
	}
	if err != nil {
		return nil, err
	}
	nBefore, nAfter := 0, 0
	switch strings.ToLower(opts.Direction) {
	case "", "around":
		nBefore = (limit - 1) / 2
		nAfter = limit - 1 - nBefore
	case "before":
		nBefore = limit - 1
	case "after":
		nAfter = limit - 1
	default:
		return nil, fmt.Errorf("direction must be around, before or after, got %q", opts.Direction)
	}

	const cols = `id, role, parts, created_at`
	var all []Excerpt
	add := func(rows *sql.Rows) ([]Excerpt, error) {
		defer rows.Close()
		var out []Excerpt
		for rows.Next() {
			var id, role, parts string
			var c int64
			if err := rows.Scan(&id, &role, &parts, &c); err != nil {
				return nil, err
			}
			out = append(out, excerptFor(id, role, parts, c, opts.Full))
		}
		return out, rows.Err()
	}
	if nBefore > 0 {
		rows, err := s.conn.QueryContext(ctx, `SELECT `+cols+` FROM messages WHERE session_id = ?
AND (created_at < ? OR (created_at = ? AND rowid < ?)) ORDER BY created_at DESC, rowid DESC LIMIT ?`,
			sessionID, created, created, seq, nBefore)
		if err != nil {
			return nil, err
		}
		prev, err := add(rows)
		if err != nil {
			return nil, err
		}
		for i := len(prev) - 1; i >= 0; i-- {
			all = append(all, prev[i])
		}
	}
	rows, err := s.conn.QueryContext(ctx, `SELECT `+cols+` FROM messages WHERE id = ? AND session_id = ?`, messageID, sessionID)
	if err != nil {
		return nil, err
	}
	anchor, err := add(rows)
	if err != nil {
		return nil, err
	}
	all = append(all, anchor...)
	if nAfter > 0 {
		rows, err := s.conn.QueryContext(ctx, `SELECT `+cols+` FROM messages WHERE session_id = ?
AND (created_at > ? OR (created_at = ? AND rowid > ?)) ORDER BY created_at ASC, rowid ASC LIMIT ?`,
			sessionID, created, created, seq, nAfter)
		if err != nil {
			return nil, err
		}
		next, err := add(rows)
		if err != nil {
			return nil, err
		}
		all = append(all, next...)
	}
	return all, nil
}

func excerptFor(id, role, parts string, created int64, full bool) Excerpt {
	limit := DefaultExcerptCap
	if full {
		limit = FullExcerptCap
	}
	return excerptAt(id, role, parts, created, 0, limit)
}

// excerptAt renders the message and returns at most limit runes starting at
// rune offset off.
func excerptAt(id, role, parts string, created int64, off, limit int) Excerpt {
	r := []rune(renderParts(parts).full)
	ex := Excerpt{MessageID: id, Role: role, CreatedAt: time.Unix(created, 0).UTC(), Offset: off, Total: len(r)}
	if off >= len(r) {
		return ex
	}
	end := off + limit
	if end >= len(r) {
		end = len(r)
	} else {
		ex.Truncated = true
	}
	ex.Text = string(r[off:end])
	return ex
}

func splitNames(s string) []string {
	if s == "" {
		return nil
	}
	var out []string
	for _, n := range strings.Split(s, ",") {
		if n = strings.TrimSpace(n); n != "" {
			out = append(out, n)
		}
	}
	return out
}
