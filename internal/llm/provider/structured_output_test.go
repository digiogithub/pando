package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/message"
	"google.golang.org/genai"
)

func testFormat() *JSONSchemaFormat {
	return &JSONSchemaFormat{
		Name:   "verdict",
		Strict: true,
		Schema: map[string]any{
			"type":                 "object",
			"properties":           map[string]any{"ok": map[string]any{"type": "boolean"}},
			"required":             []any{"ok"},
			"additionalProperties": false,
		},
	}
}

func userText(s string) []message.Message {
	return []message.Message{{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: s}}}}
}

// bodyRecorder is an httptest server that stores every JSON request body and
// answers with fn.
type bodyRecorder struct {
	*httptest.Server
	mu     sync.Mutex
	bodies []map[string]any
}

func newBodyRecorder(t *testing.T, fn func(w http.ResponseWriter, r *http.Request)) *bodyRecorder {
	t.Helper()
	br := &bodyRecorder{}
	br.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var b map[string]any
		_ = json.Unmarshal(raw, &b)
		br.mu.Lock()
		br.bodies = append(br.bodies, b)
		br.mu.Unlock()
		fn(w, r)
	}))
	t.Cleanup(br.Close)
	return br
}

func (br *bodyRecorder) last(t *testing.T) map[string]any {
	t.Helper()
	br.mu.Lock()
	defer br.mu.Unlock()
	if len(br.bodies) == 0 {
		t.Fatal("no request recorded")
	}
	return br.bodies[len(br.bodies)-1]
}

func assertSchema(t *testing.T, where string, got any) {
	t.Helper()
	m, ok := got.(map[string]any)
	if !ok {
		t.Fatalf("%s: schema missing, got %#v", where, got)
	}
	if m["type"] != "object" || m["additionalProperties"] != false {
		t.Fatalf("%s: unexpected schema %#v", where, m)
	}
	if _, ok := m["properties"].(map[string]any)["ok"]; !ok {
		t.Fatalf("%s: schema lost its properties: %#v", where, m)
	}
}

const chatOKJSON = `{"id":"c","object":"chat.completion","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"{\"ok\":true}"}}]}`

func TestStructuredOutputFromContext(t *testing.T) {
	if StructuredOutputFrom(context.Background()) != nil {
		t.Fatal("empty context must carry no format")
	}
	ctx := WithStructuredOutput(context.Background(), testFormat())
	if f := StructuredOutputFrom(ctx); f == nil || f.Name != "verdict" {
		t.Fatalf("format not carried: %+v", f)
	}
	if StructuredOutputFrom(WithoutStructuredOutput(ctx)) != nil {
		t.Fatal("WithoutStructuredOutput must clear the format")
	}
	if StructuredOutputFrom(WithStructuredOutput(ctx, &JSONSchemaFormat{Name: "x"})) != nil {
		t.Fatal("a format without schema must count as none")
	}
}

func TestOpenAIChatSendsResponseFormatJSONSchema(t *testing.T) {
	br := newBodyRecorder(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, chatOKJSON)
	})
	o := newTestOpenAIClient(t, br.URL, models.Model{APIModel: "llama3", Provider: models.ProviderOpenAI})
	o.responsesEligible = false

	ctx := WithStructuredOutput(context.Background(), testFormat())
	resp, err := o.send(ctx, userText("x"), nil)
	if err != nil || resp.Content != `{"ok":true}` {
		t.Fatalf("send: %v %+v", err, resp)
	}
	rf, ok := br.last(t)["response_format"].(map[string]any)
	if !ok || rf["type"] != "json_schema" {
		t.Fatalf("response_format = %#v", br.last(t)["response_format"])
	}
	js := rf["json_schema"].(map[string]any)
	if js["name"] != "verdict" || js["strict"] != true {
		t.Fatalf("json_schema = %#v", js)
	}
	assertSchema(t, "chat", js["schema"])

	// Without the context value nothing is added.
	if _, err := o.send(context.Background(), userText("x"), nil); err != nil {
		t.Fatal(err)
	}
	if _, present := br.last(t)["response_format"]; present {
		t.Fatalf("response_format must be absent without a format: %#v", br.last(t))
	}
}

func TestOpenAIChatStreamSendsResponseFormat(t *testing.T) {
	br := newBodyRecorder(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, `data: {"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"role":"assistant","content":"{}"},"finish_reason":"stop"}]}`+"\n\n")
		io.WriteString(w, "data: [DONE]\n\n")
	})
	o := newTestOpenAIClient(t, br.URL, models.Model{APIModel: "llama3", Provider: models.ProviderOpenAI})
	o.responsesEligible = false
	if _, _, _, err := collect(t, o.stream(WithStructuredOutput(context.Background(), testFormat()), userText("x"), nil)); err != nil {
		t.Fatal(err)
	}
	rf, _ := br.last(t)["response_format"].(map[string]any)
	if rf == nil || rf["type"] != "json_schema" {
		t.Fatalf("stream response_format = %#v", br.last(t)["response_format"])
	}
}

