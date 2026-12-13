package tools

import (
	"context"
	"fmt"
	"time"

	"github.com/digiogithub/pando/internal/rag/kb"
)

const timeLayoutRFC3339 = time.RFC3339

// There is deliberately no kb_import_path tool.
//
// Bulk-importing a directory into the knowledge base is host logic, not a model
// decision: the document keys are derived from the path the scan is rooted at,
// so importing the same tree from a different root silently duplicates every
// document under a second set of keys. Pando syncs the configured KB directory
// itself on startup (Remembrances.KBAutoImport, see internal/app/remembrances.go),
// which is the only rooting that produces stable keys. Use
// kb.KBStore.SyncDirectoryWithStats from host code if another sync point is ever
// needed; do not expose it as a tool.

// KB tool names
const (
	kbAddDocumentToolName     = "kb_add_document"
	kbSearchDocumentsToolName = "kb_search_documents"
	kbGetDocumentToolName     = "kb_get_document"
	kbDeleteDocumentToolName  = "kb_delete_document"
	kbMarkOutdatedToolName    = "kb_mark_outdated"
)

// KBAddDocumentTool adds a document to the knowledge base.
type KBAddDocumentTool struct {
	store *kb.KBStore
}

// KBSearchDocumentsTool searches documents in the knowledge base.
type KBSearchDocumentsTool struct {
	store *kb.KBStore
}

// KBGetDocumentTool retrieves a document from the knowledge base by path.
type KBGetDocumentTool struct {
	store *kb.KBStore
}

// KBDeleteDocumentTool removes a document from the knowledge base.
type KBDeleteDocumentTool struct {
	store *kb.KBStore
}

// NewKBAddDocumentTool creates a new KBAddDocumentTool.
func NewKBAddDocumentTool(store *kb.KBStore) BaseTool {
	return &KBAddDocumentTool{store: store}
}

// NewKBSearchDocumentsTool creates a new KBSearchDocumentsTool.
func NewKBSearchDocumentsTool(store *kb.KBStore) BaseTool {
	return &KBSearchDocumentsTool{store: store}
}

// NewKBGetDocumentTool creates a new KBGetDocumentTool.
func NewKBGetDocumentTool(store *kb.KBStore) BaseTool {
	return &KBGetDocumentTool{store: store}
}

// NewKBDeleteDocumentTool creates a new KBDeleteDocumentTool.
func NewKBDeleteDocumentTool(store *kb.KBStore) BaseTool {
	return &KBDeleteDocumentTool{store: store}
}

// KBMarkOutdatedTool flags a knowledge-base document as superseded/outdated.
type KBMarkOutdatedTool struct {
	store *kb.KBStore
}

// NewKBMarkOutdatedTool creates a new KBMarkOutdatedTool.
func NewKBMarkOutdatedTool(store *kb.KBStore) BaseTool {
	return &KBMarkOutdatedTool{store: store}
}

// ---- KBAddDocumentTool ----

func (t *KBAddDocumentTool) Info() ToolInfo {
	return ToolInfo{
		Name: kbAddDocumentToolName,
		Description: "Adds or updates a document in the knowledge base with automatic chunking and embedding. Use this to store important documentation, notes, plans, or any text content for future retrieval. Documents are automatically timestamped (created_at on first add, updated_at on every update). Tags are stored and can be used to filter search results. When tag 'memory' and key are provided, performs a key-based upsert via the memory subsystem.\n\n" +
			kbWikiLinkSyntax + " Link the document to the plans, features and fixes it builds on: the links are indexed as a navigable graph (see kb_related_documents), so writing them is what keeps the knowledge base connected instead of a pile of loose files.",
		Parameters: map[string]any{
			"file_path": map[string]any{
				"type":        "string",
				"description": "Unique path/identifier for the document (e.g. 'project/readme.md', 'notes/todo').",
			},
			"content": map[string]any{
				"type":        "string",
				"description": "The full text content to store.",
			},
			"tags": map[string]any{
				"type":        "array",
				"items":       map[string]any{"type": "string"},
				"description": "Optional list of tags to associate with the document for filtering and categorization (e.g. [\"plan\", \"architecture\"]).",
			},
			"metadata": map[string]any{
				"type":        "object",
				"description": "Optional key-value metadata to associate with the document (e.g. {\"source\": \"user\"}).",
			},
			"key": map[string]any{
				"type":        "string",
				"description": "Optional memory upsert key. When provided along with tag 'memory', performs key-based upsert via the memory subsystem.",
			},
		},
		Required: []string{"file_path", "content"},
	}
}

