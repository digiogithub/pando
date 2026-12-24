package evaluator

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/llm/provider"
	"github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/message"
)

// formatJudge records the structured output format of each call and answers
// with reply, or with rejectErr while a format is attached.
type formatJudge struct {
	mu        sync.Mutex
	formats   []*provider.JSONSchemaFormat
	reply     string
	rejectErr error
	model     string
}

func (f *formatJudge) SendMessages(ctx context.Context, _ []message.Message, _ []tools.BaseTool) (*provider.ProviderResponse, error) {
	format := provider.StructuredOutputFrom(ctx)
	f.mu.Lock()
	f.formats = append(f.formats, format)
	f.mu.Unlock()
	if format != nil && f.rejectErr != nil {
		return nil, f.rejectErr
	}
	return &provider.ProviderResponse{Content: f.reply}, nil
}

func (f *formatJudge) StreamResponse(context.Context, []message.Message, []tools.BaseTool) <-chan provider.ProviderEvent {
	return nil
}

func (f *formatJudge) Model() models.Model {
	return models.Model{ID: models.ModelID(f.model), APIModel: f.model, Provider: "fake"}
}

func TestJudgeRequestsStructuredOutput(t *testing.T) {
	fj := &formatJudge{model: "judge-structured", reply: `{"reasoning":"r","key_points":[],"new_skill":"","task_type":"code","confidence":0.7}`}
	j := &Judge{p: fj}
	out, err := j.Evaluate(context.Background(), JudgeMeta{Transcript: "t"}, "")
	if err != nil || out.ParseError != "" || out.Confidence != 0.7 {
		t.Fatalf("evaluate: %v %+v", err, out)
	}
	if len(fj.formats) != 1 || fj.formats[0] == nil {
		t.Fatalf("judge must attach a format: %+v", fj.formats)
	}
	f := fj.formats[0]
	if f.Name != judgeSchemaName || !f.Strict {
		t.Fatalf("format = %+v", f)
	}
	if f.Schema["additionalProperties"] != false {
		t.Fatalf("schema must be closed: %#v", f.Schema)
	}
	if _, ok := f.Schema["properties"].(map[string]any)["skill_patch"]; ok {
		t.Fatal("skill_patch must only be offered with active skills")
	}
}

func TestJudgeOutputSchemaStrictShape(t *testing.T) {
	s := judgeOutputSchema(JudgeMeta{ActiveSkills: []JudgeSkillRef{{Name: "go"}}, TaskTypes: []string{"code", "debug"}})
	props := s["properties"].(map[string]any)
	required := map[string]bool{}
	for _, r := range s["required"].([]any) {
		required[r.(string)] = true
	}
	for name := range props {
		if !required[name] {
			t.Fatalf("strict schema: property %q must be required", name)
		}
	}
	patch := props["skill_patch"].(map[string]any)
	if patch["additionalProperties"] != false || len(patch["required"].([]any)) != 4 {
		t.Fatalf("skill_patch = %#v", patch)
	}
	enum := props["task_type"].(map[string]any)["enum"].([]any)
	if len(enum) != 2 || enum[0] != "code" {
		t.Fatalf("task_type enum = %#v", enum)
	}
	if _, err := json.Marshal(s); err != nil {
		t.Fatal(err)
	}
}

func TestJudgeFallsBackWhenProviderRejectsFormat(t *testing.T) {
	fj := &formatJudge{
		model:     "judge-rejects-format",
		reply:     "Here is my verdict:\n```json\n{\"reasoning\":\"r\",\"task_type\":\"code\",\"confidence\":0.6}\n```",
		rejectErr: errors.New(`POST "/v1/chat/completions": 400 Bad Request {"error":{"message":"response_format is not supported"}}`),
	}
	t.Cleanup(func() { structuredOutputRejected.Delete("fake|judge-rejects-format") })
	j := &Judge{p: fj}

	out, err := j.Evaluate(context.Background(), JudgeMeta{Transcript: "t"}, "")
	if err != nil || out.ParseError != "" || out.Confidence != 0.6 {
		t.Fatalf("evaluate: %v %+v", err, out)
	}
	if len(fj.formats) != 2 || fj.formats[0] == nil || fj.formats[1] != nil {
		t.Fatalf("want one call with format then one without: %+v", fj.formats)
	}

	// The rejection is remembered: the next call goes straight to plain text.
	if _, err := j.Evaluate(context.Background(), JudgeMeta{Transcript: "t"}, ""); err != nil {
		t.Fatal(err)
	}
	if len(fj.formats) != 3 || fj.formats[2] != nil {
		t.Fatalf("format must not be retried after a rejection: %+v", fj.formats)
	}
}

func TestJudgeDoesNotRetryOtherErrors(t *testing.T) {
	fj := &formatJudge{model: "judge-auth", rejectErr: errors.New("401 Unauthorized: invalid api key")}
	j := &Judge{p: fj}
	if _, err := j.Evaluate(context.Background(), JudgeMeta{Transcript: "t"}, ""); err == nil {
		t.Fatal("auth error must surface")
	}
	if len(fj.formats) != 1 {
		t.Fatalf("calls = %d, want 1", len(fj.formats))
	}
}

func TestParseJudgeOutput_EmptySkillPatchIsNil(t *testing.T) {
	out, err := parseJudgeOutput(`{"reasoning":"r","skill_patch":{"skill":"","old_string":"","new_string":"","rationale":""},"confidence":0.5}`)
	if err != nil || out.SkillPatch != nil {
		t.Fatalf("empty skill_patch must normalise to nil: %v %+v", err, out.SkillPatch)
	}
	out, _ = parseJudgeOutput(`{"reasoning":"r","skill_patch":{"skill":"go","old_string":"a","new_string":"b","rationale":"c"},"confidence":0.5}`)
	if out.SkillPatch == nil || out.SkillPatch.Skill != "go" {
		t.Fatalf("real skill_patch lost: %+v", out.SkillPatch)
	}
}

func TestParseJudgeOutput_LegacyProseWrapped(t *testing.T) {
	out, err := parseJudgeOutput("Sure! Evaluation below.\n{\"reasoning\":\"ok\",\"key_points\":[\"a\"],\"task_type\":\"debug\",\"confidence\":0.8}\nHope this helps.")
	if err != nil || out.ParseError != "" || out.TaskType != "debug" || out.Confidence != 0.8 {
		t.Fatalf("legacy prose-wrapped JSON must still parse: %v %+v", err, out)
	}
}
