package prompt

import (
	"testing"

	"github.com/digiogithub/pando/internal/config"
	"github.com/stretchr/testify/assert"
)

func TestCapabilityDetectorNoCapabilities(t *testing.T) {
	t.Parallel()
	detector := NewCapabilityDetector(nil, nil, nil)
	caps := detector.Detect()

	assert.False(t, caps["remembrances"])
	assert.False(t, caps["orchestration"])
	assert.False(t, caps["web_search"])
	assert.False(t, caps["code_indexing"])
	assert.False(t, caps["lsp"])
}

func TestCapabilityDetectorRemembrances(t *testing.T) {
	t.Parallel()
	detector := NewCapabilityDetector(nil, []string{"remembrances"}, nil)
	caps := detector.Detect()

	assert.True(t, caps["remembrances"])
	assert.False(t, caps["orchestration"])
}

func TestCapabilityDetectorMesnada(t *testing.T) {
	t.Parallel()
	detector := NewCapabilityDetector(nil, []string{"mesnada"}, nil)
	caps := detector.Detect()

	assert.True(t, caps["orchestration"])
	assert.False(t, caps["remembrances"])
}

func TestCapabilityDetectorWebSearch(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		tools []string
	}{
		{"exa", []string{"exa_search"}},
		{"brave", []string{"brave_search"}},
		{"perplexity", []string{"perplexity_search"}},
		{"web_search", []string{"web_search"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			detector := NewCapabilityDetector(nil, nil, tt.tools)
			caps := detector.Detect()
			assert.True(t, caps["web_search"], "expected web_search for tool %v", tt.tools)
		})
	}
}

func TestCapabilityDetectorCodeIndexing(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		tools []string
	}{
		{"hybrid_search", []string{"code_hybrid_search"}},
		{"find_symbol", []string{"code_find_symbol"}},
		{"find_references", []string{"code_find_references"}},
		{"index_project", []string{"code_index_project"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			detector := NewCapabilityDetector(nil, nil, tt.tools)
			caps := detector.Detect()
			assert.True(t, caps["code_indexing"], "expected code_indexing for tool %v", tt.tools)
		})
	}
}

func TestCapabilityDetectorLSP(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{
		LSP: map[string]config.LSPConfig{
			"gopls": {Disabled: false},
		},
	}
	detector := NewCapabilityDetector(cfg, nil, nil)
	caps := detector.Detect()
	assert.True(t, caps["lsp"])
}

func TestCapabilityDetectorLSPDisabled(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{
		LSP: map[string]config.LSPConfig{
			"gopls": {Disabled: true},
		},
	}
	detector := NewCapabilityDetector(cfg, nil, nil)
	caps := detector.Detect()
	assert.False(t, caps["lsp"])
}

func TestCapabilityDetectorAllCapabilities(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{
		LSP: map[string]config.LSPConfig{
			"gopls": {Disabled: false},
		},
	}
	detector := NewCapabilityDetector(cfg,
		[]string{"remembrances", "mesnada"},
		[]string{"exa_search", "code_hybrid_search"},
	)
	caps := detector.Detect()

	assert.True(t, caps["remembrances"])
	assert.True(t, caps["orchestration"])
	assert.True(t, caps["web_search"])
	assert.True(t, caps["code_indexing"])
	assert.True(t, caps["lsp"])
}

func TestCapabilityDetectorCaseInsensitive(t *testing.T) {
	t.Parallel()
	detector := NewCapabilityDetector(nil,
		[]string{"Remembrances", "MESNADA"},
		[]string{"Exa_Search", "CODE_HYBRID_SEARCH"},
	)
	caps := detector.Detect()

	assert.True(t, caps["remembrances"])
	assert.True(t, caps["orchestration"])
	assert.True(t, caps["web_search"])
	assert.True(t, caps["code_indexing"])
}

func TestDetectWebSearchDetails(t *testing.T) {
	t.Parallel()
	detector := NewCapabilityDetector(nil, nil,
		[]string{"exa_search", "brave_search", "perplexity_search"},
	)
	brave, perplexity, exa := detector.DetectWebSearchDetails()
	assert.True(t, exa)
	assert.True(t, brave)
	assert.True(t, perplexity)
}

func TestDetectWebSearchDetailsPartial(t *testing.T) {
	t.Parallel()
	detector := NewCapabilityDetector(nil, nil, []string{"brave_search"})
	brave, perplexity, exa := detector.DetectWebSearchDetails()
	assert.False(t, exa)
	assert.True(t, brave)
	assert.False(t, perplexity)
}

func TestDetectWebSearchDetailsNone(t *testing.T) {
	t.Parallel()
	detector := NewCapabilityDetector(nil, nil, nil)
	brave, perplexity, exa := detector.DetectWebSearchDetails()
	assert.False(t, exa)
	assert.False(t, brave)
	assert.False(t, perplexity)
}

func TestDetectWebSearchDetailsUnifiedTool(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{InternalTools: config.InternalToolsConfig{
		BraveSearchEnabled: true, BraveAPIKey: "b",
		PerplexitySearchEnabled: true, PerplexityAPIKey: "p",
		ExaSearchEnabled: true, // no key: not configured
	}}
	brave, perplexity, exa := NewCapabilityDetector(cfg, nil, []string{"web_search"}).DetectWebSearchDetails()
	assert.True(t, brave)
	assert.True(t, perplexity)
	assert.False(t, exa)

	// Without the web_search tool, config alone does not enable anything.
	brave, perplexity, exa = NewCapabilityDetector(cfg, nil, []string{"view"}).DetectWebSearchDetails()
	assert.False(t, brave || perplexity || exa)
}

func TestRemembrancesKeywordMatchesAtSegmentBoundary(t *testing.T) {
	for _, tool := range []string{"kb_search_documents", "pando_kb_add_document"} {
		caps := NewCapabilityDetector(nil, nil, []string{tool}).Detect()
		assert.True(t, caps["remembrances"], tool)
	}
	caps := NewCapabilityDetector(nil, nil, []string{"desktopkb_type", "dkb_x"}).Detect()
	assert.False(t, caps["remembrances"])
}