func (t *KBAddDocumentTool) Run(ctx context.Context, params ToolCall) (ToolResponse, error) {
	var req struct {
		FilePath string                 `json:"file_path"`
		Content  string                 `json:"content"`
		Tags     []string               `json:"tags"`
		Metadata map[string]interface{} `json:"metadata"`
		Key      string                 `json:"key"`
	}
	if err := DecodeToolInput(params.Input, &req); err != nil {
		return NewTextErrorResponse(fmt.Sprintf("invalid parameters: %v", err)), nil
	}
	if req.FilePath == "" {
		return NewTextErrorResponse("file_path is required"), nil
	}
	if req.Content == "" {
		return NewTextErrorResponse("content is required"), nil
	}

	// Strip any user-provided front matter from content — we manage it internally.
	bodyContent := kb.StripFrontMatter(req.Content)

	// Route through memory subsystem when tag "memory" and key are both set.
	isMemory := false
	for _, tag := range req.Tags {
		if tag == "memory" {
			isMemory = true
			break
		}
	}

	if isMemory && req.Key != "" {
		scope := ""
		if s, ok := req.Metadata["scope"].(string); ok {
			scope = s
		}
		importance := 0.0
		if imp, ok := req.Metadata["importance"].(float64); ok {
			importance = imp
		}
		created, err := t.store.UpsertMemory(ctx, kb.MemoryUpsertOptions{
			FilePath:   req.FilePath,
			Key:        req.Key,
			Scope:      scope,
			Content:    bodyContent,
			Tags:       req.Tags,
			Metadata:   req.Metadata,
			Importance: importance,
			Source:     "kb_add_document",
		})
		if err != nil {
			return NewTextErrorResponse(fmt.Sprintf("kb memory upsert error: %v", err)), nil
		}
		action := "updated"
		if created {
			action = "added"
		}
		return NewTextResponse(fmt.Sprintf("Memory %s: %s (key: %s)%s",
			action, req.FilePath, req.Key, linkFeedback(ctx, t.store, req.FilePath))), nil
	}

	// Check if document already exists (update vs add)
	existing, err := t.store.GetDocument(ctx, req.FilePath)
	if err != nil {
		return NewTextErrorResponse(fmt.Sprintf("kb error: %v", err)), nil
	}

	// The front matter to keep comes from the document's file when it is on
	// disk (it is the record a re-index reads back), then from the index.
	// Reading the file also covers a document whose index entry was lost:
	// rewriting it must not re-date it.
	fileFM, extra, fileExists, err := t.store.ReadMirroredFrontMatter(req.FilePath)
	if err != nil {
		return NewTextErrorResponse(fmt.Sprintf("kb error: %v", err)), nil
	}
	var fm kb.FrontMatter
	switch {
	case existing != nil || fileExists:
		previous := fileFM
		if existing != nil {
			if previous.CreatedAt.IsZero() {
				previous.CreatedAt = existing.CreatedAt
			}
			if len(previous.Tags) == 0 {
				previous.Tags = existing.Tags
			}
			if len(previous.Aliases) == 0 {
				previous.Aliases = kb.ExtractAliasesFromMetadata(existing.Metadata)
			}
			// The index owns the memory-layer fields: UpdateDocument keeps
			// those columns, so the file must carry the same values.
			previous.Key = existing.MemoryKey
			previous.Scope = existing.MemoryScope
			previous.Source = existing.Source
			previous.Hits = existing.Hits
			previous.ExpiresAt = existing.ExpiresAt
			previous.Importance = existing.Importance
			previous.Outdated = existing.Outdated
		}
		// Preserves created_at, sets updated_at to now, keeps tags and
		// aliases unless the caller supplies new ones.
		fm = kb.MergeFrontMatter(previous, kb.FrontMatter{Tags: req.Tags, Outdated: previous.Outdated})
	default:
		// New document: create front matter with current time.
		fm = kb.NewFrontMatter(req.Tags, nil)
	}

	// Write the file first so the index can record the file's mtime: the
	// next startup sync then sees it as unchanged instead of re-importing it.
	mirrorContent := kb.SerializeFrontMatterWithExtra(fm, extra, bodyContent)
	if err := t.store.WriteDocumentToFilesystem(req.FilePath, mirrorContent); err != nil {
		return NewTextErrorResponse(fmt.Sprintf("kb filesystem mirror error: %v", err)), nil
	}

	// Index what the file now records: host-defined front-matter keys, then
	// the caller's metadata over them, then tags, aliases and the file stamp.
	metadata := kb.MergeUnknownFrontMatterKeys(make(map[string]interface{}), extra)
	for k, v := range req.Metadata {
		metadata[k] = v
	}
	metadata = kb.InjectTagsIntoMetadata(metadata, fm.Tags)
	metadata = kb.InjectAliasesIntoMetadata(metadata, fm.Aliases)
	for k, v := range t.store.MirrorSourceMetadata(req.FilePath) {
		metadata[k] = v
	}
	times := kb.DocumentTimes{CreatedAt: fm.CreatedAt, UpdatedAt: fm.UpdatedAt}

	if existing != nil {
		if err := t.store.UpdateDocumentWithTimes(ctx, req.FilePath, bodyContent, metadata, times); err != nil {
			return NewTextErrorResponse(fmt.Sprintf("kb update error: %v", err)), nil
		}
		return NewTextResponse(fmt.Sprintf("Document updated: %s (tags: %v)%s",
			req.FilePath, fm.Tags, linkFeedback(ctx, t.store, req.FilePath))), nil
	}

	if err := t.store.AddDocumentWithTimes(ctx, req.FilePath, bodyContent, metadata, times); err != nil {
		// The file is already on disk, so another Pando process watching the
		// same directory may have indexed it while this one was embedding.
		// The document is then present: update it instead of failing.
		indexed, getErr := t.store.GetDocument(ctx, req.FilePath)
		if getErr != nil || indexed == nil {
			return NewTextErrorResponse(fmt.Sprintf("kb add error: %v", err)), nil
		}
		if err := t.store.UpdateDocumentWithTimes(ctx, req.FilePath, bodyContent, metadata, times); err != nil {
			return NewTextErrorResponse(fmt.Sprintf("kb add error: %v", err)), nil
		}
	}

	return NewTextResponse(fmt.Sprintf("Document added: %s (tags: %v)%s",
		req.FilePath, fm.Tags, linkFeedback(ctx, t.store, req.FilePath))), nil
}

