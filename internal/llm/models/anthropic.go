package models

const (
	ProviderAnthropic ModelProvider = "anthropic"

	// Claude 3 family
	Claude3Haiku   ModelID = "anthropic.claude-3-haiku-20240307"
	Claude3Opus    ModelID = "anthropic.claude-3-opus-20240229"
	Claude35Sonnet ModelID = "anthropic.claude-3-5-sonnet-20241022"
	Claude35Haiku  ModelID = "anthropic.claude-3-5-haiku-20241022"
	Claude37Sonnet ModelID = "anthropic.claude-3-7-sonnet-20250219"

	// Claude 4 family
	Claude4Sonnet  ModelID = "anthropic.claude-sonnet-4-20250514"
	Claude4Opus    ModelID = "anthropic.claude-opus-4-20250514"
	Claude4Opus1   ModelID = "anthropic.claude-opus-4-1-20250805"
	Claude45Sonnet ModelID = "anthropic.claude-sonnet-4-5-20250929"
	Claude45Haiku  ModelID = "anthropic.claude-haiku-4-5-20251001"
	Claude45Opus   ModelID = "anthropic.claude-opus-4-5-20251101"
	Claude46Sonnet ModelID = "anthropic.claude-sonnet-4-6"
	Claude46Opus   ModelID = "anthropic.claude-opus-4-6"

	// Claude 5 family
	Claude55Opus   ModelID = "anthropic.claude-opus-5-5"
	Claude55Sonnet ModelID = "anthropic.claude-sonnet-5-5"
	Claude55Haiku  ModelID = "anthropic.claude-haiku-5-5"
	Claude52Fable  ModelID = "anthropic.claude-fable-5-2"
)

