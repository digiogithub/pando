package tools

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/permission"
)

func setWebSearchConfig(t *testing.T, brave, exa, perplexity bool) {
	t.Helper()
	prev := config.Get()
	t.Cleanup(func() { config.SetForTests(prev) })
	it := config.InternalToolsConfig{}
	if brave {
		it.BraveSearchEnabled, it.BraveAPIKey = true, "bk"
	}
	if exa {
		it.ExaSearchEnabled, it.ExaAPIKey = true, "ek"
	}
	if perplexity {
		it.PerplexitySearchEnabled, it.PerplexityAPIKey = true, "pk"
	}
	config.SetForTests(&config.Config{WorkingDir: t.TempDir(), InternalTools: it})
}

type searchCall struct {
	engine string
	req    webSearchRequest
}

// newFakeWebSearch returns a web_search tool whose backends record calls and
// fail for the engines listed in failing.
func newFakeWebSearch(t *testing.T, failing ...string) (*webSearchTool, *[]searchCall) {
	t.Helper()
	perms := newAnsweringPermissions(t, func(svc permission.Service, req permission.PermissionRequest) { svc.Grant(req) })
	tool := NewWebSearchTool(perms).(*webSearchTool)
	var calls []searchCall
	for _, eng := range []string{config.WebSearchEngineBrave, config.WebSearchEngineExa, config.WebSearchEnginePerplexity} {
		eng := eng
		tool.backends[eng] = func(ctx context.Context, _ *http.Client, apiKey string, req webSearchRequest) (*webSearchResult, error) {
			calls = append(calls, searchCall{eng, req})
			if slices.Contains(failing, eng) {
				return nil, errors.New("HTTP 500: boom")
			}
			res := &webSearchResult{Items: []webSearchItem{{Title: eng + " hit", URL: "https://" + eng + ".example/1", Snippet: "from " + eng}}}
			if eng == config.WebSearchEnginePerplexity {
				res.Answer = "synthesized answer"
				res.Citations = []string{"https://perplexity.example/1"}
			}
			return res, nil
		}
	}
	return tool, &calls
}

func runWebSearch(t *testing.T, tool BaseTool, name string, input any) ToolResponse {
	t.Helper()
	ctx := context.WithValue(context.Background(), SessionIDContextKey, "s1")
	ctx = context.WithValue(ctx, MessageIDContextKey, "m1")
	in, _ := json.Marshal(input)
	resp, err := tool.Run(ctx, ToolCall{ID: "c1", Name: name, Input: string(in)})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	return resp
}

func TestWebSearchOrder(t *testing.T) {
	all := []string{"brave", "exa", "perplexity"}
	cases := []struct {
		name       string
		configured []string
		preferred  string
		mode       string
		want       []string
	}{
		{"all links", all, "", "links", []string{"brave", "exa", "perplexity"}},
		{"all answer", all, "", "answer", []string{"perplexity", "brave", "exa"}},
		{"brave+exa answer", []string{"brave", "exa"}, "", "answer", []string{"brave", "exa"}},
		{"exa+perplexity links", []string{"exa", "perplexity"}, "", "links", []string{"exa", "perplexity"}},
		{"only perplexity links", []string{"perplexity"}, "", "links", []string{"perplexity"}},
		{"explicit exa", all, "exa", "links", []string{"exa", "brave", "perplexity"}},
		{"explicit brave in answer mode", all, "brave", "answer", []string{"brave", "perplexity", "exa"}},
		{"unconfigured preferred ignored", []string{"brave"}, "exa", "links", []string{"brave"}},
		{"none", nil, "", "links", []string{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := webSearchOrder(c.configured, c.preferred, c.mode)
			if !slices.Equal(got, c.want) {
				t.Fatalf("got %v, want %v", got, c.want)
			}
		})
	}
}

func TestWebSearchFallbackOnError(t *testing.T) {
	setWebSearchConfig(t, true, true, false)
	tool, calls := newFakeWebSearch(t, "brave")
	resp := runWebSearch(t, tool, WebSearchToolName, map[string]any{"query": "go generics"})
	if resp.IsError {
		t.Fatalf("unexpected error: %s", resp.Content)
	}
	if len(*calls) != 2 || (*calls)[0].engine != "brave" || (*calls)[1].engine != "exa" {
		t.Fatalf("calls = %+v", *calls)
	}
	if !strings.Contains(resp.Content, "web_search (exa)") || !strings.Contains(resp.Content, "brave failed") || !strings.Contains(resp.Content, "fell back to exa") {
		t.Fatalf("missing fallback note:\n%s", resp.Content)
	}
}

