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
}

// SearchOptions tunes Search.
type SearchOptions struct {
	Limit              int      // default 5, max 20
	Roles              []string // default user,assistant; "tool" includes tool calls + results
	BeforeBoundaryOnly bool
}

// Excerpt is one rendered message returned by Read.
type Excerpt struct {
	MessageID string
	Role      string
	CreatedAt time.Time
	Text      string // text, tool calls (name + input), tool results; capped per message
	Truncated bool
}

// ReadOptions tunes Read.
type ReadOptions struct {
	Direction string // around | before | after (default around); the anchor message is always included
	Limit     int    // default 7, max 30 messages
	Full      bool   // raise the per-message cap from 2000 to 12000 chars
}

// Searcher searches and reads one session's history. The session id always
// comes from the runtime, never from the model.
type Searcher interface {
	Search(ctx context.Context, sessionID, query string, opts SearchOptions) ([]Hit, error)
	Read(ctx context.Context, sessionID, messageID string, opts ReadOptions) ([]Excerpt, error)
}

const (
	DefaultSearchLimit = 5
	MaxSearchLimit     = 20
	DefaultReadLimit   = 7
	MaxReadLimit       = 30
	DefaultExcerptCap  = 2000
	FullExcerptCap     = 12000
	maxSnippetChars    = 300
	maxIndexedBytes    = 32 * 1024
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
