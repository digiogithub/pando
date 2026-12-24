package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/rag"
	"github.com/digiogithub/pando/internal/rag/code"
	"github.com/digiogithub/pando/internal/rag/events"
	"github.com/digiogithub/pando/internal/rag/kb"
)

const (
	// MemorySearchToolName is the single model-facing recall tool. It runs the
	// knowledge base, key-based memories, stored events and the code index in
	// parallel and fuses their rankings with RRF.
	MemorySearchToolName = "memory_search"

	memorySourceKB       = "kb"
	memorySourceMemories = "memories"
	memorySourceEvents   = "events"
	memorySourceCode     = "code"

	memorySearchDefaultLimit = 10
	memorySearchMaxLimit     = 30
	memorySnippetChars       = 400
)

// memorySourceOrder is the fixed order sources are listed, run and fused in.
var memorySourceOrder = []string{memorySourceKB, memorySourceMemories, memorySourceEvents, memorySourceCode}

// memorySearchLegacyNames are the recall tools memory_search supersedes. They
// stay registered (deferred, reachable through tool_search) and their names
// are aliases of memory_search: a call made under one of them runs the legacy
// implementation with its own schema and output, so replayed sessions and
// models that remember the old names keep working.
var memorySearchLegacyNames = []string{
	kbSearchDocumentsToolName,
	hybridSearchRemembrancesToolName,
	searchEventsToolName,
	recallToolName,
}

// memoryHit is one result of a single source, normalised for fusion.
type memoryHit struct {
	// Key identifies the underlying item across sources: a memory is also a
	// KB document, so both legs report it under the same "doc:" key and RRF
	// rewards the agreement instead of listing it twice.
	Key      string
	Source   string
	Title    string
	Snippet  string
	Date     string
	Tags     []string
	sources  []string
	fusedRRF float64
}

// memorySearchQuery is what every leg receives.
type memorySearchQuery struct {
	Query      string
	Limit      int
	PathPrefix string
	Tags       []string
	ProjectIDs []string
}

// memoryLeg searches one source and returns its hits best first.
type memoryLeg func(ctx context.Context, q memorySearchQuery) ([]memoryHit, error)

// errNoCodeProject marks a code leg with nothing to search; it is reported as
// a note, not a failure.
var errNoCodeProject = errors.New("no indexed code project for the working directory; pass project_ids or index it with code_index_project")

// MemorySearchTool is the unified recall tool.
type MemorySearchTool struct {
	legs   map[string]memoryLeg
	legacy map[string]BaseTool
}

// NewMemorySearchTool builds memory_search over the parts of svc that exist.
// memoriesEnabled mirrors Remembrances.MemoryEnabled: without it the
// key-based memory leg (and the legacy recall alias) is absent.
func NewMemorySearchTool(svc *rag.RemembrancesService, memoriesEnabled bool, memoryTTLDays int) BaseTool {
	t := &MemorySearchTool{legs: map[string]memoryLeg{}, legacy: map[string]BaseTool{}}
	if svc == nil {
		return t
	}
	if svc.KB != nil {
		t.legs[memorySourceKB] = kbMemoryLeg(svc.KB)
		t.legacy[kbSearchDocumentsToolName] = NewKBSearchDocumentsTool(svc.KB)
		if memoriesEnabled {
			t.legs[memorySourceMemories] = memoriesLeg(svc.KB, memoryTTLDays)
			t.legacy[recallToolName] = NewRecallTool(svc.KB, memoryTTLDays)
		}
	}
	if svc.Events != nil {
		t.legs[memorySourceEvents] = eventsMemoryLeg(svc.Events)
		t.legacy[searchEventsToolName] = NewSearchEventsTool(svc.Events)
	}
	if svc.Code != nil {
		t.legs[memorySourceCode] = codeMemoryLeg(svc.Code)
	}
	t.legacy[hybridSearchRemembrancesToolName] = NewHybridSearchRemembrancesTool(svc)
	return t
}