// AnthropicModels lists the curated Anthropic models. A live fetch of the
// Models API (max_input_tokens / max_tokens) overrides the context window and
// output cap of these entries, so the values below only matter offline.
//
// Limits (claude-api model table, 2026-11; Anthropic Models API):
//   - Claude 3 / 3.5 / 3.7, Claude 4.0-4.5: 200K context; DefaultMaxTokens is
//     the historical default, not the cap.
//   - Opus 4.6, Sonnet 4.6 and every Claude 5.x model: 1M context, 128K output.
//
// Cost fields follow Pando's naming (see Model.UsageCost): CostPer1MInCached is
// the 5-minute cache *write* price (1.25x input), CostPer1MOutCached the cache
// *read* price. The 1-hour cache write (2x input) is derived from CostPer1MIn.
// Prices verified 2026-12-26 against
// https://platform.claude.com/docs/en/about-claude/pricing : cache reads are
// 0.1x input except Opus 5.5 / Sonnet 5.5 (0.05x) and Fable 5.1+ (0.025x).
// Claude 3.x is no longer listed there; its rows keep the historical list
// prices with the same 1.25x / 0.1x multipliers. modelsdev_enrich only fills
// zero fields, so these values are authoritative.
var AnthropicModels = map[ModelID]Model{
	// ── Claude 3 ──────────────────────────────────────────────────────────
	Claude3Haiku: {
		ID:                  Claude3Haiku,
		Name:                "Claude 3 Haiku",
		Provider:            ProviderAnthropic,
		APIModel:            "claude-3-haiku-20240307",
		CostPer1MIn:         0.25,
		CostPer1MInCached:   0.3,
		CostPer1MOut:        1.25,
		CostPer1MOutCached:  0.03,
		ContextWindow:       200_000,
		DefaultMaxTokens:    4_096,
		SupportsAttachments: true,
	},
	Claude3Opus: {
		ID:                  Claude3Opus,
		Name:                "Claude 3 Opus",
		Provider:            ProviderAnthropic,
		APIModel:            "claude-3-opus-20240229",
		CostPer1MIn:         15.0,
		CostPer1MInCached:   18.75,
		CostPer1MOut:        75.0,
		CostPer1MOutCached:  1.5,
		ContextWindow:       200_000,
		DefaultMaxTokens:    4_096,
		SupportsAttachments: true,
	},
	Claude35Sonnet: {
		ID:                  Claude35Sonnet,
		Name:                "Claude 3.5 Sonnet",
		Provider:            ProviderAnthropic,
		APIModel:            "claude-3-5-sonnet-20241022",
		CostPer1MIn:         3.0,
		CostPer1MInCached:   3.75,
		CostPer1MOut:        15.0,
		CostPer1MOutCached:  0.3,
		ContextWindow:       200_000,
		DefaultMaxTokens:    8_192,
		SupportsAttachments: true,
	},
	Claude35Haiku: {
		ID:                  Claude35Haiku,
		Name:                "Claude 3.5 Haiku",
		Provider:            ProviderAnthropic,
		APIModel:            "claude-3-5-haiku-20241022",
		CostPer1MIn:         0.8,
		CostPer1MInCached:   1.0,
		CostPer1MOut:        4.0,
		CostPer1MOutCached:  0.08,
		ContextWindow:       200_000,
		DefaultMaxTokens:    8_192,
		SupportsAttachments: true,
	},
	Claude37Sonnet: {
		ID:                  Claude37Sonnet,
		Name:                "Claude 3.7 Sonnet",
		Provider:            ProviderAnthropic,
		APIModel:            "claude-3-7-sonnet-20250219",
		CostPer1MIn:         3.0,
		CostPer1MInCached:   3.75,
		CostPer1MOut:        15.0,
		CostPer1MOutCached:  0.3,
		ContextWindow:       200_000,
		DefaultMaxTokens:    32_000,
		CanReason:           true,
		SupportsAttachments: true,
	},

	// ── Claude 4 ──────────────────────────────────────────────────────────
	Claude4Sonnet: {
		ID:                  Claude4Sonnet,
		Name:                "Claude Sonnet 4",
		Provider:            ProviderAnthropic,
		APIModel:            "claude-sonnet-4-20250514",
		CostPer1MIn:         3.0,
		CostPer1MInCached:   3.75,
		CostPer1MOut:        15.0,
		CostPer1MOutCached:  0.3,
		ContextWindow:       200_000,
		DefaultMaxTokens:    32_000,
		CanReason:           true,
		SupportsAttachments: true,
	},
	Claude4Opus: {
		ID:                  Claude4Opus,
		Name:                "Claude Opus 4",
		Provider:            ProviderAnthropic,
		APIModel:            "claude-opus-4-20250514",
		CostPer1MIn:         15.0,
		CostPer1MInCached:   18.75,
		CostPer1MOut:        75.0,
		CostPer1MOutCached:  1.5,
		ContextWindow:       200_000,
		DefaultMaxTokens:    32_000,
		CanReason:           true,
		SupportsAttachments: true,
	},
	Claude4Opus1: {
		ID:                  Claude4Opus1,
		Name:                "Claude Opus 4.1",
		Provider:            ProviderAnthropic,
		APIModel:            "claude-opus-4-1-20250805",
		CostPer1MIn:         15.0,
		CostPer1MInCached:   18.75,
		CostPer1MOut:        75.0,
		CostPer1MOutCached:  1.5,
		ContextWindow:       200_000,
		DefaultMaxTokens:    32_000,
		CanReason:           true,
		SupportsAttachments: true,
	},
	Claude45Sonnet: {
		ID:                  Claude45Sonnet,
		Name:                "Claude Sonnet 4.5",
		Provider:            ProviderAnthropic,
		APIModel:            "claude-sonnet-4-5-20250929",
		CostPer1MIn:         3.0,
		CostPer1MInCached:   3.75,
		CostPer1MOut:        15.0,
		CostPer1MOutCached:  0.3,
		ContextWindow:       200_000,
		DefaultMaxTokens:    32_000,
		CanReason:           true,
		SupportsAttachments: true,
	},
	Claude45Haiku: {
		ID:                 Claude45Haiku,
		Name:               "Claude Haiku 4.5",
		Provider:           ProviderAnthropic,
		APIModel:           "claude-haiku-4-5-20251001",
		CostPer1MIn:        1.0,
		CostPer1MInCached:  1.25,
		CostPer1MOut:       5.0,
		CostPer1MOutCached: 0.1,
		ContextWindow:      200_000,
		DefaultMaxTokens:   32_000,
		// Manual extended thinking (budget_tokens); no effort parameter.
		CanReason:           true,
		SupportsAttachments: true,
	},
	Claude45Opus: {
		ID:                  Claude45Opus,
		Name:                "Claude Opus 4.5",
		Provider:            ProviderAnthropic,
		APIModel:            "claude-opus-4-5-20251101",
		CostPer1MIn:         5.0,
		CostPer1MInCached:   6.25,
		CostPer1MOut:        25.0,
		CostPer1MOutCached:  0.5,
		ContextWindow:       200_000,
		DefaultMaxTokens:    32_000,
		CanReason:           true,
		SupportsAttachments: true,
	},
	Claude46Sonnet: {
		ID:                  Claude46Sonnet,
		Name:                "Claude Sonnet 4.6",
		Provider:            ProviderAnthropic,
		APIModel:            "claude-sonnet-4-6",
		CostPer1MIn:         3.0,
		CostPer1MInCached:   3.75,
		CostPer1MOut:        15.0,
		CostPer1MOutCached:  0.3,
		ContextWindow:       1_000_000,
		DefaultMaxTokens:    128_000,
		CanReason:           true,
		SupportsAttachments: true,
	},
	Claude46Opus: {
		ID:                  Claude46Opus,
		Name:                "Claude Opus 4.6",
		Provider:            ProviderAnthropic,
		APIModel:            "claude-opus-4-6",
		CostPer1MIn:         5.0,
		CostPer1MInCached:   6.25,
		CostPer1MOut:        25.0,
		CostPer1MOutCached:  0.5,
		ContextWindow:       1_000_000,
		DefaultMaxTokens:    128_000,
		CanReason:           true,
		SupportsAttachments: true,
	},

	// ── Claude 5 ──────────────────────────────────────────────────────────
	Claude55Opus: {
		ID:                  Claude55Opus,
		Name:                "Claude Opus 5.5",
		Provider:            ProviderAnthropic,
		APIModel:            "claude-opus-5-5",
		CostPer1MIn:         4.0,
		CostPer1MInCached:   5.0,
		CostPer1MOut:        20.0,
		CostPer1MOutCached:  0.2,
		ContextWindow:       1_000_000,
		DefaultMaxTokens:    128_000,
		CanReason:           true,
		SupportsAttachments: true,
	},
	Claude55Sonnet: {
		ID:                  Claude55Sonnet,
		Name:                "Claude Sonnet 5.5",
		Provider:            ProviderAnthropic,
		APIModel:            "claude-sonnet-5-5",
		CostPer1MIn:         2.0,
		CostPer1MInCached:   2.5,
		CostPer1MOut:        10.0,
		CostPer1MOutCached:  0.1,
		ContextWindow:       1_000_000,
		DefaultMaxTokens:    128_000,
		CanReason:           true,
		SupportsAttachments: true,
	},
	Claude55Haiku: {
		ID:       Claude55Haiku,
		Name:     "Claude Haiku 5.5",
		Provider: ProviderAnthropic,
		APIModel: "claude-haiku-5-5",
		// Prompts up to 100K tokens. Prompts over 100K tokens pay 5x every
		// price ($0.50 / $0.625 / $0.05 / $2.50); see Model.UsageCost.
		CostPer1MIn:         0.1,
		CostPer1MInCached:   0.125,
		CostPer1MOut:        0.5,
		CostPer1MOutCached:  0.01,
		ContextWindow:       1_000_000,
		DefaultMaxTokens:    128_000,
		CanReason:           true,
		SupportsAttachments: true,
	},
	Claude52Fable: {
		ID:                  Claude52Fable,
		Name:                "Claude Fable 5.2",
		Provider:            ProviderAnthropic,
		APIModel:            "claude-fable-5-2",
		CostPer1MIn:         8.0,
		CostPer1MInCached:   10.0,
		CostPer1MOut:        40.0,
		CostPer1MOutCached:  0.2,
		ContextWindow:       1_000_000,
		DefaultMaxTokens:    128_000,
		CanReason:           true,
		SupportsAttachments: true,
	},
}
