package history

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// Scope values select which sessions of the current session tree a
// session_history call covers. Unrelated sessions are never reachable: the
// tree always starts at the runtime's session.
const (
	ScopeSession   = "session"   // the current session only (default)
	ScopeSubagents = "subagents" // the child sessions of the current one, recursively
	ScopeAll       = "all"       // the current session plus its child sessions
)

// Limits of a subagents/all scope: how deep the child tree is followed and how
// many child sessions are covered (newest kept when there are more).
const (
	MaxScopeDepth    = 3
	MaxScopeSessions = 40
)

// ValidScope reports whether s is "", session, subagents or all.
func ValidScope(s string) bool {
	switch s {
	case "", ScopeSession, ScopeSubagents, ScopeAll:
		return true
	}
	return false
}

// SessionRef is one session covered by a scope.
type SessionRef struct {
	ID       string
	Title    string
	ParentID string // "" for the current (root) session
	Depth    int    // 0 = current session, 1 = its child, ...
}

// SessionTree is implemented by searchers that can follow child sessions
// (subagent transcripts) of a session.
type SessionTree interface {
	// Descendants lists the child sessions of sessionID, recursively up to
	// maxDepth levels, oldest first, at most maxSessions of them (the newest).
	Descendants(ctx context.Context, sessionID string, maxDepth, maxSessions int) ([]SessionRef, error)
	// MessageSession returns the id of the session that holds messageID, or ""
	// when there is no such message.
	MessageSession(ctx context.Context, messageID string) (string, error)
}

// ResolveScope returns the sessions a scope covers, the current session first
// for ScopeAll. ScopeSubagents may return no session (no subagent ran yet).
func ResolveScope(ctx context.Context, s Searcher, sessionID, scope string) ([]SessionRef, error) {
	if sessionID == "" {
		return nil, errors.New("session id is required")
	}
	if !ValidScope(scope) {
		return nil, fmt.Errorf("scope must be session, subagents or all, got %q", scope)
	}
	self := SessionRef{ID: sessionID}
	if scope == "" || scope == ScopeSession {
		return []SessionRef{self}, nil
	}
	tree, ok := s.(SessionTree)
	if !ok {
		return nil, errors.New("subagent transcripts are not available in this runtime")
	}
	kids, err := tree.Descendants(ctx, sessionID, MaxScopeDepth, MaxScopeSessions)
	if err != nil {
		return nil, err
	}
	if scope == ScopeSubagents {
		return kids, nil
	}
	return append([]SessionRef{self}, kids...), nil
}

// ScopedHit is a search hit and the session it comes from.
type ScopedHit struct {
	Hit
	Session SessionRef
}

// SearchScoped searches every session in refs and merges the hits. Each
// session is ranked on its own (bm25 statistics and the fused hybrid scores
// are only comparable inside one session), so the merge interleaves the
// per-session rankings: every session's best hit first, then every second
// best, and so on; within one rank position the higher score wins, then the
// order of refs. Widening to tool calls and results happens for all sessions
// together, only when no session has a lexical match in user/assistant text.
func SearchScoped(ctx context.Context, s Searcher, refs []SessionRef, query string, opts SearchOptions) ([]ScopedHit, SearchInfo, error) {
	limit := opts.Limit
	if limit <= 0 {
		limit = DefaultSearchLimit
	}
	if limit > MaxSearchLimit {
		limit = MaxSearchLimit
	}
	opts.Limit = limit
	hits, info, err := searchSessions(ctx, s, refs, query, opts)
	if err != nil || info.LexicalHits > 0 || len(opts.Roles) > 0 || opts.ToolName != "" {
		return hits, info, err
	}
	opts.Roles = []string{"user", "assistant", "tool"}
	wHits, wInfo, err := searchSessions(ctx, s, refs, query, opts)
	if err != nil {
		return nil, wInfo, err
	}
	if wInfo.LexicalHits == 0 && len(hits) > 0 {
		return hits, info, nil
	}
	wInfo.Widened = true
	return wHits, wInfo, nil
}

