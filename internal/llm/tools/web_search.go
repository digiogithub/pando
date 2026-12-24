package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/logging"
	"github.com/digiogithub/pando/internal/permission"
)

const (
	// WebSearchToolName is the single model-facing web search tool. It routes
	// to the configured engines (Brave, Exa, Perplexity).
	WebSearchToolName = "web_search"

	// Legacy per-engine tool names (Pando <= v1.15). They are no longer
	// advertised; the alias table maps them to web_search, and a call made
	// under one of them prefers that engine.
	BraveSearchToolName      = "brave_search"
	ExaSearchToolName        = "exa_search"
	PerplexitySearchToolName = "perplexity_search"

	webSearchDefaultResults = 8
	webSearchMaxResults     = 20
	webSearchSnippetChars   = 300
	webSearchAnswerChars    = 4000

	webSearchDescription = `Search the web for information outside the repository: API docs, error messages, advisories, version compatibility. Prefer local code search for the codebase and official sources over blogs. Returns numbered results (title, URL, date, snippet); fetch a URL only when its snippet is not enough.`
	webSearchAnswerHint  = ` Use mode "answer" for a synthesized answer with citations.`
)

// legacySearchEngine maps a legacy tool name onto the engine it used.
var legacySearchEngine = map[string]string{
	BraveSearchToolName:      config.WebSearchEngineBrave,
	ExaSearchToolName:        config.WebSearchEngineExa,
	PerplexitySearchToolName: config.WebSearchEnginePerplexity,
}

// webSearchRequest is the engine-neutral request every backend receives.
type webSearchRequest struct {
	Query      string
	MaxResults int
	Recency    string // "", day, week, month, year
	Domains    []string
	Mode       string // links | answer
}

type webSearchItem struct {
	Title   string
	URL     string
	Date    string
	Snippet string
}

// webSearchResult is a backend's normalised answer. Answer/Citations are only
// set by answer engines (Perplexity).
type webSearchResult struct {
	Items     []webSearchItem
	Answer    string
	Citations []string
}

type webSearchBackend func(ctx context.Context, client *http.Client, apiKey string, req webSearchRequest) (*webSearchResult, error)

type webSearchTool struct {
	client      *http.Client
	permissions permission.Service
	backends    map[string]webSearchBackend
}

// NewWebSearchTool returns the unified web_search tool.
func NewWebSearchTool(permissions permission.Service) BaseTool {
	return &webSearchTool{
		client:      &http.Client{Timeout: 60 * time.Second},
		permissions: permissions,
		backends: map[string]webSearchBackend{
			config.WebSearchEngineBrave:      braveSearch,
			config.WebSearchEngineExa:        exaSearch,
			config.WebSearchEnginePerplexity: perplexitySearch,
		},
	}
}

// WebSearchConfigured reports whether at least one web search engine is
// enabled and has an API key, i.e. whether web_search should be registered.
func WebSearchConfigured(cfg *config.Config) bool {
	return cfg != nil && len(cfg.InternalTools.WebSearchEngines()) > 0
}

func configuredSearchEngines() []string {
	cfg := config.Get()
	if cfg == nil {
		return nil
	}
	return cfg.InternalTools.WebSearchEngines()
}

func (t *webSearchTool) Info() ToolInfo {
	engines := configuredSearchEngines()
	hasAnswer := slices.Contains(engines, config.WebSearchEnginePerplexity)

	desc := webSearchDescription
	params := map[string]any{
		"query": map[string]any{
			"type":        "string",
			"description": "Search query; include versions when relevant",
		},
		"max_results": map[string]any{
			"type":        "integer",
			"description": "Results to return (1-20, default 8)",
		},
		"recency": map[string]any{
			"type":        "string",
			"description": "Only results from the last day/week/month/year",
			"enum":        []string{"day", "week", "month", "year"},
		},
		"domains": map[string]any{
			"type":        "array",
			"items":       map[string]any{"type": "string"},
			"description": "Restrict results to these domains (e.g. go.dev)",
		},
	}
	if hasAnswer {
		desc += webSearchAnswerHint
		params["mode"] = map[string]any{
			"type":        "string",
			"description": "links (default) or answer (synthesized answer with citations)",
			"enum":        []string{"links", "answer"},
		}
	}
	// The engine choice is only worth its schema tokens when there is one.
	if len(engines) > 1 {
		params["engine"] = map[string]any{
			"type":        "string",
			"description": "Search engine (default auto)",
			"enum":        append([]string{"auto"}, engines...),
		}
	}
	return ToolInfo{
		Name:        WebSearchToolName,
		Description: desc,
		Parameters:  params,
		Required:    []string{"query"},
	}
}

// webSearchParams accepts the web_search schema plus the parameter names of
// the legacy brave_search / exa_search / perplexity_search tools, so calls
// replayed from old sessions or emitted by models that remember them work.
type webSearchParams struct {
	Query      string          `json:"query"`
	MaxResults int             `json:"max_results"`
	Engine     string          `json:"engine"`
	Recency    string          `json:"recency"`
	Domains    json.RawMessage `json:"domains"`
	Site       json.RawMessage `json:"site"`
	Mode       string          `json:"mode"`

	// Legacy names.
	Count               int    `json:"count"`
	NumResults          int    `json:"num_results"`
	Freshness           string `json:"freshness"`
	SearchRecencyFilter string `json:"search_recency_filter"`
}

