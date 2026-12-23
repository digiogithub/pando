package models

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

// anthropicModelsServer serves two pages of the Anthropic Models API and
// records the query of every request.
func anthropicModelsServer(t *testing.T) (*httptest.Server, *[]string) {
	t.Helper()
	var queries []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-key") != "test-key" {
			t.Errorf("x-api-key = %q", r.Header.Get("x-api-key"))
		}
		queries = append(queries, r.URL.RawQuery)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("after_id") == "" {
			_, _ = w.Write([]byte(`{"data":[
				{"id":"claude-opus-5-5","display_name":"Claude Opus 5.5","max_input_tokens":1000000,"max_tokens":128000,
				 "capabilities":{"image_input":{"supported":true},
				   "thinking":{"supported":true,"types":{"enabled":{"supported":false},"adaptive":{"supported":true}}},
				   "effort":{"supported":true,"low":{"supported":true},"medium":{"supported":true},"high":{"supported":true},"xhigh":{"supported":true},"max":{"supported":true}}}},
				{"id":"claude-opus-9-1","display_name":""}
			],"has_more":true,"first_id":"claude-opus-5-5","last_id":"claude-opus-9-1"}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":[
			{"id":"claude-haiku-4-5-20251001","display_name":"Claude Haiku 4.5","max_input_tokens":200000,"max_tokens":64000,
			 "capabilities":{"image_input":{"supported":true},"thinking":{"supported":true},"effort":{"supported":false}}}
		],"has_more":false,"last_id":"claude-haiku-4-5-20251001"}`))
	}))
	t.Cleanup(server.Close)
	old := anthropicModelsURL
	anthropicModelsURL = server.URL + "/v1/models"
	t.Cleanup(func() { anthropicModelsURL = old })
	return server, &queries
}

func TestFetchAnthropicModelsParsesLimitsCapabilitiesAndPaginates(t *testing.T) {
	_, queries := anthropicModelsServer(t)

	got, err := fetchAnthropicModels(context.Background(), "test-key")
	if err != nil {
		t.Fatalf("fetchAnthropicModels() error = %v", err)
	}
	if len(*queries) != 2 {
		t.Fatalf("requests = %d (%v), want 2 pages", len(*queries), *queries)
	}
	if (*queries)[0] != "limit=1000" || (*queries)[1] != "after_id=claude-opus-9-1&limit=1000" {
		t.Fatalf("queries = %v", *queries)
	}
	if len(got) != 3 {
		t.Fatalf("len = %d, want 3", len(got))
	}

	tests := []struct {
		idx                  int
		id, name             string
		window, out          int64
		reason, effort, imgs bool
		efforts              []string
	}{
		{0, "claude-opus-5-5", "Claude Opus 5.5", 1_000_000, 128_000, true, true, true, []string{"low", "medium", "high", "xhigh", "max"}},
		{1, "claude-opus-9-1", "claude-opus-9-1", 0, 0, false, false, false, nil},
		{2, "claude-haiku-4-5-20251001", "Claude Haiku 4.5", 200_000, 64_000, true, false, true, nil},
	}
	for _, tc := range tests {
		m := got[tc.idx]
		if m.ID != tc.id || m.Name != tc.name {
			t.Errorf("[%d] id/name = %q/%q, want %q/%q", tc.idx, m.ID, m.Name, tc.id, tc.name)
		}
		if m.ContextWindow != tc.window || m.MaxOutputTokens != tc.out {
			t.Errorf("[%d] limits = %d/%d, want %d/%d", tc.idx, m.ContextWindow, m.MaxOutputTokens, tc.window, tc.out)
		}
		if m.CanReason != tc.reason || m.SupportsReasoningEffort != tc.effort || m.SupportsAttachments != tc.imgs {
			t.Errorf("[%d] flags reason/effort/img = %v/%v/%v, want %v/%v/%v", tc.idx,
				m.CanReason, m.SupportsReasoningEffort, m.SupportsAttachments, tc.reason, tc.effort, tc.imgs)
		}
		if !slices.Equal(m.ReasoningEfforts, tc.efforts) {
			t.Errorf("[%d] efforts = %v, want %v", tc.idx, m.ReasoningEfforts, tc.efforts)
		}
	}
}