func searchSessions(ctx context.Context, s Searcher, refs []SessionRef, query string, opts SearchOptions) ([]ScopedHit, SearchInfo, error) {
	type ranked struct {
		ScopedHit
		rank, ref int
	}
	var all []ranked
	var info SearchInfo
	rankings := map[string]bool{}
	notes := map[string]bool{}
	var noteOrder []string
	for ri, ref := range refs {
		var (
			hits []Hit
			si   SearchInfo
			err  error
		)
		if rs, ok := s.(RankedSearcher); ok {
			hits, si, err = rs.SearchRanked(ctx, ref.ID, query, opts)
		} else {
			hits, err = s.Search(ctx, ref.ID, query, opts)
			si = SearchInfo{Ranking: RankingLexical, LexicalHits: len(hits)}
		}
		if err != nil {
			return nil, info, fmt.Errorf("session %s: %w", ref.ID, err)
		}
		info.LexicalHits += si.LexicalHits
		if si.Ranking != "" {
			rankings[si.Ranking] = true
		}
		if si.Note != "" && !notes[si.Note] {
			notes[si.Note] = true
			noteOrder = append(noteOrder, si.Note)
		}
		for i, h := range hits {
			all = append(all, ranked{ScopedHit: ScopedHit{Hit: h, Session: ref}, rank: i, ref: ri})
		}
	}
	switch {
	case len(rankings) > 1:
		info.Ranking = "mixed"
	case rankings[RankingHybrid]:
		info.Ranking = RankingHybrid
	default:
		info.Ranking = RankingLexical
	}
	info.Note = strings.Join(noteOrder, "; ")
	sort.SliceStable(all, func(i, j int) bool {
		a, b := all[i], all[j]
		if a.rank != b.rank {
			return a.rank < b.rank
		}
		if a.Score != b.Score {
			return a.Score > b.Score
		}
		return a.ref < b.ref
	})
	if len(all) > opts.Limit {
		all = all[:opts.Limit]
	}
	out := make([]ScopedHit, len(all))
	for i, r := range all {
		out[i] = r.ScopedHit
	}
	return out, info, nil
}

// LocateMessage returns the session of refs that holds messageID. It fails
// when the message belongs to no session of the scope.
func LocateMessage(ctx context.Context, s Searcher, refs []SessionRef, messageID string) (SessionRef, error) {
	tree, ok := s.(SessionTree)
	if !ok {
		return SessionRef{}, errors.New("subagent transcripts are not available in this runtime")
	}
	sid, err := tree.MessageSession(ctx, messageID)
	if err != nil {
		return SessionRef{}, err
	}
	for _, r := range refs {
		if r.ID == sid && sid != "" {
			return r, nil
		}
	}
	return SessionRef{}, fmt.Errorf("message %q not found in this session or its subagent sessions", messageID)
}

// Descendants implements SessionTree. Title-generation sessions are skipped:
// they are not subagent work.
func (s *SQLiteSearcher) Descendants(ctx context.Context, sessionID string, maxDepth, maxSessions int) ([]SessionRef, error) {
	if sessionID == "" {
		return nil, errors.New("session id is required")
	}
	if maxDepth <= 0 {
		maxDepth = MaxScopeDepth
	}
	if maxSessions <= 0 {
		maxSessions = MaxScopeSessions
	}
	// The depth bound also stops a (corrupt) parent cycle.
	rows, err := s.conn.QueryContext(ctx, `WITH RECURSIVE tree(id, parent, title, depth, created, rid) AS (
  SELECT id, parent_session_id, title, 1, created_at, rowid FROM sessions
  WHERE parent_session_id = ? AND id <> ?
  UNION ALL
  SELECT c.id, c.parent_session_id, c.title, t.depth + 1, c.created_at, c.rowid
  FROM sessions c JOIN tree t ON c.parent_session_id = t.id
  WHERE t.depth < ? AND c.id <> ?
)
SELECT id, parent, title, depth FROM (
  SELECT id, COALESCE(parent, '') AS parent, title, MIN(depth) AS depth, created, rid FROM tree
  WHERE id NOT LIKE 'title-%'
  GROUP BY id
  ORDER BY created DESC, rid DESC
  LIMIT ?
) ORDER BY created ASC, rid ASC`, sessionID, sessionID, maxDepth, sessionID, maxSessions)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SessionRef
	for rows.Next() {
		var r SessionRef
		if err := rows.Scan(&r.ID, &r.ParentID, &r.Title, &r.Depth); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// MessageSession implements SessionTree.
func (s *SQLiteSearcher) MessageSession(ctx context.Context, messageID string) (string, error) {
	var sid string
	err := s.conn.QueryRowContext(ctx, `SELECT session_id FROM messages WHERE id = ?`, messageID).Scan(&sid)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return sid, err
}

var _ SessionTree = (*SQLiteSearcher)(nil)