func TestWebSearchAllEnginesFail(t *testing.T) {
	setWebSearchConfig(t, true, true, false)
	tool, _ := newFakeWebSearch(t, "brave", "exa")
	resp := runWebSearch(t, tool, WebSearchToolName, map[string]any{"query": "q"})
	if !resp.IsError || !strings.Contains(resp.Content, "brave failed") || !strings.Contains(resp.Content, "exa failed") {
		t.Fatalf("want error naming both engines, got %q", resp.Content)
	}
}

func TestWebSearchAnswerMode(t *testing.T) {
	setWebSearchConfig(t, true, false, true)
	tool, calls := newFakeWebSearch(t)
	resp := runWebSearch(t, tool, WebSearchToolName, map[string]any{"query": "why", "mode": "answer"})
	if (*calls)[0].engine != "perplexity" {
		t.Fatalf("answer mode must route to perplexity first, calls = %+v", *calls)
	}
	if !strings.Contains(resp.Content, "Answer:\nsynthesized answer") || !strings.Contains(resp.Content, "[1] perplexity hit - https://perplexity.example/1") {
		t.Fatalf("answer output:\n%s", resp.Content)
	}

	// Answer mode without Perplexity returns links and says so.
	setWebSearchConfig(t, true, false, false)
	tool, _ = newFakeWebSearch(t)
	resp = runWebSearch(t, tool, WebSearchToolName, map[string]any{"query": "why", "mode": "answer"})
	if !strings.Contains(resp.Content, "answer mode needs Perplexity") || !strings.Contains(resp.Content, "1. brave hit") {
		t.Fatalf("links fallback output:\n%s", resp.Content)
	}
}

func TestWebSearchExplicitEngine(t *testing.T) {
	setWebSearchConfig(t, true, true, false)
	tool, calls := newFakeWebSearch(t)
	runWebSearch(t, tool, WebSearchToolName, map[string]any{"query": "q", "engine": "exa"})
	if (*calls)[0].engine != "exa" {
		t.Fatalf("explicit engine not used first: %+v", *calls)
	}
	resp := runWebSearch(t, tool, WebSearchToolName, map[string]any{"query": "q", "engine": "perplexity"})
	if !resp.IsError || !strings.Contains(resp.Content, "not configured") {
		t.Fatalf("unconfigured engine must be refused, got %q", resp.Content)
	}
}

func TestWebSearchLegacyNamesAndParams(t *testing.T) {
	setWebSearchConfig(t, true, true, true)
	tool, calls := newFakeWebSearch(t)

	// exa_search resolves to web_search and prefers Exa; legacy num_results honoured.
	if ResolveToolAlias(ExaSearchToolName) != WebSearchToolName {
		t.Fatal("exa_search must alias web_search")
	}
	runWebSearch(t, tool, ExaSearchToolName, map[string]any{"query": "q", "num_results": 3})
	if c := (*calls)[0]; c.engine != "exa" || c.req.MaxResults != 3 {
		t.Fatalf("legacy exa call = %+v", c)
	}

	// brave_search with freshness pw maps to recency week.
	*calls = nil
	runWebSearch(t, tool, BraveSearchToolName, map[string]any{"query": "q", "count": 50, "freshness": "pw"})
	if c := (*calls)[0]; c.engine != "brave" || c.req.Recency != "week" || c.req.MaxResults != webSearchMaxResults {
		t.Fatalf("legacy brave call = %+v", c)
	}

	// perplexity_search keeps answering.
	*calls = nil
	resp := runWebSearch(t, tool, PerplexitySearchToolName, map[string]any{"query": "q", "search_recency_filter": "hour"})
	if c := (*calls)[0]; c.engine != "perplexity" || c.req.Mode != "answer" || c.req.Recency != "day" {
		t.Fatalf("legacy perplexity call = %+v", c)
	}
	if !strings.Contains(resp.Content, "synthesized answer") {
		t.Fatalf("legacy perplexity output:\n%s", resp.Content)
	}
}