// sources returns the configured sources in their fixed order.
func (t *MemorySearchTool) sources() []string {
	out := make([]string, 0, len(t.legs))
	for _, s := range memorySourceOrder {
		if t.legs[s] != nil {
			out = append(out, s)
		}
	}
	return out
}

var memorySourceLabels = map[string]string{
	memorySourceKB:       "knowledge-base documents (kb)",
	memorySourceMemories: "key-based facts (memories)",
	memorySourceEvents:   "stored events and indexed sessions (events)",
	memorySourceCode:     "indexed code symbols (code)",
}

func (t *MemorySearchTool) Info() ToolInfo {
	srcs := t.sources()
	labels := make([]string, 0, len(srcs))
	for _, s := range srcs {
		labels = append(labels, memorySourceLabels[s])
	}
	desc := "Search project memory in one call: " + strings.Join(labels, ", ") +
		". Sources run in parallel and results are fused by rank. Use it before work that builds on earlier decisions, plans or fixes."
	if t.legs[memorySourceKB] != nil {
		desc += " Read a whole KB hit with kb_get_document."
	}
	if t.legs[memorySourceCode] != nil {
		desc += " For exact strings use grep."
	}

	params := map[string]any{
		"query": map[string]any{
			"type":        "string",
			"description": "Natural-language query",
		},
		"limit": map[string]any{
			"type":        "integer",
			"description": "Results to return (default 10, max 30)",
		},
	}
	// The source choice is only worth its schema tokens when there is one.
	if len(srcs) > 1 {
		params["sources"] = map[string]any{
			"type":        "array",
			"items":       map[string]any{"type": "string", "enum": srcs},
			"description": "Sources to search (default all)",
		}
	}
	if t.legs[memorySourceKB] != nil {
		params["path_prefix"] = map[string]any{
			"type":        "string",
			"description": "Only KB documents under this path (e.g. pando/plans/)",
		}
		params["tags"] = map[string]any{
			"type":        "array",
			"items":       map[string]any{"type": "string"},
			"description": "Only KB documents with any of these tags",
		}
	}
	if t.legs[memorySourceCode] != nil {
		params["project_ids"] = map[string]any{
			"type":        "array",
			"items":       map[string]any{"type": "string"},
			"description": "Code projects to search (default: the project of the working directory)",
		}
	}
	return ToolInfo{
		Name:        MemorySearchToolName,
		Description: desc,
		Parameters:  params,
		Required:    []string{"query"},
	}
}

type memorySearchParams struct {
	Query      string          `json:"query"`
	Limit      int             `json:"limit"`
	Sources    json.RawMessage `json:"sources"`
	PathPrefix string          `json:"path_prefix"`
	Tags       []string        `json:"tags"`
	ProjectIDs []string        `json:"project_ids"`
}