// staleEmbeddingWarning formats the response warning for
// SearchStats.SkippedForDimensionMismatch (PANDO-US-0029): the query
// embedding's dimension did not match the recorded dimension of `skipped`
// chunks, so they were excluded from ranking rather than compared against a
// vector of the wrong shape. Shared with the REST search route
// (internal/api/handlers_remembrances_search.go) so both surfaces phrase it
// identically.
func staleEmbeddingWarning(skipped int) string {
	return fmt.Sprintf(
		"skipped %d chunk(s) with a stale embedding dimension (the document embedding model changed since they were written); run a reindex (POST /api/v1/remembrances/kb/reindex) to refresh them",
		skipped,
	)
}

// StaleEmbeddingWarning is the exported form of staleEmbeddingWarning so
// REST's search route (internal/api, PANDO-US-0005) can render the identical
// message when SearchStats.SkippedForDimensionMismatch is non-zero.
func StaleEmbeddingWarning(skipped int) string {
	return staleEmbeddingWarning(skipped)
}

// ---- KBSearchDocumentsTool ----

func (t *KBSearchDocumentsTool) Info() ToolInfo {
	return ToolInfo{
		Name: kbSearchDocumentsToolName,
		Description: "Searches the knowledge base for documents semantically similar to the query. Combines vector similarity and full-text search for best results. Use this to retrieve stored documentation, notes, or plans. Results include tags and timestamps, and can optionally be filtered by tags or sorted chronologically. " +
			"Results that take part in the wiki graph also report how many [[wiki links]] they declare and receive, and the neighbours of the best match are listed under 'related_to_top_result': follow them with kb_get_document or kb_related_documents instead of running another search.",
		Parameters: map[string]any{
			"query": map[string]any{
				"type":        "string",
				"description": "The search query in natural language.",
			},
			"limit": map[string]any{
				"type":        "integer",
				"description": "Maximum number of results to return (default: 5, max: 20).",
			},
			"tags": map[string]any{
				"type":        "array",
				"items":       map[string]any{"type": "string"},
				"description": "Optional list of tags to filter results. Uses fuzzy matching — documents matching any of the provided tags are included.",
			},
			"sort_by_date": map[string]any{
				"type":        "boolean",
				"description": "When true, sort results by updated_at descending (newest first) instead of relevance score.",
			},
			"exclude_outdated": map[string]any{
				"type":        "boolean",
				"description": "When true (default), exclude memory documents marked as outdated.",
			},
			"scope": map[string]any{
				"type":        "string",
				"description": "Optional memory scope prefix to restrict results (e.g. 'user/', 'project/'). Empty means all scopes.",
			},
			"path_prefix": map[string]any{
				"type":        "string",
				"description": "Optional document path prefix (e.g. 'corpus/project/'). Restricts both search legs to documents whose file_path starts with this prefix, applied in SQL so it never under-returns when a query's top matches all belong to another prefix. Empty means no restriction.",
			},
		},
		Required: []string{"query"},
	}
}

