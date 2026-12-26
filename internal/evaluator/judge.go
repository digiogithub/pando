package evaluator

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"text/template"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/llm/provider"
	"github.com/digiogithub/pando/internal/message"
	"github.com/digiogithub/pando/internal/skills"
)

// DefaultJudgePrompt returns the built-in judge prompt template, used when
// no judgePromptTemplate file is configured.
func DefaultJudgePrompt() string { return defaultJudgePrompt }

const defaultJudgePrompt = `You are an expert AI assistant evaluator. Analyze this conversation transcript between an AI coding assistant and a user.

Template used: {{.TemplateName}} (version {{.TemplateVersion}})
User corrections detected: {{.Corrections}}
Total tokens used: {{.Tokens}}

Analyze the transcript and respond ONLY with a valid JSON object (no markdown, no explanation outside JSON):
{
  "reasoning": "brief explanation of what worked or did not work",
  "key_points": ["point1", "point2", "point3"],
  "new_skill": "optional: a 1-2 line instruction rule that would improve future sessions (empty string if none)",
{{- if .ActiveSkills}}
  "skill_patch": null,
{{- end}}
  "task_type": "one of: {{taskTypes .TaskTypes}}",
  "confidence": <number from 0 to 1, see CONFIDENCE below>
}

CONFIDENCE is the probability that the rule or patch you propose would improve
future sessions of this task type if it were added to the assistant's
instructions. It is about the proposal, not about how well this session went:
- 0.8-1.0: the session shows the failure (or the success) clearly, the cause is
  the assistant's behaviour, and the rule would plausibly change that behaviour
  in many later sessions.
- 0.5-0.7: plausible but seen once, or partly caused by the task itself.
- below 0.5: speculative, one-off or environment-specific. Use 0 when
  "new_skill" is empty and there is no skill patch.
Only proposals at 0.7 or above are kept for human review.

Focus on the following quality dimensions:

1. **Scope compliance**: Did the agent respect explicit boundaries set by the user? Look for phrases like "NO", "NEVER", "only change X", "do it directly", "don't write a script". Violations (e.g., generating a script when told not to) are serious failures.

2. **Step-by-step adherence**: When the user provided numbered or bulleted steps, did the agent follow them in order without skipping?

3. **Constraint handling**: Did the agent treat ALL-CAPS instructions and explicit prohibitions as hard constraints, or did it silently work around them?

4. **Anti-patterns to penalise**:
   - Generating automation scripts when the user asked for a direct action ("hazlo directamente", "do it yourself")
   - Adding unrequested features, refactors, or improvements outside the task scope
   - Substituting a different tool or approach than the one explicitly specified
   - Providing verbose summaries or post-action explanations when not requested
   - Asking redundant clarifying questions after sufficient context was already given

5. **Iterative correction handling**: When the user provided feedback or corrections (including in Spanish: "arréglalo", "así no", "está mal", "no era eso"), did the agent incorporate them precisely without drifting?

6. **Context utilisation**: Did the agent make use of provided file references, error messages, and project context, or did it ignore them?

If you identify a pattern that caused quality issues and is likely to recur in future sessions, encode it as a concise rule in "new_skill" (e.g., "Never generate a shell script when the user explicitly requests a direct action; perform the action using available tools instead.").
Write lessons, not logs: one durable rule plus one clause of why, phrased as guidance for future sessions. Do NOT capture negative claims about tools, environment or network failures, incident narration (dates, issue numbers, what happened today) or one-off details of this task. Leave "new_skill" empty when the only lesson is specific to this task.

GOOD rules (durable, behavioural, one clause of why):
- "Run the project's test command after editing code and before reporting the task done, because the user had to point out a failing build."
- "When the user lists numbered steps, perform them in that order and confirm each one, because skipping step 2 forced a redo."
BAD rules (do not write these):
- "The bash tool does not work in this repository." (a negative claim about a tool or the environment)
- "On 2026-03-04 the agent broke issue #123 while editing internal/foo.go." (incident narration and one-off details, not a lesson)

{{if .ActiveSkills -}}
ACTIVE SKILLS in this session (SKILL.md files the agent used):
{{range .ActiveSkills}}- {{.Name}} ({{.Path}})
{{end}}
Prefer improving one of these skills over proposing a new rule: set "skill_patch" to
{"skill": "<name from the list>", "old_string": "<exact excerpt of that SKILL.md>", "new_string": "<replacement>", "rationale": "<one sentence>"}
instead of "new_skill". "old_string" must be copied verbatim from the skill text below and occur exactly once; leave it empty only to add a genuinely new section at the end of the skill. Use null when no skill needs a change.
A GOOD patch replaces one vague line of the skill with a precise one, e.g. old_string "Run the tests." -> new_string "Run the tests with the project's test command and paste the failing output before fixing anything."
A BAD patch rewrites the whole skill, copies this session's transcript into it, or adds a note about today's incident.
{{range .ActiveSkills}}{{if .Body}}
--- BEGIN SKILL {{.Name}}{{if .Truncated}} (truncated){{end}} ---
{{.Body}}
--- END SKILL {{.Name}} ---
{{end}}{{end}}
{{end -}}
TRANSCRIPT:
{{.Transcript}}`

