package models

// Bedrock model IDs (bedrock-runtime). The base model IDs come from the
// "API model IDs" table of
// https://platform.claude.com/docs/en/build-with-claude/claude-on-amazon-bedrock-legacy
// (verified 2026-12-26). The provider adds the cross-region inference profile
// prefix (global., us., eu., jp., au., ...) at request time.
//
// Each ID is "bedrock." + the base model ID, the same "<provider>.<APIModel>"
// shape RefreshProviderModels gives listed models: the live Bedrock listing
// (FetchBedrockModels) then recognises these curated entries instead of
// registering a duplicate of each.
const (
	BedrockClaude52Fable  ModelID = "bedrock.anthropic.claude-fable-5-2"
	BedrockClaude55Opus   ModelID = "bedrock.anthropic.claude-opus-5-5"
	BedrockClaude55Sonnet ModelID = "bedrock.anthropic.claude-sonnet-5-5"
	BedrockClaude55Haiku  ModelID = "bedrock.anthropic.claude-haiku-5-5"
	BedrockClaude46Opus   ModelID = "bedrock.anthropic.claude-opus-4-6-v1"
	BedrockClaude46Sonnet ModelID = "bedrock.anthropic.claude-sonnet-4-6"
	BedrockClaude45Haiku  ModelID = "bedrock.anthropic.claude-haiku-4-5-20251001-v1:0"
)

// bedrockCatalogue maps each Bedrock entry to the first-party model it mirrors
// and its Bedrock base model ID.
var bedrockCatalogue = []struct {
	id      ModelID
	base    ModelID
	apiName string
}{
	{BedrockClaude52Fable, Claude52Fable, "anthropic.claude-fable-5-2"},
	{BedrockClaude55Opus, Claude55Opus, "anthropic.claude-opus-5-5"},
	{BedrockClaude55Sonnet, Claude55Sonnet, "anthropic.claude-sonnet-5-5"},
	{BedrockClaude55Haiku, Claude55Haiku, "anthropic.claude-haiku-5-5"},
	{BedrockClaude46Opus, Claude46Opus, "anthropic.claude-opus-4-6-v1"},
	{BedrockClaude46Sonnet, Claude46Sonnet, "anthropic.claude-sonnet-4-6"},
	{BedrockClaude45Haiku, Claude45Haiku, "anthropic.claude-haiku-4-5-20251001-v1:0"},
}

// BedrockModels is the curated Bedrock Claude catalogue, registered at
// startup before (and independently of) the live listing. Limits and capabilities mirror the first-party entries.
// Prices are Anthropic's list prices, which match Bedrock's global endpoint;
// regional (geographic) profiles carry a 10% premium on Claude 4.5+ that is
// not modelled here.
var BedrockModels = func() map[ModelID]Model {
	out := make(map[ModelID]Model, len(bedrockCatalogue))
	for _, e := range bedrockCatalogue {
		m := AnthropicModels[e.base]
		m.ID = e.id
		m.Name = "Bedrock: " + m.Name
		m.Provider = ProviderBedrock
		m.APIModel = e.apiName
		out[e.id] = m
	}
	return out
}()
