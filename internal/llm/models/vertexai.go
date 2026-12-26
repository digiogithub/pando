package models

const (
	ProviderVertexAI ModelProvider = "vertexai"

	// Current Vertex AI Gemini models (Vertex AI model lifecycle page,
	// 2026-12). All are served on the "global" location, Pando's default.
	VertexAIGemini38Flash     ModelID = "vertexai.gemini-3.8-flash"
	VertexAIGemini35Flash     ModelID = "vertexai.gemini-3.5-flash"
	VertexAIGemini35FlashLite ModelID = "vertexai.gemini-3.5-flash-lite"
	VertexAIGemini31FlashLite ModelID = "vertexai.gemini-3.1-flash-lite"
	VertexAIGemini31ProPrev   ModelID = "vertexai.gemini-3.1-pro-preview"

	// Legacy ids. Their API models (gemini-2.5-*-preview, then the 2.5 GA
	// models retired 2026-10-20) are gone, so they resolve to the successors
	// Google routes them to and existing configs keep working.
	VertexAIGemini25Flash ModelID = "vertexai.gemini-2.5-flash"
	VertexAIGemini25      ModelID = "vertexai.gemini-2.5"
)

// Prices are the Vertex AI global-endpoint list prices for prompts up to 200K
// tokens (USD per 1M). CostPer1MOutCached holds the cache-read price, as for
// every provider (see agent.TrackUsage); implicit caching has no write cost.
var VertexAIGeminiModels = map[ModelID]Model{
	VertexAIGemini38Flash: {
		ID:                  VertexAIGemini38Flash,
		Name:                "VertexAI: Gemini 3.8 Flash",
		Provider:            ProviderVertexAI,
		APIModel:            "gemini-3.8-flash",
		CostPer1MIn:         1.50,
		CostPer1MOutCached:  0.15,
		CostPer1MOut:        7.50,
		ContextWindow:       1_000_000,
		DefaultMaxTokens:    65_536,
		CanReason:           true,
		SupportsAttachments: true,
	},
	VertexAIGemini35Flash: {
		ID:                  VertexAIGemini35Flash,
		Name:                "VertexAI: Gemini 3.5 Flash",
		Provider:            ProviderVertexAI,
		APIModel:            "gemini-3.5-flash",
		CostPer1MIn:         1.50,
		CostPer1MOutCached:  0.15,
		CostPer1MOut:        9.00,
		ContextWindow:       1_000_000,
		DefaultMaxTokens:    65_536,
		CanReason:           true,
		SupportsAttachments: true,
	},
	VertexAIGemini35FlashLite: {
		ID:                  VertexAIGemini35FlashLite,
		Name:                "VertexAI: Gemini 3.5 Flash Lite",
		Provider:            ProviderVertexAI,
		APIModel:            "gemini-3.5-flash-lite",
		CostPer1MIn:         0.30,
		CostPer1MOutCached:  0.03,
		CostPer1MOut:        2.50,
		ContextWindow:       1_000_000,
		DefaultMaxTokens:    65_536,
		CanReason:           true,
		SupportsAttachments: true,
	},
	VertexAIGemini31FlashLite: {
		ID:                  VertexAIGemini31FlashLite,
		Name:                "VertexAI: Gemini 3.1 Flash Lite",
		Provider:            ProviderVertexAI,
		APIModel:            "gemini-3.1-flash-lite",
		CostPer1MIn:         0.25,
		CostPer1MOutCached:  0.025,
		CostPer1MOut:        1.50,
		ContextWindow:       1_000_000,
		DefaultMaxTokens:    65_536,
		CanReason:           true,
		SupportsAttachments: true,
	},
	VertexAIGemini31ProPrev: {
		ID:                  VertexAIGemini31ProPrev,
		Name:                "VertexAI: Gemini 3.1 Pro Preview",
		Provider:            ProviderVertexAI,
		APIModel:            "gemini-3.1-pro-preview",
		CostPer1MIn:         2.00,
		CostPer1MOutCached:  0.20,
		CostPer1MOut:        12.00,
		ContextWindow:       1_000_000,
		DefaultMaxTokens:    65_536,
		CanReason:           true,
		SupportsAttachments: true,
	},
	VertexAIGemini25Flash: {
		ID:                  VertexAIGemini25Flash,
		Name:                "VertexAI: Gemini 3.5 Flash Lite (was 2.5 Flash)",
		Provider:            ProviderVertexAI,
		APIModel:            "gemini-3.5-flash-lite",
		CostPer1MIn:         0.30,
		CostPer1MOutCached:  0.03,
		CostPer1MOut:        2.50,
		ContextWindow:       1_000_000,
		DefaultMaxTokens:    65_536,
		CanReason:           true,
		SupportsAttachments: true,
	},
	VertexAIGemini25: {
		ID:                  VertexAIGemini25,
		Name:                "VertexAI: Gemini 3.8 Flash (was 2.5 Pro)",
		Provider:            ProviderVertexAI,
		APIModel:            "gemini-3.8-flash",
		CostPer1MIn:         1.50,
		CostPer1MOutCached:  0.15,
		CostPer1MOut:        7.50,
		ContextWindow:       1_000_000,
		DefaultMaxTokens:    65_536,
		CanReason:           true,
		SupportsAttachments: true,
	},
}
