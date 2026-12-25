package rag

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/digiogithub/pando/internal/rag/events"
)

// Bounds on the text a hybrid hit carries, in runes. Session events can hold
// whole conversation turns, so they get an excerpt; code hits only need
// enough to recognise the symbol.
const (
	hybridEventExcerptRunes = 600
	hybridCodeSnippetRunes  = 400
	hybridLegErrorRunes     = 200
)

type HybridSearchResult struct {
	Source  string `json:"source"`
	Title   string `json:"title,omitempty"`
	Path    string `json:"path,omitempty"`
	Content string `json:"content"`
	// Score is the reciprocal rank fusion score across legs. Legs score on
	// different scales, so their raw scores are never compared.
	Score      float64                `json:"score"`
	Rank       int                    `json:"rank"`
	Metadata   map[string]interface{} `json:"metadata,omitempty"`
	SessionID  string                 `json:"session_id,omitempty"`
	ProjectID  string                 `json:"project_id,omitempty"`
	FilePath   string                 `json:"file_path,omitempty"`
	SymbolName string                 `json:"symbol_name,omitempty"`
	// EventID and EventAt identify a session hit; its metadata map is not
	// returned (it is bulky and the ids are what a caller needs).
	EventID int64  `json:"event_id,omitempty"`
	EventAt string `json:"event_at,omitempty"`
	// Truncated reports that Content is an excerpt of a longer text.
	Truncated bool `json:"truncated,omitempty"`
}

type HybridSearchOptions struct {
	Query           string
	Limit           int
	ProjectIDs      []string
	IncludeKB       bool
	IncludeSessions bool
	IncludeCode     bool
}

// HybridSearchResponse is the fused result plus notes about legs that failed
// or were skipped.
type HybridSearchResponse struct {
	Results []HybridSearchResult
	Notes   []string
}

// hybridLeg is one retriever. It returns its hits best first (key identifies
// an item for fusion) plus notes about partial failures inside the leg.
type hybridLeg struct {
	name   string
	search func(ctx context.Context, limit int) ([]keyedHybridHit, []string, error)
}

type keyedHybridHit struct {
	key string
	hit HybridSearchResult
}

// HybridSearch searches the knowledge base, session events and code projects
// concurrently and fuses their rankings with reciprocal rank fusion. A failing
// leg is skipped; an error is returned only when every leg failed.
func (s *RemembrancesService) HybridSearch(ctx context.Context, opts HybridSearchOptions) ([]HybridSearchResult, error) {
	resp, err := s.HybridSearchWithNotes(ctx, opts)
	if err != nil {
		return nil, err
	}
	return resp.Results, nil
}

// HybridSearchWithNotes is HybridSearch that also reports which legs failed.
func (s *RemembrancesService) HybridSearchWithNotes(ctx context.Context, opts HybridSearchOptions) (HybridSearchResponse, error) {
	if opts.Limit <= 0 {
		opts.Limit = 10
	}
	if !opts.IncludeKB && !opts.IncludeSessions && !opts.IncludeCode {
		opts.IncludeKB = true
		opts.IncludeSessions = true
		opts.IncludeCode = true
	}
	hits, notes, err := fuseHybridLegs(ctx, s.hybridLegs(opts), opts.Limit)
	if err != nil {
		return HybridSearchResponse{Notes: notes}, err
	}
	return toHybridResponse(hits, notes), nil
}

func (s *RemembrancesService) hybridLegs(opts HybridSearchOptions) []hybridLeg {
	var legs []hybridLeg
	query := opts.Query
	if opts.IncludeKB && s.KB != nil {
		store := s.KB
		legs = append(legs, hybridLeg{name: "kb", search: func(ctx context.Context, limit int) ([]keyedHybridHit, []string, error) {
			results, err := store.SearchDocuments(ctx, query, limit)
			if err != nil {
				return nil, nil, err
			}
			out := make([]keyedHybridHit, 0, len(results))
			for _, r := range results {
				out = append(out, keyedHybridHit{key: "doc:" + r.Document.FilePath, hit: HybridSearchResult{
					Source:   "kb",
					Title:    r.Document.FilePath,
					Path:     r.Document.FilePath,
					Content:  r.ChunkContent,
					Metadata: r.Document.Metadata,
					FilePath: r.Document.FilePath,
				}})
			}
			return out, nil, nil
		}})
	}
	if opts.IncludeSessions && s.Events != nil {
		store := s.Events
		legs = append(legs, hybridLeg{name: "sessions", search: func(ctx context.Context, limit int) ([]keyedHybridHit, []string, error) {
			results, err := store.SearchEvents(ctx, events.SearchOptions{Query: query, Subject: "session", Limit: limit})
			if err != nil {
				return nil, nil, err
			}
			out := make([]keyedHybridHit, 0, len(results))
			for _, r := range results {
				out = append(out, keyedHybridHit{key: fmt.Sprintf("event:%d", r.Event.ID), hit: eventHybridHit(r.Event)})
			}
			return out, nil, nil
		}})
	}
	if opts.IncludeCode && s.Code != nil && len(opts.ProjectIDs) > 0 {
		indexer := s.Code
		projects := make([]hybridLeg, 0, len(opts.ProjectIDs))
		for _, projectID := range opts.ProjectIDs {
			projects = append(projects, hybridLeg{name: "code project " + projectID, search: func(ctx context.Context, limit int) ([]keyedHybridHit, []string, error) {
				results, err := indexer.HybridSearch(ctx, projectID, query, limit, nil, nil)
				if err != nil {
					return nil, nil, err
				}
				out := make([]keyedHybridHit, 0, len(results))
				for _, r := range results {
					sym := r.Symbol
					if sym == nil {
						continue
					}
					content, truncated := codeSnippet(sym.DocString, sym.Signature, sym.SourceCode)
					out = append(out, keyedHybridHit{
						key: fmt.Sprintf("code:%s:%s:%d:%s", sym.ProjectID, sym.FilePath, sym.StartLine, sym.NamePath),
						hit: HybridSearchResult{
							Source:     "code",
							Title:      sym.NamePath,
							Path:       sym.FilePath,
							Content:    content,
							Truncated:  truncated,
							ProjectID:  sym.ProjectID,
							FilePath:   sym.FilePath,
							SymbolName: sym.NamePath,
							Metadata: map[string]interface{}{
								"language":    sym.Language,
								"symbol_type": sym.SymbolType,
								"start_line":  sym.StartLine,
								"end_line":    sym.EndLine,
							},
						},
					})
				}
				return out, nil, nil
			}})
		}
		legs = append(legs, mergedCodeLeg(projects))
	}
	return legs
}