func (t *webSearchTool) Run(ctx context.Context, call ToolCall) (ToolResponse, error) {
	var params webSearchParams
	if err := DecodeToolInput(call.Input, &params); err != nil {
		return NewTextErrorResponse("Failed to parse parameters: " + err.Error()), nil
	}
	req := normalizeWebSearchParams(params)
	if req.Query == "" {
		return NewTextErrorResponse("query parameter is required"), nil
	}

	cfg := config.Get()
	var engines []string
	if cfg != nil {
		engines = cfg.InternalTools.WebSearchEngines()
	}
	if len(engines) == 0 {
		return NewTextErrorResponse("Web search not configured: enable Brave, Exa or Perplexity and set BRAVE_API_KEY, EXA_API_KEY or PERPLEXITY_API_KEY"), nil
	}

	engine := strings.ToLower(strings.TrimSpace(params.Engine))
	if engine == "" || engine == "auto" {
		engine = legacySearchEngine[strings.ToLower(call.Name)]
		// perplexity_search always answered; keep that for legacy calls.
		if engine == config.WebSearchEnginePerplexity && strings.TrimSpace(params.Mode) == "" {
			req.Mode = "answer"
		}
	}
	if engine != "" && !slices.Contains(engines, engine) {
		if params.Engine != "" && !strings.EqualFold(params.Engine, "auto") {
			return NewTextErrorResponse(fmt.Sprintf("Search engine %q is not configured; available: %s", params.Engine, strings.Join(engines, ", "))), nil
		}
		engine = "" // legacy name whose engine is gone: route automatically
	}
	order := webSearchOrder(engines, engine, req.Mode)

	sessionID, messageID := GetContextValues(ctx)
	if sessionID == "" || messageID == "" {
		return ToolResponse{}, fmt.Errorf("session ID and message ID are required")
	}
	if !t.permissions.Request(webSearchPermissionRequest(sessionID, req)) {
		return ToolResponse{}, permission.ErrorPermissionDenied
	}

	var notes []string
	if req.Mode == "answer" && !slices.Contains(engines, config.WebSearchEnginePerplexity) {
		notes = append(notes, "answer mode needs Perplexity, which is not configured; returning links")
	}
	for i, eng := range order {
		backend := t.backends[eng]
		apiKey := cfg.InternalTools.WebSearchAPIKey(eng)
		// Never contact a service that is not enabled and keyed, whatever
		// the routing above decided.
		if backend == nil || apiKey == "" || !slices.Contains(engines, eng) {
			continue
		}
		logging.Debug("web_search", "engine", eng, "query", req.Query)
		res, err := backend(ctx, t.client, apiKey, req)
		if err != nil {
			if ctx.Err() != nil {
				return ToolResponse{}, ctx.Err()
			}
			logging.Warn("web_search engine failed", "engine", eng, "error", err)
			if i < len(order)-1 {
				notes = append(notes, fmt.Sprintf("%s failed (%s); fell back to %s", eng, truncateRunes(err.Error(), 200), order[i+1]))
			} else {
				notes = append(notes, fmt.Sprintf("%s failed (%s)", eng, truncateRunes(err.Error(), 200)))
			}
			continue
		}
		if req.Mode != "answer" && len(res.Items) > 0 {
			res.Answer = "" // links mode: list results even from an answer engine
		}
		return NewTextResponse(formatWebSearchResult(eng, req, res, notes)), nil
	}
	return NewTextErrorResponse("Web search failed: " + strings.Join(notes, "; ")), nil
}

// webSearchPermissionRequest is the permission request Run raises for one
// search. PermissionPreGranted checks the same request, so the two can never
// disagree on its scope (tool, action, session, path).
func webSearchPermissionRequest(sessionID string, req webSearchRequest) permission.CreatePermissionRequest {
	return permission.CreatePermissionRequest{
		SessionID:   sessionID,
		Path:        config.WorkingDirectory(),
		ToolName:    WebSearchToolName,
		Action:      "web_search",
		Description: fmt.Sprintf("Web search: %s", req.Query),
		Params:      req,
	}
}

// PermissionPreGranted implements PermissionPrechecker: the search would be
// allowed without a prompt (auto-approve, yolo or an "allow for session"
// grant). The automatic grant does not depend on the query, so the call's
// input is not needed.
func (t *webSearchTool) PermissionPreGranted(ctx context.Context, _ ToolCall) bool {
	sessionID, _ := GetContextValues(ctx)
	return permissionPreGranted(t.permissions, webSearchPermissionRequest(sessionID, webSearchRequest{}))
}