func (t *KBSearchDocumentsTool) Run(ctx context.Context, params ToolCall) (ToolResponse, error) {
	var req struct {
		Query           string   `json:"query"`
		Limit           int      `json:"limit"`
		Tags            []string `json:"tags"`
		SortByDate      bool     `json:"sort_by_date"`
		ExcludeOutdated *bool    `json:"exclude_outdated"`
		Scope           string   `json:"scope"`
		PathPrefix      string   `json:"path_prefix"`
	}
	if err := DecodeToolInput(params.Input, &req); err != nil {
		return NewTextErrorResponse(fmt.Sprintf("invalid parameters: %v", err)), nil
	}
	if req.Query == "" {
		return NewTextErrorResponse("query is required"), nil
	}
	if req.Limit <= 0 {
		req.Limit = 5
	}
	if req.Limit > 20 {
		req.Limit = 20
	}

	// exclude_outdated defaults to true when not explicitly set.
	excludeOutdated := true
	if req.ExcludeOutdated != nil {
		excludeOutdated = *req.ExcludeOutdated
	}

	opts := kb.SearchOptions{
		Tags:            req.Tags,
		SortByDate:      req.SortByDate,
		ExcludeOutdated: excludeOutdated,
		Scope:           req.Scope,
		PathPrefix:      req.PathPrefix,
	}
	results, stats, err := t.store.SearchDocumentsWithOptionsAndStats(ctx, req.Query, req.Limit, opts)
	if err != nil {
		return NewTextErrorResponse(fmt.Sprintf("kb search error: %v", err)), nil
	}

	if len(results) == 0 {
		if stats.SkippedForDimensionMismatch > 0 {
			return NewTextResponse(fmt.Sprintf(
				"No documents found matching the query. %s",
				staleEmbeddingWarning(stats.SkippedForDimensionMismatch),
			)), nil
		}
		return NewTextResponse("No documents found matching the query."), nil
	}

	type resultItem struct {
		FilePath     string                 `json:"file_path"`
		ChunkContent string                 `json:"chunk_content"`
		Score        float64                `json:"score"`
		Rank         int                    `json:"rank"`
		Tags         []string               `json:"tags,omitempty"`
		CreatedAt    string                 `json:"created_at"`
		UpdatedAt    string                 `json:"updated_at"`
		Metadata     map[string]interface{} `json:"metadata,omitempty"`
		// Links and Backlinks are omitted for documents outside the wiki graph, so
		// a knowledge base that does not use the syntax reads exactly as before.
		Links     int `json:"links,omitempty"`
		Backlinks int `json:"backlinks,omitempty"`
	}

	items := make([]resultItem, len(results))
	paths := make([]string, len(results))
	for i, r := range results {
		items[i] = resultItem{
			FilePath:     r.Document.FilePath,
			ChunkContent: r.ChunkContent,
			Score:        r.Score,
			Rank:         r.Rank,
			Tags:         r.Document.Tags,
			CreatedAt:    r.Document.CreatedAt.UTC().Format(timeLayoutRFC3339),
			UpdatedAt:    r.Document.UpdatedAt.UTC().Format(timeLayoutRFC3339),
			Metadata:     r.Document.Metadata,
		}
		paths[i] = r.Document.FilePath
	}

	counts, err := t.store.LinkCountsFor(ctx, paths)
	if err != nil {
		return NewTextErrorResponse(fmt.Sprintf("kb link counts error: %v", err)), nil
	}
	for i := range items {
		if c, ok := counts[items[i].FilePath]; ok {
			items[i].Links, items[i].Backlinks = c.Outgoing, c.Backlinks
		}
	}

	out := map[string]any{
		"count":   len(items),
		"results": items,
	}
	if stats.SkippedForDimensionMismatch > 0 {
		out["warning"] = staleEmbeddingWarning(stats.SkippedForDimensionMismatch)
	}

	// The best match is the one that will actually be read, so hand over its
	// neighbours: following a link beats running a second search. Only worth doing
	// when that document is part of the graph at all.
	if _, connected := counts[items[0].FilePath]; connected {
		related, err := t.store.RelatedDocuments(ctx, items[0].FilePath, 3)
		if err != nil {
			return NewTextErrorResponse(fmt.Sprintf("kb related error: %v", err)), nil
		}
		if v := kbRelatedViews(related); v != nil {
			out["related_to_top_result"] = v
		}
	}

	return NewStructuredResponse(out), nil
}