// JudgeMeta holds metadata passed to the judge prompt.
type JudgeMeta struct {
	TemplateName    string
	TemplateVersion int
	Corrections     int
	Tokens          int64
	Transcript      string
	// ActiveSkills are the patchable SKILL.md skills the session used.
	ActiveSkills []JudgeSkillRef
	// TaskTypes are the task labels the judge may answer with. They are the
	// labels of the task classifier used for injection, so a learned rule
	// lands in a task type that is actually injected. Empty means the default
	// classifier labels.
	TaskTypes []string
}

// defaultTaskTypes are the labels of the default task classifier patterns
// (config.EvaluatorConfig.TaskPatterns) plus the "general" fallback.
var defaultTaskTypes = []string{"code", "refactor", "debug", "explain", "test", "search", "general"}

// judgeTemplateFuncs are the functions available to judge prompt templates.
var judgeTemplateFuncs = template.FuncMap{
	"taskTypes": func(types []string) string {
		if len(types) == 0 {
			types = defaultTaskTypes
		}
		return strings.Join(types, ", ")
	},
}

// JudgeSkillRef names an active skill shown to the judge.
type JudgeSkillRef struct {
	Name string
	Path string
	// Body is the SKILL.md text shown to the judge so it can quote an exact
	// old_string (capped, see maxJudgeSkillBodyBytes).
	Body string
	// Truncated reports that Body was cut at the cap.
	Truncated bool
}

// renderJudgePrompt renders the judge prompt template with the given metadata.
func renderJudgePrompt(promptTemplate string, meta JudgeMeta) (string, error) {
	if promptTemplate == "" {
		promptTemplate = defaultJudgePrompt
	}
	t, err := template.New("judge").Funcs(judgeTemplateFuncs).Parse(promptTemplate)
	if err != nil {
		return "", fmt.Errorf("judge prompt template parse: %w", err)
	}
	var buf bytes.Buffer
	if err := t.Execute(&buf, meta); err != nil {
		return "", fmt.Errorf("judge prompt template execute: %w", err)
	}
	return buf.String(), nil
}

// parseJudgeOutput attempts to parse the LLM judge response as JudgeOutput JSON.
// It's lenient: if JSON parsing fails, it returns a result with the raw text as
// reasoning, confidence 0 and ParseError set, so the caller can log and record
// the failure instead of mistaking it for a low-confidence verdict.
func parseJudgeOutput(raw string) (*JudgeOutput, error) {
	// Try to find JSON in the response (model might wrap it)
	start := strings.Index(raw, "{")
	end := strings.LastIndex(raw, "}")
	if start == -1 || end == -1 || end <= start {
		msg := "no JSON object in judge response"
		if strings.TrimSpace(raw) == "" {
			msg = "empty judge response"
		}
		return &JudgeOutput{Reasoning: raw, Confidence: 0, ParseError: msg}, nil
	}
	jsonStr := raw[start : end+1]

	var out JudgeOutput
	if err := json.Unmarshal([]byte(jsonStr), &out); err != nil {
		return &JudgeOutput{Reasoning: raw, Confidence: 0, ParseError: "invalid judge JSON: " + err.Error()}, nil
	}
	out.ParseError = ""
	// Structured output has no null: an all-empty skill_patch object means
	// "no patch", the same as the null the prose prompt asks for.
	if p := out.SkillPatch; p != nil && strings.TrimSpace(p.Skill) == "" && p.OldString == "" && strings.TrimSpace(p.NewString) == "" {
		out.SkillPatch = nil
	}
	return &out, nil
}

// judgeSchemaName names the judge's structured output format.
const judgeSchemaName = "session_evaluation"

