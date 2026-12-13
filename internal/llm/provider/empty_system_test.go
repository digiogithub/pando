package provider

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/message"
)

// Clean mode runs without a system prompt. Providers reject empty system blocks,
// so the field must be left out of the request.
func TestEmptySystemMessageIsOmitted(t *testing.T) {
	msgs := []message.Message{{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "hi"}}}}
	for _, sys := range []string{"", "sys prompt"} {
		opts := providerClientOptions{model: models.Model{APIModel: "claude-sonnet-4-6"}, systemMessage: sys}
		anth := &anthropicClient{providerOptions: opts}
		oai := &openaiClient{providerOptions: opts}
		cop := &copilotClient{providerOptions: opts}
		gem := &geminiClient{providerOptions: opts}

		for name, payload := range map[string]any{
			"anthropic":      anth.preparedMessages(nil, nil).System,
			"anthropic beta": anth.preparedMessagesBeta(nil, nil).System,
			"openai":         oai.convertMessages(msgs)[:len(oai.convertMessages(msgs))-1],
			"copilot":        cop.convertMessages(msgs)[:len(cop.convertMessages(msgs))-1],
			"gemini":         gem.systemInstruction(),
		} {
			raw, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			got := string(raw)
			if sys == "" && got != "null" && got != "[]" {
				t.Errorf("%s: empty system message sent as %s", name, got)
			}
			if sys != "" && !strings.Contains(got, sys) {
				t.Errorf("%s: system message missing from %s", name, got)
			}
		}
	}
}