// ---- KBGetDocumentTool ----

func (t *KBGetDocumentTool) Info() ToolInfo {
	return ToolInfo{
		Name: kbGetDocumentToolName,
		Description: "Retrieves a specific document from the knowledge base by its file path. " +
			"When the document takes part in the wiki graph, the response also carries the [[wiki links]] it declares (resolved to their documents, or flagged unresolved) and the documents that link back to it; use kb_related_documents to explore further.",
		Parameters: map[string]any{
			"file_path": map[string]any{
				"type":        "string",
				"description": "The document path/identifier to retrieve.",
			},
		},
		Required: []string{"file_path"},
	}
}

func (t *KBGetDocumentTool) Run(ctx context.Context, params ToolCall) (ToolResponse, error) {
	var req struct {
		FilePath string `json:"file_path"`
	}
	if err := DecodeToolInput(params.Input, &req); err != nil {
		return NewTextErrorResponse(fmt.Sprintf("invalid parameters: %v", err)), nil
	}
	if req.FilePath == "" {
		return NewTextErrorResponse("file_path is required"), nil
	}

	doc, err := t.store.GetDocument(ctx, req.FilePath)
	if err != nil {
		return NewTextErrorResponse(fmt.Sprintf("kb error: %v", err)), nil
	}
	if doc == nil {
		return NewTextResponse(fmt.Sprintf("Document not found: %s", req.FilePath)), nil
	}

	out := map[string]any{
		"file_path":  doc.FilePath,
		"content":    doc.Content,
		"tags":       doc.Tags,
		"metadata":   doc.Metadata,
		"created_at": doc.CreatedAt.UTC().Format(timeLayoutRFC3339),
		"updated_at": doc.UpdatedAt.UTC().Format(timeLayoutRFC3339),
	}
	if err := attachDocumentLinks(ctx, t.store, out, doc.FilePath); err != nil {
		return NewTextErrorResponse(fmt.Sprintf("kb links error: %v", err)), nil
	}

	return NewStructuredResponse(out), nil
}

