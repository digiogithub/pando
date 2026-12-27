package llmproxy

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws/protocol/eventstream"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/llm/provider"
)

func bedrockChunkFrame(t *testing.T, event string) []byte {
	t.Helper()
	payload, _ := json.Marshal(map[string]string{"bytes": base64.StdEncoding.EncodeToString([]byte(event))})
	var buf bytes.Buffer
	msg := eventstream.Message{Payload: payload}
	msg.Headers.Set(":message-type", eventstream.StringValue("event"))
	msg.Headers.Set(":event-type", eventstream.StringValue("chunk"))
	msg.Headers.Set(":content-type", eventstream.StringValue("application/json"))
	if err := eventstream.NewEncoder().Encode(&buf, msg); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func bedrockUpstreamFor(t *testing.T, baseURL string) *provider.AnthropicUpstream {
	t.Helper()
	t.Setenv("AWS_REGION", "us-east-1")
	t.Setenv("PANDO_BEDROCK_INFERENCE_PROFILE", "none")
	up, ok := provider.NativeAnthropicUpstream(
		config.ProviderAccount{ID: "aws", Type: models.ProviderBedrock, APIKey: "brk-key", BaseURL: baseURL},
		models.Model{ID: "bedrock.claude", APIModel: "anthropic.claude-haiku-4-5-20251001-v1:0", Provider: models.ProviderBedrock},
	)
	if !ok || up.Kind != provider.AnthropicUpstreamBedrock {
		t.Fatalf("bedrock Claude should be a native upstream, got %+v %v", up, ok)
	}
	return up
}

func TestBedrockPassthroughStream(t *testing.T) {
	var gotPath, gotAuth string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAuth = r.URL.Path, r.Header.Get("Authorization")
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		w.Header().Set("Content-Type", "application/vnd.amazon.eventstream")
		w.Write(bedrockChunkFrame(t, `{"type":"message_start","message":{"id":"m1","usage":{"input_tokens":3}}}`))
		w.Write(bedrockChunkFrame(t, `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}`))
		w.Write(bedrockChunkFrame(t, `{"type":"message_stop"}`))
	}))
	defer srv.Close()

	up := bedrockUpstreamFor(t, srv.URL)
	body := `{"model":"claude-haiku-4-5","stream":true,"max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`
	r := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
	r.Header.Set("Anthropic-Beta", "context-management-2025-06-27")
	rec := httptest.NewRecorder()
	(&LLMProxyServer{config: ProxyConfig{}}).forwardAnthropic(rec, r, up, []byte(body), "/v1/messages")

	if !strings.HasSuffix(gotPath, "/invoke-with-response-stream") || !strings.Contains(gotPath, "anthropic.claude-haiku-4-5") {
		t.Fatalf("path = %q", gotPath)
	}
	if gotAuth != "Bearer brk-key" {
		t.Fatalf("auth = %q", gotAuth)
	}
	if _, ok := gotBody["model"]; ok {
		t.Fatal("model must move to the URL")
	}
	if _, ok := gotBody["stream"]; ok {
		t.Fatal("stream must not be in the body")
	}
	if gotBody["anthropic_version"] != "bedrock-2023-05-31" {
		t.Fatalf("anthropic_version = %v", gotBody["anthropic_version"])
	}
	if betas, _ := gotBody["anthropic_beta"].([]any); len(betas) != 1 || betas[0] != "context-management-2025-06-27" {
		t.Fatalf("anthropic_beta = %v", gotBody["anthropic_beta"])
	}

	out := rec.Body.String()
	if ct := rec.Header().Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content-type = %q", ct)
	}
	want := "event: message_start\n"
	if !strings.HasPrefix(out, want) || strings.Count(out, "event: ") != 3 || !strings.Contains(out, `"text":"hi"`) {
		t.Fatalf("sse body:\n%s", out)
	}
}

func TestBedrockPassthroughErrorShape(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Amzn-Errortype", "ThrottlingException:http://internal.amazon.com/coral/com.amazon.bedrock/")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		w.Write([]byte(`{"message":"Too many tokens, please wait before trying again."}`))
	}))
	defer srv.Close()

	up := bedrockUpstreamFor(t, srv.URL)
	body := `{"model":"x","max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`
	rec := httptest.NewRecorder()
	(&LLMProxyServer{}).forwardAnthropic(rec, httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body)), up, []byte(body), "/v1/messages")

	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d", rec.Code)
	}
	var e struct {
		Type  string `json:"type"`
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil || e.Type != "error" || e.Error.Type != "rate_limit_error" || !strings.Contains(e.Error.Message, "Too many tokens") {
		t.Fatalf("error body = %s", rec.Body.String())
	}
}