func TestOpenAIResponsesSendsTextFormatJSONSchema(t *testing.T) {
	br := newBodyRecorder(t, func(w http.ResponseWriter, r *http.Request) {
		sse(w, `{"type":"response.output_text.delta","delta":"{}"}`,
			`{"type":"response.completed","response":{"status":"completed","output":[]}}`)
	})
	o := newTestOpenAIClient(t, br.URL, gpt5Model())
	o.options.verbosity = "low"
	if _, err := o.send(WithStructuredOutput(context.Background(), testFormat()), userText("x"), nil); err != nil {
		t.Fatal(err)
	}
	text, ok := br.last(t)["text"].(map[string]any)
	if !ok {
		t.Fatalf("text missing: %#v", br.last(t))
	}
	format := text["format"].(map[string]any)
	if format["type"] != "json_schema" || format["name"] != "verdict" || format["strict"] != true {
		t.Fatalf("text.format = %#v", format)
	}
	assertSchema(t, "responses", format["schema"])
	if text["verbosity"] != "low" {
		t.Fatalf("verbosity must be kept beside the format: %#v", text)
	}
}

func TestCopilotChatAndResponsesSendFormat(t *testing.T) {
	setProviderConfigForTests(t)
	br := newBodyRecorder(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/responses" {
			fmt.Fprint(w, `{"id":"resp_1","object":"response","created_at":1,"model":"m","status":"completed",
				"output":[{"type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"{}"}]}],
				"usage":{"input_tokens":1,"input_tokens_details":{"cached_tokens":0},"output_tokens":1,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":2}}`)
			return
		}
		io.WriteString(w, chatOKJSON)
	})
	ctx := WithStructuredOutput(context.Background(), testFormat())

	c := newTestCopilotClient(t, br.URL, reasoningCapableModel(), "low")
	if _, err := c.sendWithResponsesAPI(ctx, userText("x"), nil); err != nil {
		t.Fatal(err)
	}
	format, _ := br.last(t)["text"].(map[string]any)["format"].(map[string]any)
	if format == nil || format["type"] != "json_schema" {
		t.Fatalf("copilot responses text.format = %#v", br.last(t)["text"])
	}
	assertSchema(t, "copilot responses", format["schema"])

	params := c.preparedParams(nil, nil)
	applyChatResponseFormat(ctx, &params)
	raw, _ := json.Marshal(params)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	rf, _ := body["response_format"].(map[string]any)
	if rf == nil || rf["type"] != "json_schema" {
		t.Fatalf("copilot chat response_format = %#v", body["response_format"])
	}
}

func TestAnthropicSendsOutputConfigFormat(t *testing.T) {
	setTestConfig(t)
	for _, tc := range []struct {
		name string
		opts anthropicOptions
		sse  bool
	}{
		{"send", anthropicOptions{}, false},
		{"stream", anthropicOptions{}, true},
		{"beta", anthropicOptions{cacheTTL1h: true}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := okMessageJSON
			if tc.sse {
				body = okSSE
			}
			cs := newCaptureServer(t, capturedResp{status: 200, body: body, sse: tc.sse})
			a := cs.client(t, "claude-opus-4-8", 1_000_000, tc.opts)
			a.options.reasoningEffort = "low"
			ctx := WithStructuredOutput(context.Background(), testFormat())
			if tc.sse {
				if _, _, _, err := collect(t, a.stream(ctx, userText("x"), nil)); err != nil {
					t.Fatal(err)
				}
			} else if _, err := a.send(ctx, userText("x"), nil); err != nil {
				t.Fatal(err)
			}
			oc, ok := cs.bodies[0]["output_config"].(map[string]any)
			if !ok {
				t.Fatalf("output_config missing: %#v", cs.bodies[0])
			}
			format := oc["format"].(map[string]any)
			if format["type"] != "json_schema" {
				t.Fatalf("output_config.format = %#v", format)
			}
			assertSchema(t, "anthropic", format["schema"])
		})
	}
}

func TestAnthropicOmitsOutputFormatWithoutRequest(t *testing.T) {
	setTestConfig(t)
	cs := newCaptureServer(t, capturedResp{status: 200, body: okMessageJSON})
	a := cs.client(t, "claude-opus-4-8", 1_000_000, anthropicOptions{})
	if _, err := a.send(context.Background(), userText("x"), nil); err != nil {
		t.Fatal(err)
	}
	if oc, ok := cs.bodies[0]["output_config"].(map[string]any); ok {
		if _, present := oc["format"]; present {
			t.Fatalf("format must be absent: %#v", oc)
		}
	}
}

func TestGeminiSendsResponseJSONSchema(t *testing.T) {
	setProviderConfigForTests(t)
	br := newBodyRecorder(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"{\"ok\":true}"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":1}}`)
	})
	client, err := genai.NewClient(context.Background(), &genai.ClientConfig{
		APIKey:      "k",
		Backend:     genai.BackendGeminiAPI,
		HTTPOptions: genai.HTTPOptions{BaseURL: br.URL, APIVersion: "v1beta"},
	})
	if err != nil {
		t.Fatal(err)
	}
	g := &geminiClient{
		providerOptions: providerClientOptions{model: models.Model{APIModel: "gemini-2.0-flash"}, maxTokens: 256},
		client:          client,
	}
	resp, err := g.send(WithStructuredOutput(context.Background(), testFormat()), userText("x"), nil)
	if err != nil || resp.Content != `{"ok":true}` {
		t.Fatalf("send: %v %+v", err, resp)
	}
	gc, ok := br.last(t)["generationConfig"].(map[string]any)
	if !ok {
		t.Fatalf("generationConfig missing: %#v", br.last(t))
	}
	if gc["responseMimeType"] != "application/json" {
		t.Fatalf("responseMimeType = %#v", gc["responseMimeType"])
	}
	assertSchema(t, "gemini", gc["responseJsonSchema"])
}
