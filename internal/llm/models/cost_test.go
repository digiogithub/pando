package models

import (
	"math"
	"testing"
)

func approx(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestAnthropicPricingMultipliers(t *testing.T) {
	for id, m := range AnthropicModels {
		if id == Claude3Haiku {
			// Historical list price: $0.30 write / $0.03 read on $0.25 input.
			continue
		}
		if !approx(m.CostPer1MInCached, m.CostPer1MIn*1.25) {
			t.Errorf("%s: 5m cache write = %v, want 1.25x input %v", id, m.CostPer1MInCached, m.CostPer1MIn*1.25)
		}
		ratio := m.CostPer1MOutCached / m.CostPer1MIn
		if !approx(ratio, 0.1) && !approx(ratio, 0.05) && !approx(ratio, 0.025) {
			t.Errorf("%s: cache read = %v (%.3fx input), want 0.1x/0.05x/0.025x", id, m.CostPer1MOutCached, ratio)
		}
	}
}

func TestAnthropicVerifiedPrices(t *testing.T) {
	cases := []struct {
		id                   ModelID
		in, out, write, read float64
	}{
		{Claude45Opus, 5, 25, 6.25, 0.50},
		{Claude45Haiku, 1, 5, 1.25, 0.10},
		{Claude46Sonnet, 3, 15, 3.75, 0.30},
		{Claude55Opus, 4, 20, 5, 0.20},
		{Claude55Sonnet, 2, 10, 2.5, 0.10},
		{Claude52Fable, 8, 40, 10, 0.20},
	}
	for _, c := range cases {
		m := AnthropicModels[c.id]
		if !approx(m.CostPer1MIn, c.in) || !approx(m.CostPer1MOut, c.out) ||
			!approx(m.CostPer1MInCached, c.write) || !approx(m.CostPer1MOutCached, c.read) {
			t.Errorf("%s = %v/%v/%v/%v, want %v/%v/%v/%v", c.id, m.CostPer1MIn, m.CostPer1MOut,
				m.CostPer1MInCached, m.CostPer1MOutCached, c.in, c.out, c.write, c.read)
		}
	}
	if !AnthropicModels[Claude45Haiku].CanReason {
		t.Error("Claude Haiku 4.5 supports extended thinking")
	}
}

func TestUsageCostSplitsCacheWritesByTTL(t *testing.T) {
	m := AnthropicModels[Claude46Sonnet] // $3 in, $15 out, $3.75 5m, $6 1h, $0.30 read
	got := m.UsageCost(UsageTokens{Input: 1e6, Output: 1e6, CacheWrite: 3e6, CacheWrite1h: 1e6, CacheRead: 1e6})
	want := 3 + 15 + 2*3.75 + 6 + 0.30
	if !approx(got, want) {
		t.Fatalf("cost = %v, want %v", got, want)
	}
	// 1h tokens are clamped to the total cache write.
	got = m.UsageCost(UsageTokens{CacheWrite: 1e6, CacheWrite1h: 5e6})
	if !approx(got, 6) {
		t.Fatalf("clamped cost = %v, want 6", got)
	}
}

func TestUsageCostHaiku55LongContext(t *testing.T) {
	m := AnthropicModels[Claude55Haiku]
	short := m.UsageCost(UsageTokens{Input: 50_000, Output: 1_000})
	if want := (50_000*0.10 + 1_000*0.50) / 1e6; !approx(short, want) {
		t.Fatalf("short = %v, want %v", short, want)
	}
	// Cache reads count toward the 100K threshold.
	long := m.UsageCost(UsageTokens{Input: 10_000, CacheRead: 95_000, Output: 1_000})
	if want := (10_000*0.50 + 95_000*0.05 + 1_000*2.50) / 1e6; !approx(long, want) {
		t.Fatalf("long = %v, want %v", long, want)
	}
	// Other models have flat pricing.
	s := AnthropicModels[Claude55Sonnet]
	if got := s.UsageCost(UsageTokens{Input: 200_000}); !approx(got, 0.4) {
		t.Fatalf("sonnet long = %v, want 0.4", got)
	}
}

func TestBedrockCatalogue(t *testing.T) {
	if len(BedrockModels) == 0 {
		t.Fatal("empty Bedrock catalogue")
	}
	for id, m := range BedrockModels {
		if m.Provider != ProviderBedrock || m.ID != id {
			t.Errorf("%s: provider %s id %s", id, m.Provider, m.ID)
		}
		if _, _, _, ok := ParseAnthropicModelID(m.APIModel); !ok || m.APIModel[:10] != "anthropic." {
			t.Errorf("%s: bad base model id %q", id, m.APIModel)
		}
		if m.CostPer1MIn == 0 || m.ContextWindow == 0 {
			t.Errorf("%s: missing price or limits", id)
		}
		if _, ok := SupportedModels()[id]; !ok {
			t.Errorf("%s not registered in the catalogue", id)
		}
	}
}