// judgeOutputSchema is the JSON Schema of the judge answer (JudgeOutput),
// sent to providers that support structured output. It is strict-compatible:
// every property is required and no object allows extra keys. skill_patch is
// offered only when the prompt lists active skills; it is an object with
// empty strings for "no patch" because a nullable union is not portable
// across providers.
func judgeOutputSchema(meta JudgeMeta) map[string]any {
	taskTypes := meta.TaskTypes
	if len(taskTypes) == 0 {
		taskTypes = defaultTaskTypes
	}
	enum := make([]any, 0, len(taskTypes))
	for _, t := range taskTypes {
		enum = append(enum, t)
	}
	str := func(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }
	props := map[string]any{
		"reasoning":  str("brief explanation of what worked or did not work"),
		"key_points": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
		"new_skill":  str("a 1-2 line instruction rule that would improve future sessions, or an empty string"),
		"task_type":  map[string]any{"type": "string", "enum": enum},
		"confidence": map[string]any{"type": "number", "description": "0.0 to 1.0: probability that the proposed rule or patch improves future sessions of this task type; 0 when there is no proposal"},
	}
	required := []any{"reasoning", "key_points", "new_skill", "task_type", "confidence"}
	if len(meta.ActiveSkills) > 0 {
		props["skill_patch"] = map[string]any{
			"type":        "object",
			"description": "an exact edit to one active SKILL.md; all fields empty when no skill needs a change",
			"properties": map[string]any{
				"skill":      str("name of the active skill, or empty"),
				"old_string": str("exact excerpt of the SKILL.md, or empty to append"),
				"new_string": str("replacement text, or empty"),
				"rationale":  str("one sentence, or empty"),
			},
			"required":             []any{"skill", "old_string", "new_string", "rationale"},
			"additionalProperties": false,
		}
		required = append(required, "skill_patch")
	}
	return map[string]any{
		"type":                 "object",
		"properties":           props,
		"required":             required,
		"additionalProperties": false,
	}
}

// structuredOutputRejected remembers, for the process lifetime, the judge
// models whose provider answered 400 to the structured output request, so
// the format is not sent (and the warning not logged) again.
var structuredOutputRejected sync.Map

// isFormatRejection reports whether err is a request rejection that may be
// caused by the structured output field (a 4xx other than auth, not-found or
// rate limit).
func isFormatRejection(err error) bool {
	return provider.ClassifyError(err) == provider.ErrorClassBadRequest
}

// judgeMaxOutputTokens is the judge's output budget. Reasoning models share it
// with their thinking, so 1024 was often spent before any JSON was written.
const judgeMaxOutputTokens = 4096

// judgeSystemMessage asks for bare JSON on every provider. Providers with a
// structured output mode also receive judgeOutputSchema; the instruction
// covers the ones without it.
const judgeSystemMessage = "You are a strict session evaluator. Reply with exactly one JSON object and nothing else: no markdown fences, no prose before or after it."

// Judge calls an LLM model to evaluate session quality.
type Judge struct {
	p provider.Provider
}

// newJudge creates a Judge from evaluator config.
// Returns nil (not an error) if no model is configured.
func newJudge(cfg config.EvaluatorConfig) (*Judge, error) {
	if cfg.Model == "" {
		return nil, nil
	}

	globalCfg := config.Get()
	if globalCfg == nil {
		return nil, nil
	}

	// Look up model in supported models; fall back to a minimal model struct for dynamic models.
	model, ok := models.SupportedModels()[cfg.Model]
	if !ok {
		providerName := models.ModelProvider(cfg.Provider)
		model = models.Model{
			ID:               cfg.Model,
			Name:             string(cfg.Model),
			Provider:         providerName,
			APIModel:         string(cfg.Model),
			DefaultMaxTokens: judgeMaxOutputTokens,
		}
	}

	// Override provider if explicitly configured.
	providerName := model.Provider
	if cfg.Provider != "" {
		providerName = models.ModelProvider(cfg.Provider)
	}

	// Resolve the provider account the way the agents do (account id of the
	// model, else the first account of the provider type), so the judge gets
	// the account's BaseURL, extra headers and other per-account settings:
	// an openai-compatible endpoint or a remote Ollama works for the judge too.
	acc, err := resolveJudgeAccount(model, providerName)
	if err != nil {
		return nil, fmt.Errorf("evaluator judge: %w", err)
	}
	if acc.Disabled {
		return nil, fmt.Errorf("evaluator judge: provider account %q is disabled", acc.ID)
	}
	if model.Provider != acc.Type {
		// A dynamic model whose provider was overridden: talk to the account's type.
		model.Provider = acc.Type
	}

	p, err := provider.NewProviderFromAccount(*acc, model, judgeMaxOutputTokens, judgeSystemMessage,
		// Keep reasoning short so the budget goes to the JSON answer. Each
		// provider applies its option only when the model can reason.
		provider.WithOpenAIOptions(provider.WithReasoningEffort("low")),
		provider.WithCopilotOptions(provider.WithCopilotReasoningEffort("low")),
		provider.WithAnthropicOptions(provider.WithAnthropicReasoningEffort("low")),
		provider.WithGeminiOptions(provider.WithGeminiReasoningEffort("low")),
	)
	if err != nil {
		return nil, fmt.Errorf("evaluator judge: create provider: %w", err)
	}

	return &Judge{p: p}, nil
}

