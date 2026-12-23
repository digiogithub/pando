// Package history lets the model search and read the full history of the
// current session stored in pando.db, including messages that were compacted
// out of the active context.
package history

import (
	"context"
	"sync"
	"time"
)

// Hit is one search result.
type Hit struct {
	MessageID string
	Role      string // user | assistant | tool
	CreatedAt time.Time
	Snippet   string // highlighted excerpt, <= 300 chars
	Score     float64
	// BeforeBoundary is true when the message is older than the session's
	// current summary/checkpoint boundary (compacted out of the active context).
	BeforeBoundary bool
	// Tools lists the distinct tool names called or answered in the message.
	Tools []string
	// Offset is the rune offset, inside the message, of the chunk that matched
	// a semantic search (0 for lexical hits). Read continues from it.
	Offset int

	seq    int64 // messages rowid, for ordering inside the package
	strong bool  // matched the phrase or all terms (not only some terms)
}

// Ranking values for SearchOptions.Ranking.
const (
	RankingAuto    = "auto"    // hybrid when the session's vectors are ready, else lexical
	RankingLexical = "lexical" // FTS5 bm25 only
	RankingHybrid  = "hybrid"  // FTS5 + session-scoped vectors fused by score, recency tie-break
)

// ValidRanking reports whether r is "", auto, lexical or hybrid.
func ValidRanking(r string) bool {
	switch r {
	case "", RankingAuto, RankingLexical, RankingHybrid:
		return true
	}
	return false
}

// SearchInfo says how a search was ranked.
type SearchInfo struct {
	Ranking     string // lexical or hybrid: what actually ran
	Note        string // why hybrid was not used, when it was asked for or could have been
	LexicalHits int    // hits of the lexical leg
	Widened     bool   // the search was repeated over tool calls and results
}

// RankedSearcher is a Searcher that reports how it ranked.
type RankedSearcher interface {
	SearchRanked(ctx context.Context, sessionID, query string, opts SearchOptions) ([]Hit, SearchInfo, error)
}

// SearchAutoWidenRanked is SearchAutoWiden for any ranking. Widening is
// decided on the lexical leg: a hybrid search always has nearest neighbours,
// so "no hits" would never fire. When the widened search finds no lexical
// match either, the first (unwidened) result is kept.
func SearchAutoWidenRanked(ctx context.Context, s Searcher, sessionID, query string, opts SearchOptions) ([]Hit, SearchInfo, error) {
	rs, ok := s.(RankedSearcher)
	if !ok {
		hits, widened, err := SearchAutoWiden(ctx, s, sessionID, query, opts)
		return hits, SearchInfo{Ranking: RankingLexical, LexicalHits: len(hits), Widened: widened}, err
	}
	hits, info, err := rs.SearchRanked(ctx, sessionID, query, opts)
	if err != nil || info.LexicalHits > 0 || len(opts.Roles) > 0 || opts.ToolName != "" {
		return hits, info, err
	}
	opts.Roles = []string{"user", "assistant", "tool"}
	wHits, wInfo, err := rs.SearchRanked(ctx, sessionID, query, opts)
	if err != nil {
		return nil, wInfo, err
	}
	if wInfo.LexicalHits == 0 && len(hits) > 0 {
		return hits, info, nil
	}
	wInfo.Widened = true
	return wHits, wInfo, nil
}

// Region values restrict a search or an outline to one side of the session's
// current summary/checkpoint boundary.
const (
	RegionAll       = "all"
	RegionCompacted = "compacted" // older than the boundary, no longer in context
	RegionActive    = "active"    // from the boundary on (everything when there is none)
)

// ValidRegion reports whether r is "", all, compacted or active.
func ValidRegion(r string) bool {
	switch r {
	case "", RegionAll, RegionCompacted, RegionActive:
		return true
	}
	return false
}

// SearchOptions tunes Search.
type SearchOptions struct {
	Limit              int      // default 5, max 20
	Roles              []string // default user,assistant; "tool" includes tool calls + results
	BeforeBoundaryOnly bool     // same as Region = compacted
	Region             string   // all (default) | compacted | active
	// ToolName restricts hits to messages that call or answer this tool. When
	// Roles is empty it searches all roles, text and tool content.
	ToolName string
	// Ranking is auto (default), lexical or hybrid.
	Ranking string
}