func (t *MemorySearchTool) Run(ctx context.Context, call ToolCall) (ToolResponse, error) {
	if name := strings.ToLower(call.Name); name != "" && name != MemorySearchToolName && slices.Contains(memorySearchLegacyNames, name) {
		legacy := t.legacy[name]
		if legacy == nil {
			return NewTextErrorResponse(fmt.Sprintf("%s is not available in this configuration; use %s", name, MemorySearchToolName)), nil
		}
		return legacy.Run(ctx, call)
	}

	var params memorySearchParams
	if err := DecodeToolInput(call.Input, &params); err != nil {
		return NewTextErrorResponse("Failed to parse parameters: " + err.Error()), nil
	}
	q := memorySearchQuery{
		Query:      strings.TrimSpace(params.Query),
		Limit:      params.Limit,
		PathPrefix: strings.TrimSpace(params.PathPrefix),
		Tags:       params.Tags,
		ProjectIDs: params.ProjectIDs,
	}
	if q.Query == "" {
		return NewTextErrorResponse("query is required"), nil
	}
	if q.Limit <= 0 {
		q.Limit = memorySearchDefaultLimit
	}
	if q.Limit > memorySearchMaxLimit {
		q.Limit = memorySearchMaxLimit
	}

	configured := t.sources()
	if len(configured) == 0 {
		return NewTextErrorResponse("memory_search has no source: enable remembrances (knowledge base) in the settings"), nil
	}

	var notes []string
	requested := decodeStringList(params.Sources)
	var selected []string
	switch {
	case len(requested) > 0:
		for _, s := range requested {
			s = strings.ToLower(strings.TrimSpace(s))
			switch {
			case s == "memory" || s == "facts":
				s = memorySourceMemories
			case s == "sessions" || s == "session" || s == "event":
				s = memorySourceEvents
			}
			if slices.Contains(selected, s) {
				continue
			}
			if !slices.Contains(configured, s) {
				notes = append(notes, fmt.Sprintf("source %q is not configured (available: %s)", s, strings.Join(configured, ", ")))
				continue
			}
			selected = append(selected, s)
		}
		if len(selected) == 0 {
			return NewTextErrorResponse(strings.Join(notes, "; ")), nil
		}
		// Keep the fixed source order whatever order the call used.
		slices.SortFunc(selected, func(a, b string) int {
			return slices.Index(memorySourceOrder, a) - slices.Index(memorySourceOrder, b)
		})
	case (q.PathPrefix != "" || len(q.Tags) > 0) && t.legs[memorySourceKB] != nil:
		// The filters only describe KB documents: searching other sources
		// unfiltered would bury the documents the call asked for.
		selected = []string{memorySourceKB}
	default:
		selected = configured
	}

	hits, legNotes := t.runLegs(ctx, selected, q)
	if ctx.Err() != nil {
		return ToolResponse{}, ctx.Err()
	}
	notes = append(notes, legNotes...)
	fused := fuseMemoryHits(hits, q.Limit)
	return NewTextResponse(formatMemorySearch(q.Query, selected, fused, notes)), nil
}

// runLegs runs the selected legs in parallel. A failing leg becomes a note;
// the other legs' results are still returned.
func (t *MemorySearchTool) runLegs(ctx context.Context, selected []string, q memorySearchQuery) ([][]memoryHit, []string) {
	results := make([][]memoryHit, len(selected))
	errs := make([]error, len(selected))
	var wg sync.WaitGroup
	for i, src := range selected {
		leg := t.legs[src]
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				if r := recover(); r != nil {
					errs[i] = fmt.Errorf("panic: %v", r)
				}
			}()
			hits, err := leg(ctx, q)
			for j := range hits {
				hits[j].Source = src
			}
			results[i], errs[i] = hits, err
		}()
	}
	wg.Wait()

	var notes []string
	for i, err := range errs {
		if err == nil {
			continue
		}
		if errors.Is(err, errNoCodeProject) {
			notes = append(notes, fmt.Sprintf("%s: %s", selected[i], err.Error()))
			continue
		}
		notes = append(notes, fmt.Sprintf("%s failed: %s", selected[i], truncateRunes(err.Error(), 200)))
	}
	return results, notes
}

// fuseMemoryHits merges per-source hit lists with reciprocal rank fusion and
// keeps the first limit. An item reported by several sources keeps the first
// source's view and lists every source that found it.
func fuseMemoryHits(lists [][]memoryHit, limit int) []memoryHit {
	keys := make([][]string, len(lists))
	byKey := make(map[string]memoryHit)
	sourcesByKey := make(map[string][]string)
	for i, list := range lists {
		keys[i] = make([]string, 0, len(list))
		for _, h := range list {
			keys[i] = append(keys[i], h.Key)
			if _, ok := byKey[h.Key]; !ok {
				byKey[h.Key] = h
			}
			if !slices.Contains(sourcesByKey[h.Key], h.Source) {
				sourcesByKey[h.Key] = append(sourcesByKey[h.Key], h.Source)
			}
		}
	}
	fused := rag.FuseRRF(keys, rag.RRFK)
	if len(fused) > limit {
		fused = fused[:limit]
	}
	out := make([]memoryHit, 0, len(fused))
	for _, f := range fused {
		h := byKey[f.Key]
		h.sources = sourcesByKey[f.Key]
		h.fusedRRF = f.Score
		out = append(out, h)
	}
	return out
}