// normalizeWebSearchParams folds legacy parameter names into the canonical
// request and applies defaults and caps.
func normalizeWebSearchParams(p webSearchParams) webSearchRequest {
	req := webSearchRequest{Query: strings.TrimSpace(p.Query)}

	n := p.MaxResults
	if n <= 0 {
		n = p.Count
	}
	if n <= 0 {
		n = p.NumResults
	}
	switch {
	case n <= 0:
		n = webSearchDefaultResults
	case n > webSearchMaxResults:
		n = webSearchMaxResults
	}
	req.MaxResults = n

	recency := strings.ToLower(strings.TrimSpace(p.Recency))
	if recency == "" {
		recency = map[string]string{"pd": "day", "pw": "week", "pm": "month", "py": "year"}[strings.ToLower(p.Freshness)]
	}
	if recency == "" {
		recency = strings.ToLower(p.SearchRecencyFilter)
	}
	if recency == "hour" {
		recency = "day"
	}
	if _, ok := recencyDuration[recency]; ok {
		req.Recency = recency
	}

	for _, d := range append(stringOrList(p.Domains), stringOrList(p.Site)...) {
		d = strings.TrimSpace(d)
		d = strings.TrimPrefix(strings.TrimPrefix(d, "https://"), "http://")
		d = strings.TrimSuffix(d, "/")
		if d != "" && !slices.Contains(req.Domains, d) {
			req.Domains = append(req.Domains, d)
		}
	}

	if strings.EqualFold(strings.TrimSpace(p.Mode), "answer") {
		req.Mode = "answer"
	} else {
		req.Mode = "links"
	}
	return req
}

// stringOrList decodes a JSON string (comma separated allowed) or string array.
func stringOrList(raw json.RawMessage) []string {
	if len(raw) == 0 {
		return nil
	}
	var list []string
	if err := json.Unmarshal(raw, &list); err == nil {
		return list
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' })
	}
	return nil
}

// webSearchOrder returns the engines to try, in order. configured is in the
// default link order (brave, exa, perplexity). Answer mode puts Perplexity
// first; an explicit engine goes first and the rest stay as fallbacks.
func webSearchOrder(configured []string, preferred, mode string) []string {
	order := make([]string, 0, len(configured))
	add := func(e string) {
		if slices.Contains(configured, e) && !slices.Contains(order, e) {
			order = append(order, e)
		}
	}
	add(preferred)
	if mode == "answer" {
		add(config.WebSearchEnginePerplexity)
	}
	for _, e := range configured {
		add(e)
	}
	return order
}

var htmlTagRe = regexp.MustCompile(`<[^>]*>`)

// cleanSnippet strips markup, collapses whitespace and caps the length.
func cleanSnippet(s string, limit int) string {
	s = htmlTagRe.ReplaceAllString(s, "")
	s = strings.NewReplacer("&quot;", `"`, "&#39;", "'", "&amp;", "&", "&lt;", "<", "&gt;", ">").Replace(s)
	s = strings.Join(strings.Fields(s), " ")
	return truncateRunes(s, limit)
}

func truncateRunes(s string, limit int) string {
	if utf8.RuneCountInString(s) <= limit {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:limit])) + "…"
}

// formatWebSearchResult renders a compact, engine-neutral result.
func formatWebSearchResult(engine string, req webSearchRequest, res *webSearchResult, notes []string) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "web_search (%s): %s\n", engine, req.Query)
	for _, n := range notes {
		fmt.Fprintf(&sb, "Note: %s\n", n)
	}

	if res.Answer != "" {
		sb.WriteString("\nAnswer:\n")
		sb.WriteString(truncateRunes(strings.TrimSpace(res.Answer), webSearchAnswerChars))
		sb.WriteString("\n")
		if len(res.Citations) > 0 {
			titles := make(map[string]string, len(res.Items))
			for _, it := range res.Items {
				titles[it.URL] = it.Title
			}
			sb.WriteString("\nSources:\n")
			for i, c := range res.Citations {
				if i >= req.MaxResults {
					break
				}
				if title := strings.TrimSpace(titles[c]); title != "" {
					fmt.Fprintf(&sb, "[%d] %s - %s\n", i+1, cleanSnippet(title, 120), c)
				} else {
					fmt.Fprintf(&sb, "[%d] %s\n", i+1, c)
				}
			}
		}
		return sb.String()
	}

	if len(res.Items) == 0 {
		sb.WriteString("No results found.\n")
		return sb.String()
	}
	sb.WriteString("\n")
	for i, it := range res.Items {
		if i >= req.MaxResults {
			break
		}
		title := cleanSnippet(it.Title, 150)
		if title == "" {
			title = it.URL
		}
		fmt.Fprintf(&sb, "%d. %s", i+1, title)
		if it.Date != "" {
			fmt.Fprintf(&sb, " (%s)", cleanSnippet(it.Date, 40))
		}
		fmt.Fprintf(&sb, "\n   %s\n", it.URL)
		if snip := cleanSnippet(it.Snippet, webSearchSnippetChars); snip != "" {
			fmt.Fprintf(&sb, "   %s\n", snip)
		}
	}
	return sb.String()
}
