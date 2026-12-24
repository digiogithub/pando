package provider

import (
	"context"

	"github.com/anthropics/anthropic-sdk-go/option"
	"github.com/openai/openai-go"
	"github.com/openai/openai-go/responses"
	"github.com/openai/openai-go/shared"
	"google.golang.org/genai"
)

// Structured output (JSON schema response format).
//
// A caller that needs one JSON object back (the evaluator judge) attaches a
// JSONSchemaFormat to the request context with WithStructuredOutput. It is a
// per-call request rather than a client option because one provider client is
// shared by callers that want different shapes (the judge and the context
// trimmer use the same client). Each provider maps it to its native mechanism:
//
//   - OpenAI Chat Completions (and OpenAI-compatible endpoints such as Ollama,
//     Azure, Copilot non-Claude models): response_format json_schema.
//   - OpenAI / Copilot Responses API: text.format json_schema.
//   - Anthropic (direct, beta and Bedrock paths): output_config.format
//     json_schema (GA structured outputs).
//   - Gemini / Vertex AI: responseMimeType application/json +
//     responseJsonSchema.
//
// Providers without a mapping ignore it, so callers must keep parsing the
// answer leniently. An endpoint that rejects the field answers 400; callers
// are expected to retry once without it (see WithoutStructuredOutput).

// JSONSchemaFormat describes the JSON object a response must be.
type JSONSchemaFormat struct {
	// Name identifies the format (a-z, A-Z, 0-9, _ and -, at most 64 chars).
	Name string
	// Description is optional guidance some providers pass to the model.
	Description string
	// Schema is the JSON Schema of the object. For strict mode every object
	// must list all its properties in "required" and set
	// "additionalProperties": false.
	Schema map[string]any
	// Strict asks for exact schema adherence where the provider supports it.
	Strict bool
}

type structuredOutputKey struct{}

// WithStructuredOutput returns a context that asks the provider for a response
// matching f. A nil f, or one without a schema, clears any earlier request.
func WithStructuredOutput(ctx context.Context, f *JSONSchemaFormat) context.Context {
	if f == nil || len(f.Schema) == 0 {
		return context.WithValue(ctx, structuredOutputKey{}, (*JSONSchemaFormat)(nil))
	}
	return context.WithValue(ctx, structuredOutputKey{}, f)
}

// WithoutStructuredOutput returns a context that carries no structured output
// request, for the plain-text retry after a provider rejected the format.
func WithoutStructuredOutput(ctx context.Context) context.Context {
	return WithStructuredOutput(ctx, nil)
}

// StructuredOutputFrom returns the structured output request of ctx, or nil.
func StructuredOutputFrom(ctx context.Context) *JSONSchemaFormat {
	if ctx == nil {
		return nil
	}
	f, _ := ctx.Value(structuredOutputKey{}).(*JSONSchemaFormat)
	if f == nil || len(f.Schema) == 0 {
		return nil
	}
	return f
}

func (f *JSONSchemaFormat) formatName() string {
	if f.Name == "" {
		return "response"
	}
	return f.Name
}

// applyChatResponseFormat sets response_format json_schema on a Chat
// Completions request when ctx asks for structured output.
func applyChatResponseFormat(ctx context.Context, params *openai.ChatCompletionNewParams) {
	f := StructuredOutputFrom(ctx)
	if f == nil {
		return
	}
	js := shared.ResponseFormatJSONSchemaJSONSchemaParam{
		Name:   f.formatName(),
		Schema: f.Schema,
	}
	if f.Strict {
		js.Strict = openai.Bool(true)
	}
	if f.Description != "" {
		js.Description = openai.String(f.Description)
	}
	params.ResponseFormat = openai.ChatCompletionNewParamsResponseFormatUnion{
		OfJSONSchema: &shared.ResponseFormatJSONSchemaParam{JSONSchema: js},
	}
}

// applyResponsesTextFormat sets text.format json_schema on a typed Responses
// API request when ctx asks for structured output.
func applyResponsesTextFormat(ctx context.Context, params *responses.ResponseNewParams) {
	f := StructuredOutputFrom(ctx)
	if f == nil {
		return
	}
	js := &responses.ResponseFormatTextJSONSchemaConfigParam{
		Name:   openai.String(f.formatName()),
		Schema: f.Schema,
	}
	if f.Strict {
		js.Strict = openai.Bool(true)
	}
	if f.Description != "" {
		js.Description = openai.String(f.Description)
	}
	params.Text.Format = responses.ResponseFormatTextConfigUnionParam{OfJSONSchema: js}
}

// responsesTextFormatBody is the raw-JSON text.format value of a Responses API
// request, or nil when f is nil.
func responsesTextFormatBody(f *JSONSchemaFormat) map[string]any {
	if f == nil {
		return nil
	}
	out := map[string]any{
		"type":   "json_schema",
		"name":   f.formatName(),
		"schema": f.Schema,
	}
	if f.Strict {
		out["strict"] = true
	}
	if f.Description != "" {
		out["description"] = f.Description
	}
	return out
}

// anthropicStructuredOutputOptions returns the request option that sets
// output_config.format when ctx asks for structured output. It merges with
// output_config.effort, which is set the same way.
func anthropicStructuredOutputOptions(ctx context.Context) []option.RequestOption {
	f := StructuredOutputFrom(ctx)
	if f == nil {
		return nil
	}
	return []option.RequestOption{option.WithJSONSet("output_config.format", map[string]any{
		"type":   "json_schema",
		"schema": f.Schema,
	})}
}

// applyGeminiResponseSchema asks Gemini for a JSON answer matching the schema
// when ctx asks for structured output.
func applyGeminiResponseSchema(ctx context.Context, cfg *genai.GenerateContentConfig) {
	f := StructuredOutputFrom(ctx)
	if f == nil || cfg == nil {
		return
	}
	cfg.ResponseMIMEType = "application/json"
	cfg.ResponseJsonSchema = f.Schema
}