// ---- KBDeleteDocumentTool ----

func (t *KBDeleteDocumentTool) Info() ToolInfo {
	return ToolInfo{
		Name:        kbDeleteDocumentToolName,
		Description: "Removes a document and all its chunks from the knowledge base.",
		Parameters: map[string]any{
			"file_path": map[string]any{
				"type":        "string",
				"description": "The document path/identifier to delete.",
			},
		},
		Required: []string{"file_path"},
	}
}

func (t *KBDeleteDocumentTool) Run(ctx context.Context, params ToolCall) (ToolResponse, error) {
	var req struct {
		FilePath string `json:"file_path"`
	}
	if err := DecodeToolInput(params.Input, &req); err != nil {
		return NewTextErrorResponse(fmt.Sprintf("invalid parameters: %v", err)), nil
	}
	if req.FilePath == "" {
		return NewTextErrorResponse("file_path is required"), nil
	}

	if err := t.store.DeleteDocument(ctx, req.FilePath); err != nil {
		return NewTextErrorResponse(fmt.Sprintf("kb delete error: %v", err)), nil
	}
	if err := t.store.DeleteDocumentFromFilesystem(req.FilePath); err != nil {
		return NewTextErrorResponse(fmt.Sprintf("kb filesystem mirror error: %v", err)), nil
	}

	return NewTextResponse(fmt.Sprintf("Document deleted: %s", req.FilePath)), nil
}

// ---- KBMarkOutdatedTool ----

func (t *KBMarkOutdatedTool) Info() ToolInfo {
	return ToolInfo{
		Name: kbMarkOutdatedToolName,
		Description: "Marks a knowledge-base document as outdated (superseded) without deleting it. " +
			"Outdated documents are excluded from kb_search_documents by default (they still surface when exclude_outdated is set to false), and the outdated flag is mirrored into the document's front matter. " +
			"Use this when a plan, feature note, or fix write-up has been replaced by newer work: prefer marking the stale document outdated (and adding the up-to-date one) over silently leaving contradictory documents in the knowledge base. Idempotent — re-marking an already outdated document is a no-op.",
		Parameters: map[string]any{
			"file_path": map[string]any{
				"type":        "string",
				"description": "The document path/identifier to mark as outdated.",
			},
		},
		Required: []string{"file_path"},
	}
}

func (t *KBMarkOutdatedTool) Run(ctx context.Context, params ToolCall) (ToolResponse, error) {
	var req struct {
		FilePath string `json:"file_path"`
	}
	if err := DecodeToolInput(params.Input, &req); err != nil {
		return NewTextErrorResponse(fmt.Sprintf("invalid parameters: %v", err)), nil
	}
	if req.FilePath == "" {
		return NewTextErrorResponse("file_path is required"), nil
	}

	// MarkDocumentOutdated silently no-ops on a missing document (the UPDATE
	// touches zero rows), so verify existence first to give the caller a clear
	// signal instead of a false confirmation.
	doc, err := t.store.GetDocument(ctx, req.FilePath)
	if err != nil {
		return NewTextErrorResponse(fmt.Sprintf("kb error: %v", err)), nil
	}
	if doc == nil {
		return NewTextResponse(fmt.Sprintf("Document not found: %s", req.FilePath)), nil
	}

	if err := t.store.MarkDocumentOutdated(ctx, req.FilePath); err != nil {
		return NewTextErrorResponse(fmt.Sprintf("kb mark outdated error: %v", err)), nil
	}

	return NewTextResponse(fmt.Sprintf("Document marked outdated: %s (excluded from default searches; still retrievable with exclude_outdated=false)", req.FilePath)), nil
}