func TestWebSearchAliases(t *testing.T) {
	for _, name := range []string{"brave_search", "exa_search", "perplexity_search", "google_search", "WebSearch", "search_web"} {
		if got := ResolveToolAlias(name); got != WebSearchToolName {
			t.Errorf("ResolveToolAlias(%q) = %q, want web_search", name, got)
		}
	}
	if !IsBuiltinTool(WebSearchToolName) {
		t.Error("web_search must be a builtin")
	}
	if IsDeferredBuiltin(WebSearchToolName) {
		t.Error("web_search must stay always loaded")
	}
}

func TestWebSearchDomainsAndDefaults(t *testing.T) {
	req := normalizeWebSearchParams(webSearchParams{Query: " q ", Domains: json.RawMessage(`["https://go.dev/","pkg.go.dev"]`), Site: json.RawMessage(`"go.dev, github.com"`)})
	if req.Query != "q" || req.MaxResults != webSearchDefaultResults || req.Mode != "links" || req.Recency != "" {
		t.Fatalf("defaults: %+v", req)
	}
	if !slices.Equal(req.Domains, []string{"go.dev", "pkg.go.dev", "github.com"}) {
		t.Fatalf("domains = %v", req.Domains)
	}
	if got := siteOperators([]string{"a.com"}); got != " site:a.com" {
		t.Fatalf("site op = %q", got)
	}
	if got := siteOperators([]string{"a.com", "b.org"}); got != " (site:a.com OR site:b.org)" {
		t.Fatalf("site ops = %q", got)
	}
}

func TestWebSearchSchemaEnumListsConfiguredEngines(t *testing.T) {
	tool := NewWebSearchTool(nil)

	setWebSearchConfig(t, true, false, false)
	info := tool.Info()
	if _, ok := info.Parameters["engine"]; ok {
		t.Fatal("single engine: engine parameter must be omitted")
	}
	if _, ok := info.Parameters["mode"]; ok {
		t.Fatal("no perplexity: mode parameter must be omitted")
	}

	setWebSearchConfig(t, true, true, false)
	enum := tool.Info().Parameters["engine"].(map[string]any)["enum"].([]string)
	if !slices.Equal(enum, []string{"auto", "brave", "exa"}) {
		t.Fatalf("enum = %v", enum)
	}

	setWebSearchConfig(t, false, true, true)
	info = tool.Info()
	enum = info.Parameters["engine"].(map[string]any)["enum"].([]string)
	if !slices.Equal(enum, []string{"auto", "exa", "perplexity"}) {
		t.Fatalf("enum = %v", enum)
	}
	if _, ok := info.Parameters["mode"]; !ok || !strings.Contains(info.Description, `mode "answer"`) {
		t.Fatal("perplexity configured: mode parameter and hint expected")
	}
	if info.Name != WebSearchToolName || !slices.Equal(info.Required, []string{"query"}) {
		t.Fatalf("info = %+v", info)
	}
}

func TestWebSearchOutputCaps(t *testing.T) {
	setWebSearchConfig(t, true, false, false)
	tool, _ := newFakeWebSearch(t)
	long := strings.Repeat("<strong>word</strong> ", 400)
	tool.backends["brave"] = func(context.Context, *http.Client, string, webSearchRequest) (*webSearchResult, error) {
		res := &webSearchResult{}
		for i := 0; i < 40; i++ {
			res.Items = append(res.Items, webSearchItem{Title: "T", URL: "https://x.example/", Date: "2026-01-02", Snippet: long})
		}
		return res, nil
	}
	resp := runWebSearch(t, tool, WebSearchToolName, map[string]any{"query": "q", "max_results": 99})
	if strings.Contains(resp.Content, "21. T") || !strings.Contains(resp.Content, "20. T (2026-01-02)") {
		t.Fatalf("results not capped at 20:\n%.400s", resp.Content)
	}
	if strings.Contains(resp.Content, "<strong>") {
		t.Fatal("markup not stripped")
	}
	for _, line := range strings.Split(resp.Content, "\n") {
		if n := utf8.RuneCountInString(strings.TrimSpace(line)); n > webSearchSnippetChars+1 {
			t.Fatalf("line of %d runes exceeds snippet cap", n)
		}
	}
	if len(resp.Content) > 20*(webSearchSnippetChars+80) {
		t.Fatalf("output too large: %d bytes", len(resp.Content))
	}
}