// resolveJudgeAccount returns the provider account the judge model runs on:
// the model's own account when it is account-scoped and of the wanted
// provider, else the first enabled account of providerName (which falls back
// to the legacy providers map).
func resolveJudgeAccount(model models.Model, providerName models.ModelProvider) (*config.ProviderAccount, error) {
	if model.AccountID != "" && model.Provider == providerName {
		if acc, err := config.ResolveProviderAccountByID(model.AccountID); err == nil {
			return acc, nil
		}
	}
	acc, err := config.ResolveProviderAccountForType(providerName)
	if err != nil {
		return nil, fmt.Errorf("provider %q not configured: %w", providerName, err)
	}
	return acc, nil
}

// JudgeResult is a parsed judge answer plus the accounting of the call.
type JudgeResult struct {
	Output           *JudgeOutput
	Model            string
	PromptTokens     int64
	CompletionTokens int64
}

// ModelName returns the model ID the judge provider talks to ("" if unknown).
func (j *Judge) ModelName() string {
	if j == nil || j.p == nil {
		return ""
	}
	return string(j.p.Model().ID)
}

// Evaluate calls the judge model with the session transcript and returns structured output.
func (j *Judge) Evaluate(ctx context.Context, meta JudgeMeta, customPromptTemplate string) (*JudgeOutput, error) {
	res, err := j.EvaluateWithUsage(ctx, meta, customPromptTemplate)
	if err != nil || res == nil {
		return nil, err
	}
	return res.Output, nil
}

// EvaluateWithUsage is Evaluate plus the model name and token usage of the
// call. When the provider reports no usage the tokens are estimated.
func (j *Judge) EvaluateWithUsage(ctx context.Context, meta JudgeMeta, customPromptTemplate string) (*JudgeResult, error) {
	if j == nil {
		return nil, nil
	}

	prompt, err := renderJudgePrompt(customPromptTemplate, meta)
	if err != nil {
		return nil, fmt.Errorf("judge evaluate: render prompt: %w", err)
	}

	msgs := []message.Message{
		{
			Role:  message.User,
			Parts: []message.ContentPart{message.TextContent{Text: prompt}},
		},
	}

	resp, err := j.send(ctx, msgs, meta)
	if err != nil {
		return nil, fmt.Errorf("judge evaluate: send messages: %w", err)
	}

	out, err := parseJudgeOutput(resp.Content)
	if err != nil {
		return nil, err
	}
	if out.ParseError != "" && resp.FinishReason == message.FinishReasonMaxTokens {
		out.ParseError += " (output hit the max_tokens limit)"
	}
	res := &JudgeResult{
		Output:           out,
		Model:            j.ModelName(),
		PromptTokens:     resp.Usage.InputTokens + resp.Usage.CacheCreationTokens + resp.Usage.CacheReadTokens,
		CompletionTokens: resp.Usage.OutputTokens,
	}
	if res.PromptTokens == 0 {
		res.PromptTokens = int64(skills.EstimateTokens(prompt))
	}
	if res.CompletionTokens == 0 {
		res.CompletionTokens = int64(skills.EstimateTokens(resp.Content))
	}
	return res, nil
}

// send calls the judge model asking for judgeOutputSchema. When the provider
// rejects the request as malformed, the format is the likely cause: the call
// is retried once without it, and the model is not sent the format again.
func (j *Judge) send(ctx context.Context, msgs []message.Message, meta JudgeMeta) (*provider.ProviderResponse, error) {
	model := j.p.Model()
	key := string(model.Provider) + "|" + model.APIModel
	if _, rejected := structuredOutputRejected.Load(key); rejected {
		return j.p.SendMessages(provider.WithoutStructuredOutput(ctx), msgs, nil)
	}
	format := &provider.JSONSchemaFormat{
		Name:   judgeSchemaName,
		Schema: judgeOutputSchema(meta),
		Strict: true,
	}
	resp, err := j.p.SendMessages(provider.WithStructuredOutput(ctx, format), msgs, nil)
	if err == nil || !isFormatRejection(err) || ctx.Err() != nil {
		return resp, err
	}
	if _, loaded := structuredOutputRejected.LoadOrStore(key, true); !loaded {
		slog.Warn("evaluator: judge provider rejected structured output, falling back to prompt-only JSON",
			"provider", model.Provider, "model", model.APIModel, "err", err)
	}
	return j.p.SendMessages(provider.WithoutStructuredOutput(ctx), msgs, nil)
}