func TestFetchAnthropicModelsStopsWhenCursorDoesNotAdvance(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		_, _ = w.Write([]byte(`{"data":[{"id":"claude-opus-5-5"}],"has_more":true,"last_id":"claude-opus-5-5"}`))
	}))
	defer server.Close()
	old := anthropicModelsURL
	anthropicModelsURL = server.URL
	t.Cleanup(func() { anthropicModelsURL = old })

	if _, err := fetchAnthropicModels(context.Background(), "k"); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("calls = %d, want 2 (second page repeats the cursor and stops)", calls)
	}
}

func TestApplyFetchedModelDefaults(t *testing.T) {
	tests := []struct {
		name        string
		in          Model
		window, out int64
		reason      bool
	}{
		{"new claude 5 id gets 1M/128K and reasoning", Model{Provider: ProviderAnthropic, APIModel: "claude-sonnet-5-7"}, 1_000_000, 128_000, true},
		{"future claude generation", Model{Provider: ProviderAnthropic, APIModel: "claude-opus-6"}, 1_000_000, 128_000, true},
		{"sonnet 4.6", Model{Provider: ProviderAnthropic, APIModel: "claude-sonnet-4-6"}, 1_000_000, 128_000, true},
		{"opus 4.1", Model{Provider: ProviderAnthropic, APIModel: "claude-opus-4-1-20250805"}, 200_000, 32_000, true},
		{"haiku 4.5 keeps thinking off", Model{Provider: ProviderAnthropic, APIModel: "claude-haiku-4-5"}, 200_000, 64_000, false},
		{"claude 3 has no family default", Model{Provider: ProviderAnthropic, APIModel: "claude-3-haiku-20240307"}, 128_000, 16_000, false},
		{"reported values win", Model{Provider: ProviderAnthropic, APIModel: "claude-opus-5-5", ContextWindow: 500_000, DefaultMaxTokens: 64_000}, 500_000, 64_000, true},
		{"claude on openrouter uses generic fallback", Model{Provider: ProviderOpenRouter, APIModel: "anthropic/claude-opus-5-5"}, 128_000, 16_000, false},
		{"unknown model generic fallback", Model{Provider: ProviderOpenAICompatible, APIModel: "minimax-m3"}, 128_000, 16_000, false},
		{"small reported window caps output", Model{Provider: ProviderOllama, APIModel: "tiny", ContextWindow: 8192}, 8192, 4096, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m := tc.in
			applyFetchedModelDefaults(&m)
			if m.ContextWindow != tc.window || m.DefaultMaxTokens != tc.out || m.CanReason != tc.reason {
				t.Fatalf("got %d/%d reason=%v, want %d/%d reason=%v", m.ContextWindow, m.DefaultMaxTokens, m.CanReason, tc.window, tc.out, tc.reason)
			}
		})
	}
}

func TestFetchedModelMaxOutputTokens(t *testing.T) {
	tests := []struct {
		reported, window, want int64
	}{
		{64_000, 128_000, 64_000},
		{0, 0, 16_000},
		{0, 128_000, 16_000},
		{0, 1_000_000, 16_000},
		{0, 32_768, 8_192},
		{0, 8_192, 4_096},
		{0, 4_096, 2_048},
	}
	for _, tc := range tests {
		if got := fetchedModelMaxOutputTokens(tc.reported, tc.window); got != tc.want {
			t.Errorf("fetchedModelMaxOutputTokens(%d, %d) = %d, want %d", tc.reported, tc.window, got, tc.want)
		}
	}
}