func formatMemorySearch(query string, selected []string, hits []memoryHit, notes []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "memory_search %q over %s: %d result(s)\n", query, strings.Join(selected, ", "), len(hits))
	for i, h := range hits {
		fmt.Fprintf(&b, "\n%d. [%s] %s", i+1, strings.Join(h.sources, "+"), h.Title)
		var meta []string
		if h.Date != "" {
			meta = append(meta, h.Date)
		}
		if len(h.Tags) > 0 {
			meta = append(meta, "tags: "+strings.Join(h.Tags, ", "))
		}
		if len(meta) > 0 {
			fmt.Fprintf(&b, " (%s)", strings.Join(meta, "; "))
		}
		if s := strings.TrimSpace(h.Snippet); s != "" {
			b.WriteString("\n   ")
			b.WriteString(strings.ReplaceAll(s, "\n", "\n   "))
		}
		b.WriteString("\n")
	}
	if len(hits) == 0 {
		b.WriteString("\nNo results.\n")
	}
	if len(notes) > 0 {
		b.WriteString("\nNotes: ")
		b.WriteString(strings.Join(notes, "; "))
		b.WriteString("\n")
	}
	return b.String()
}

// memorySnippet collapses whitespace runs and caps the text.
func memorySnippet(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	return truncateRunes(s, memorySnippetChars)
}

// decodeStringList accepts a JSON array of strings or a single
// (comma-separated) string, as models emit both.
func decodeStringList(raw json.RawMessage) []string {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var list []string
	if err := json.Unmarshal(raw, &list); err == nil {
		return list
	}
	var one string
	if err := json.Unmarshal(raw, &one); err == nil {
		var out []string
		for _, p := range strings.Split(one, ",") {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, p)
			}
		}
		return out
	}
	return nil
}

// ---- legs ----

func kbDocKey(path string) string { return "doc:" + path }

func kbMemoryLeg(store *kb.KBStore) memoryLeg {
	return func(ctx context.Context, q memorySearchQuery) ([]memoryHit, error) {
		results, _, err := store.SearchDocumentsWithOptionsAndStats(ctx, q.Query, q.Limit, kb.SearchOptions{
			Tags:            q.Tags,
			ExcludeOutdated: true,
			PathPrefix:      q.PathPrefix,
		})
		if err != nil {
			return nil, err
		}
		hits := make([]memoryHit, 0, len(results))
		for _, r := range results {
			hits = append(hits, memoryHit{
				Key:     kbDocKey(r.Document.FilePath),
				Title:   r.Document.FilePath,
				Snippet: memorySnippet(r.ChunkContent),
				Date:    r.Document.UpdatedAt.UTC().Format("2006-01-02"),
				Tags:    r.Document.Tags,
			})
		}
		return hits, nil
	}
}

func memoriesLeg(store *kb.KBStore, ttlDays int) memoryLeg {
	return func(ctx context.Context, q memorySearchQuery) ([]memoryHit, error) {
		results, err := store.GetMemoriesForInjection(ctx, q.Query, q.Limit, 0, nil)
		if err != nil {
			return nil, err
		}
		hits := make([]memoryHit, 0, len(results))
		for _, r := range results {
			// Same bookkeeping as recall: a returned memory lives longer.
			_ = store.IncrementMemoryHits(ctx, r.Document.ID, ttlDays)
			title := r.Document.FilePath
			if r.Document.MemoryKey != "" {
				title = "key " + r.Document.MemoryKey
			}
			hits = append(hits, memoryHit{
				Key:     kbDocKey(r.Document.FilePath),
				Title:   title,
				Snippet: memorySnippet(r.Document.Content),
				Date:    r.Document.UpdatedAt.UTC().Format("2006-01-02"),
			})
		}
		return hits, nil
	}
}

