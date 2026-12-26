package models

// UsageTokens is the token breakdown of one request, as reported by the
// provider. CacheWrite is every cache-creation token (all TTLs); CacheWrite1h is
// the part of CacheWrite written with the 1-hour TTL (Anthropic
// usage.cache_creation.ephemeral_1h_input_tokens), zero when unknown.
type UsageTokens struct {
	Input        int64
	Output       int64
	CacheWrite   int64
	CacheWrite1h int64
	CacheRead    int64
}

// Anthropic prompt-cache multipliers (platform.claude.com/docs/en/about-claude/pricing,
// verified 2026-12-26): a 1-hour cache write costs 2x the base input price.
const anthropicCacheWrite1hMultiplier = 2.0

// Claude Haiku 5.5 is priced by prompt length: a request whose prompt (input +
// cache writes + cache reads) is over 100,000 tokens pays 5x every price
// ($0.50 / $0.625 / $1 / $0.05 / $2.50 instead of $0.10 / $0.125 / $0.20 /
// $0.01 / $0.50 per MTok).
const (
	haiku55LongContextThreshold  = 100_000
	haiku55LongContextMultiplier = 5.0
)

// CacheWrite1hPricePer1M is the price per million tokens of a 1-hour cache
// write. It is 2x the base input price for every Claude model; for a model
// without a base input price it falls back to the 5-minute write price.
func (m Model) CacheWrite1hPricePer1M() float64 {
	if m.CostPer1MIn > 0 {
		return m.CostPer1MIn * anthropicCacheWrite1hMultiplier
	}
	return m.CostPer1MInCached
}

// priceMultiplier returns the long-context multiplier that applies to a request
// with the given prompt length (1 when the model has a flat price).
func (m Model) priceMultiplier(promptTokens int64) float64 {
	family, major, minor, ok := ParseAnthropicModelID(m.APIModel)
	if !ok {
		family, major, minor, ok = ParseAnthropicModelID(string(m.ID))
	}
	if ok && family == "haiku" && major == 5 && minor == 5 && promptTokens > haiku55LongContextThreshold {
		return haiku55LongContextMultiplier
	}
	return 1
}

// UsageCost returns the USD cost of one request. Pando's naming applies:
// CostPer1MInCached is the 5-minute cache write price and CostPer1MOutCached the
// cache read price; 1-hour cache writes are billed at CacheWrite1hPricePer1M.
func (m Model) UsageCost(u UsageTokens) float64 {
	w1h := u.CacheWrite1h
	if w1h < 0 {
		w1h = 0
	}
	if w1h > u.CacheWrite {
		w1h = u.CacheWrite
	}
	w5m := u.CacheWrite - w1h
	cost := m.CostPer1MIn*float64(u.Input) +
		m.CostPer1MOut*float64(u.Output) +
		m.CostPer1MInCached*float64(w5m) +
		m.CacheWrite1hPricePer1M()*float64(w1h) +
		m.CostPer1MOutCached*float64(u.CacheRead)
	return cost / 1e6 * m.priceMultiplier(u.Input+u.CacheWrite+u.CacheRead)
}