func TestRefreshProviderModelsOverlaysLiveLimitsOnStaticEntries(t *testing.T) {
	anthropicModelsServer(t)
	const staticID = Claude55Opus
	orig := SupportedModels()[staticID]
	t.Cleanup(func() {
		SetSupportedModels(AnthropicModels)
		pruneDynamicModelsForProvider(ProviderAnthropic, map[ModelID]struct{}{})
	})

	// Pretend the curated entry went stale.
	stale := orig
	stale.ContextWindow, stale.DefaultMaxTokens = 200_000, 32_000
	SetSupportedModel(stale)

	if err := RefreshProviderModels(context.Background(), ProviderAnthropic, "test-key", "", ""); err != nil {
		t.Fatal(err)
	}
	got := SupportedModels()[staticID]
	if got.ContextWindow != 1_000_000 || got.DefaultMaxTokens != 128_000 {
		t.Fatalf("static limits = %d/%d, want live 1000000/128000", got.ContextWindow, got.DefaultMaxTokens)
	}
	if !isStaticModel(staticID) {
		t.Fatal("overlay must keep the entry static")
	}
	if got.CostPer1MIn != orig.CostPer1MIn {
		t.Fatalf("curated cost changed: %v", got.CostPer1MIn)
	}

	// The unreported model got the family defaults.
	dyn := SupportedModels()[ModelID("anthropic.claude-opus-9-1")]
	if dyn.ContextWindow != 1_000_000 || dyn.DefaultMaxTokens != 128_000 || !dyn.CanReason {
		t.Fatalf("dynamic fallback = %d/%d reason=%v", dyn.ContextWindow, dyn.DefaultMaxTokens, dyn.CanReason)
	}
}

func TestModelFromFetchedAccountModelOverlaysLiveLimits(t *testing.T) {
	params := AccountModelRefreshParams{AccountID: "a2", ProviderType: ProviderAnthropic, AllAccountsOfType: 2}
	got := modelFromFetchedAccountModel(context.Background(), params, FetchedModel{
		ID: "claude-opus-4-5-20251101", ContextWindow: 300_000, MaxOutputTokens: 64_000,
	})
	if got.ContextWindow != 300_000 || got.DefaultMaxTokens != 64_000 {
		t.Fatalf("limits = %d/%d, want live 300000/64000", got.ContextWindow, got.DefaultMaxTokens)
	}
	if !got.CanReason || got.CostPer1MIn == 0 {
		t.Fatal("curated flags and costs must be kept")
	}
}

func TestStaticClaudeAndGeminiLimits(t *testing.T) {
	for _, id := range []ModelID{Claude46Opus, Claude46Sonnet, Claude55Opus, Claude55Sonnet, Claude55Haiku, Claude52Fable} {
		m, ok := SupportedModels()[id]
		if !ok {
			t.Fatalf("%s missing", id)
		}
		if m.ContextWindow != 1_000_000 || m.DefaultMaxTokens != 128_000 || !m.CanReason {
			t.Errorf("%s = %d/%d reason=%v, want 1000000/128000 reasoning", id, m.ContextWindow, m.DefaultMaxTokens, m.CanReason)
		}
	}
	for _, id := range []ModelID{Gemini25, Gemini25Flash, Gemini30ProPreview, Gemini30Flash, Gemini31ProPreviewBase} {
		if got := SupportedModels()[id].DefaultMaxTokens; got != 65_536 {
			t.Errorf("%s DefaultMaxTokens = %d, want 65536", id, got)
		}
	}
	if got := SupportedModels()[Gemini20Flash].DefaultMaxTokens; got != 8_192 {
		t.Errorf("gemini 2.0 flash DefaultMaxTokens = %d, want 8192", got)
	}
}

func TestImageLongSideLimitOpus5(t *testing.T) {
	for _, api := range []string{"claude-opus-5-5", "claude-opus-5", "claude-opus-5.5", "claude-sonnet-5-5", "claude-fable-5-2"} {
		if got := (Model{APIModel: api}).ImageLongSideLimit(); got != 2576 {
			t.Errorf("%s = %d, want 2576", api, got)
		}
	}
	if got := (Model{APIModel: "claude-opus-4-6"}).ImageLongSideLimit(); got != 1568 {
		t.Errorf("opus 4.6 = %d, want 1568", got)
	}
}