func eventsMemoryLeg(store *events.EventStore) memoryLeg {
	return func(ctx context.Context, q memorySearchQuery) ([]memoryHit, error) {
		results, err := store.SearchEvents(ctx, events.SearchOptions{Query: q.Query, Limit: q.Limit})
		if err != nil {
			return nil, err
		}
		hits := make([]memoryHit, 0, len(results))
		for _, r := range results {
			title := "event " + r.Event.Subject
			if sid, ok := r.Event.Metadata["session_id"].(string); ok && sid != "" {
				title += " (session " + sid + ")"
			}
			hits = append(hits, memoryHit{
				Key:     fmt.Sprintf("event:%d", r.Event.ID),
				Title:   title,
				Snippet: memorySnippet(r.Event.Content),
				Date:    r.Event.EventAt.UTC().Format("2006-01-02"),
			})
		}
		return hits, nil
	}
}

func codeMemoryLeg(indexer *code.CodeIndexer) memoryLeg {
	return func(ctx context.Context, q memorySearchQuery) ([]memoryHit, error) {
		projects := q.ProjectIDs
		if len(projects) == 0 {
			pid, err := defaultCodeProject(ctx, indexer)
			if err != nil {
				return nil, err
			}
			projects = []string{pid}
		}
		var lists [][]memoryHit
		var firstErr error
		for _, pid := range projects {
			results, err := indexer.HybridSearch(ctx, pid, q.Query, q.Limit*3, nil, nil)
			if err != nil {
				if firstErr == nil {
					firstErr = fmt.Errorf("project %s: %w", pid, err)
				}
				continue
			}
			ranked := rankAndFilterHybrid(results, 0, false, false)
			hits := make([]memoryHit, 0, min(len(ranked), q.Limit))
			for _, it := range ranked {
				if len(hits) == q.Limit {
					break
				}
				name := firstNonEmpty(it.NamePath, it.Name)
				title := fmt.Sprintf("%s:%d %s %s", it.FilePath, it.StartLine, it.Kind, name)
				if len(projects) > 1 {
					title = pid + "/" + title
				}
				hits = append(hits, memoryHit{
					Key:     fmt.Sprintf("code:%s:%s:%d:%s", pid, it.FilePath, it.StartLine, name),
					Title:   title,
					Snippet: memorySnippet(firstNonEmpty(it.Signature, it.Snippet)),
				})
			}
			lists = append(lists, hits)
		}
		if len(lists) == 0 && firstErr != nil {
			return nil, firstErr
		}
		if len(lists) == 1 {
			return lists[0], nil
		}
		// Several projects: fuse them into one ranked code list.
		for i := range lists {
			for j := range lists[i] {
				lists[i][j].Source = memorySourceCode
			}
		}
		return fuseMemoryHits(lists, q.Limit), nil
	}
}

// defaultCodeProject picks the code project to search when the call names
// none: the configured context-enrichment project, else the most recently
// indexed project rooted at the working directory.
func defaultCodeProject(ctx context.Context, indexer *code.CodeIndexer) (string, error) {
	cfg := config.Get()
	if cfg != nil && strings.TrimSpace(cfg.Remembrances.ContextEnrichmentCodeProject) != "" {
		return strings.TrimSpace(cfg.Remembrances.ContextEnrichmentCodeProject), nil
	}
	if cfg == nil || cfg.WorkingDir == "" {
		return "", errNoCodeProject
	}
	projects, err := indexer.ListProjects(ctx)
	if err != nil {
		return "", err
	}
	wd := filepath.Clean(cfg.WorkingDir)
	var best *code.CodeProject
	for _, p := range projects {
		if p == nil || filepath.Clean(p.RootPath) != wd {
			continue
		}
		if best == nil || (p.LastIndexedAt != nil && (best.LastIndexedAt == nil || p.LastIndexedAt.After(*best.LastIndexedAt))) {
			best = p
		}
	}
	if best == nil {
		return "", errNoCodeProject
	}
	return best.ProjectID, nil
}