func TestExaBackendRequestCaps(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-key") != "ek" {
			t.Errorf("api key header = %q", r.Header.Get("x-api-key"))
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.Write([]byte(`{"results":[{"title":"Doc","url":"https://go.dev/doc","publishedDate":"2026-03-04T00:00:00.000Z","highlights":["one","two"]}]}`))
	}))
	defer srv.Close()
	prev := exaSearchAPIURL
	exaSearchAPIURL = srv.URL
	t.Cleanup(func() { exaSearchAPIURL = prev })

	res, err := exaSearch(context.Background(), srv.Client(), "ek", webSearchRequest{Query: "q", MaxResults: 5, Recency: "week", Domains: []string{"go.dev"}})
	if err != nil {
		t.Fatal(err)
	}
	if got["numResults"] != float64(5) || got["includeDomains"] == nil || got["startPublishedDate"] == nil {
		t.Fatalf("request = %v", got)
	}
	hl := got["contents"].(map[string]any)["highlights"].(map[string]any)
	if hl["maxCharacters"] != float64(exaHighlightMaxChars) {
		t.Fatalf("highlights = %v", hl)
	}
	if len(res.Items) != 1 || res.Items[0].Date != "2026-03-04" || res.Items[0].Snippet != "one … two" {
		t.Fatalf("items = %+v", res.Items)
	}
}

func TestBraveBackendErrorStatus(t *testing.T) {
	var query string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.RawQuery
		w.WriteHeader(http.StatusTooManyRequests)
		w.Write([]byte("rate limited"))
	}))
	defer srv.Close()
	prev := braveSearchAPIURL
	braveSearchAPIURL = srv.URL
	t.Cleanup(func() { braveSearchAPIURL = prev })

	_, err := braveSearch(context.Background(), srv.Client(), "bk", webSearchRequest{Query: "q", MaxResults: 8, Recency: "month", Domains: []string{"go.dev"}})
	if err == nil || !strings.Contains(err.Error(), "HTTP 429") {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(query, "freshness=pm") || !strings.Contains(query, "count=8") || !strings.Contains(query, "site%3Ago.dev") {
		t.Fatalf("query = %s", query)
	}
}

// TestWebSearchNeverContactsUnconfiguredEngines guards the owner rule that
// web_search only calls services that are both enabled and keyed.
func TestWebSearchNeverContactsUnconfiguredEngines(t *testing.T) {
	prev := config.Get()
	t.Cleanup(func() { config.SetForTests(prev) })
	// Brave enabled without a key, Exa and Perplexity keyed but disabled:
	// none of them counts as configured.
	config.SetForTests(&config.Config{WorkingDir: t.TempDir(), InternalTools: config.InternalToolsConfig{
		BraveSearchEnabled: true,
		ExaAPIKey:          "ek",
		PerplexityAPIKey:   "pk",
	}})
	tool, calls := newFakeWebSearch(t)
	resp := runWebSearch(t, tool, WebSearchToolName, map[string]any{"query": "go generics"})
	if !resp.IsError || len(*calls) != 0 {
		t.Fatalf("no engine is enabled+keyed: want error and no calls, got error=%v calls=%v", resp.IsError, *calls)
	}

	// Only Exa configured: explicit, legacy and answer-mode requests must
	// never reach Brave or Perplexity.
	setWebSearchConfig(t, false, true, false)
	inputs := []struct {
		name  string
		input map[string]any
	}{
		{WebSearchToolName, map[string]any{"query": "q"}},
		{WebSearchToolName, map[string]any{"query": "q", "mode": "answer"}},
		{WebSearchToolName, map[string]any{"query": "q", "engine": "brave"}},
		{WebSearchToolName, map[string]any{"query": "q", "engine": "perplexity", "mode": "answer"}},
		{"brave_search", map[string]any{"query": "q"}},
		{"perplexity_search", map[string]any{"query": "q"}},
	}
	for _, in := range inputs {
		tool, calls := newFakeWebSearch(t, config.WebSearchEngineExa) // Exa fails: no fallback may leave the configured set
		runWebSearch(t, tool, in.name, in.input)
		for _, c := range *calls {
			if c.engine != config.WebSearchEngineExa {
				t.Fatalf("%s %v contacted unconfigured engine %q", in.name, in.input, c.engine)
			}
		}
	}
}