// Excerpt is one rendered message returned by Read.
type Excerpt struct {
	MessageID string
	Role      string
	CreatedAt time.Time
	Text      string // text, tool calls (name + input), tool results; capped per message
	Truncated bool   // more text follows Offset+len(Text)
	Offset    int    // rune offset of Text inside the rendered message
	Total     int    // rune length of the whole rendered message
}

// ReadOptions tunes Read.
type ReadOptions struct {
	Direction string // around | before | after (default around); the anchor message is always included
	Limit     int    // default 7, max 30 messages
	Full      bool   // raise the per-message cap from 2000 to 12000 chars
	// Offset > 0 continues reading the anchor message from this rune offset,
	// with the full cap, and returns the anchor only (no neighbours).
	Offset int
}

// OutlineOptions tunes Outline.
type OutlineOptions struct {
	// Offset is the first entry of the page (0-based, after filtering). A
	// negative offset counts from the end: -40 is the last 40 entries.
	Offset   int
	Limit    int    // default 40, max 100
	Region   string // all (default) | compacted | active
	ToolName string // only turns that called this tool
}

// ToolCount is how many times one tool was called in a turn.
type ToolCount struct {
	Name  string
	Count int
}

// Turn is one outline entry: a user message and everything up to the next
// user message, or a summary/checkpoint message on its own.
type Turn struct {
	Index          int // absolute turn index in the session, 0-based
	MessageID      string
	CreatedAt      time.Time
	Messages       int
	UserGist       string
	AssistantGist  string // last assistant text of the turn
	Tools          []ToolCount
	BeforeBoundary bool
	Summary        bool // summary or recall checkpoint message
}

// Outline is one page of a session outline, oldest first.
type Outline struct {
	Turns      []Turn
	Total      int // entries after filtering
	Offset     int // resolved offset of the first entry
	NextOffset int // -1 when this is the last page
}

// Searcher searches and reads one session's history. The session id always
// comes from the runtime, never from the model.
type Searcher interface {
	Search(ctx context.Context, sessionID, query string, opts SearchOptions) ([]Hit, error)
	Read(ctx context.Context, sessionID, messageID string, opts ReadOptions) ([]Excerpt, error)
	Outline(ctx context.Context, sessionID string, opts OutlineOptions) (Outline, error)
}

// DefaultRoles are the roles a search covers when the caller names none.
var DefaultRoles = []string{"user", "assistant"}

// SearchAutoWiden runs Search and, when the caller chose neither roles nor a
// tool and nothing matched in user/assistant messages, repeats the search over
// tool calls and results too. widened reports that the second search ran.
func SearchAutoWiden(ctx context.Context, s Searcher, sessionID, query string, opts SearchOptions) (hits []Hit, widened bool, err error) {
	hits, err = s.Search(ctx, sessionID, query, opts)
	if err != nil || len(hits) > 0 || len(opts.Roles) > 0 || opts.ToolName != "" {
		return hits, false, err
	}
	opts.Roles = []string{"user", "assistant", "tool"}
	hits, err = s.Search(ctx, sessionID, query, opts)
	return hits, true, err
}

const (
	DefaultSearchLimit  = 5
	MaxSearchLimit      = 20
	DefaultReadLimit    = 7
	MaxReadLimit        = 30
	DefaultExcerptCap   = 2000
	FullExcerptCap      = 12000
	DefaultOutlineLimit = 40
	MaxOutlineLimit     = 100
	outlineUserGist     = 100
	outlineAssistGist   = 80
	maxSnippetChars     = 300
	maxIndexedBytes     = 32 * 1024
)

var (
	defaultMu       sync.RWMutex
	defaultSearcher Searcher
)

// Default returns the process-wide searcher (nil until the app wires it).
func Default() Searcher {
	defaultMu.RLock()
	defer defaultMu.RUnlock()
	return defaultSearcher
}

// SetDefault installs the process-wide searcher.
func SetDefault(s Searcher) {
	defaultMu.Lock()
	defer defaultMu.Unlock()
	defaultSearcher = s
}