// mergedCodeLeg searches every code project and fuses them into ONE ranked
// code list, as memory_search does, so passing many projects does not give
// code more top slots than the other sources. A failing project becomes a
// note; the leg fails only when every project failed.
func mergedCodeLeg(projects []hybridLeg) hybridLeg {
	return hybridLeg{name: "code", search: func(ctx context.Context, limit int) ([]keyedHybridHit, []string, error) {
		return fuseHybridLegs(ctx, projects, limit)
	}}
}

// eventHybridHit projects a session event to a bounded hit: an excerpt of
// its content and its identifiers, without the metadata map.
func eventHybridHit(ev events.Event) HybridSearchResult {
	content, truncated := excerpt(ev.Content, hybridEventExcerptRunes)
	item := HybridSearchResult{
		Source:    "session",
		Title:     ev.Subject,
		Content:   content,
		Truncated: truncated,
		EventID:   ev.ID,
	}
	if !ev.EventAt.IsZero() {
		item.EventAt = ev.EventAt.UTC().Format(time.RFC3339)
	}
	if sessionID, ok := ev.Metadata["session_id"].(string); ok {
		item.SessionID = sessionID
	}
	return item
}

// codeSnippet picks the most useful short text for a code hit: its doc
// string, else its signature, else the first non-blank line of its source.
func codeSnippet(docString, signature, source string) (string, bool) {
	if s := strings.TrimSpace(docString); s != "" {
		return excerpt(s, hybridCodeSnippetRunes)
	}
	if s := strings.TrimSpace(signature); s != "" {
		return excerpt(s, hybridCodeSnippetRunes)
	}
	for _, line := range strings.Split(source, "\n") {
		if s := strings.TrimSpace(line); s != "" {
			return excerpt(s, hybridCodeSnippetRunes)
		}
	}
	return "", false
}

// excerpt collapses whitespace runs and caps s at maxRunes runes (an ellipsis is
// appended when cut). It reports whether s was cut.
func excerpt(s string, maxRunes int) (string, bool) {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) <= maxRunes {
		return s, false
	}
	return string(r[:maxRunes-1]) + "…", true
}

// fuseHybridLegs runs legs concurrently, turns failures into notes and fuses
// the surviving ranked lists with reciprocal rank fusion, keeping the first
// limit hits. It returns an error only when every leg failed.
func fuseHybridLegs(ctx context.Context, legs []hybridLeg, limit int) ([]keyedHybridHit, []string, error) {
	lists := make([][]keyedHybridHit, len(legs))
	legNotes := make([][]string, len(legs))
	errs := make([]error, len(legs))
	var wg sync.WaitGroup
	for i, leg := range legs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				if r := recover(); r != nil {
					errs[i] = fmt.Errorf("panic: %v", r)
				}
			}()
			lists[i], legNotes[i], errs[i] = leg.search(ctx, limit)
		}()
	}
	wg.Wait()

	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}

	var notes []string
	failed := 0
	var firstErr error
	for i, err := range errs {
		notes = append(notes, legNotes[i]...)
		if err == nil {
			continue
		}
		failed++
		if firstErr == nil {
			firstErr = fmt.Errorf("%s: %w", legs[i].name, err)
		}
		msg := []rune(err.Error())
		if len(msg) > hybridLegErrorRunes {
			msg = append(msg[:hybridLegErrorRunes-1], '…')
		}
		notes = append(notes, fmt.Sprintf("%s failed: %s", legs[i].name, string(msg)))
	}
	if len(legs) > 0 && failed == len(legs) {
		return nil, notes, fmt.Errorf("every hybrid search leg failed: %w", firstErr)
	}

	keys := make([][]string, len(lists))
	byKey := make(map[string]HybridSearchResult)
	for i, list := range lists {
		keys[i] = make([]string, 0, len(list))
		for _, h := range list {
			keys[i] = append(keys[i], h.key)
			if _, ok := byKey[h.key]; !ok {
				byKey[h.key] = h.hit
			}
		}
	}
	fused := FuseRRF(keys, RRFK)
	if len(fused) > limit {
		fused = fused[:limit]
	}
	out := make([]keyedHybridHit, 0, len(fused))
	for _, f := range fused {
		hit := byKey[f.Key]
		hit.Score = f.Score
		out = append(out, keyedHybridHit{key: f.Key, hit: hit})
	}
	return out, notes, nil
}

// toHybridResponse numbers the fused hits for the public result.
func toHybridResponse(hits []keyedHybridHit, notes []string) HybridSearchResponse {
	resp := HybridSearchResponse{Results: make([]HybridSearchResult, 0, len(hits)), Notes: notes}
	for i, h := range hits {
		h.hit.Rank = i + 1
		resp.Results = append(resp.Results, h.hit)
	}
	return resp
}
