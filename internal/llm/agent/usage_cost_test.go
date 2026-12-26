package agent

import (
	"math"
	"testing"

	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/llm/provider"
)

func TestUsageCostBillsOneHourCacheWritesAtTwiceInput(t *testing.T) {
	m := models.AnthropicModels[models.Claude55Opus] // $4 in, $5 5m write, $8 1h write, $0.20 read, $20 out
	got := usageCost(m, provider.TokenUsage{
		InputTokens:           1_000_000,
		OutputTokens:          1_000_000,
		CacheCreationTokens:   2_000_000,
		CacheCreation1hTokens: 1_000_000,
		CacheReadTokens:       1_000_000,
	})
	want := 4.0 + 20 + 5 + 8 + 0.20
	if math.Abs(got-want) > 1e-9 {
		t.Fatalf("cost = %v, want %v", got, want)
	}
}
