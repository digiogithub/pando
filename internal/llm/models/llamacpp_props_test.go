package models

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestFetchLlamaCppModelsReadsSlotContext(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"qwen3-8b.gguf","object":"model","created":1,
				"architecture":{"input_modalities":["text"]},"meta":{"n_ctx_train":40960}}]}`))
		case "/props":
			_, _ = w.Write([]byte(`{"default_generation_settings":{"n_ctx":16384},"total_slots":4,
				"chat_template":"{% if enable_thinking %}<think>{% endif %}","modalities":{"vision":true}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	got, err := FetchModelsFromProvider(context.Background(), ProviderLlamaCpp, "", "", server.URL)
	if err != nil || len(got) != 1 {
		t.Fatalf("got %v, %v", got, err)
	}
	m := got[0]
	if m.ContextWindow != 16384 || !m.SupportsAttachments || !m.CanReason {
		t.Fatalf("model = %+v", m)
	}
}

func TestFetchLlamaCppModelsWithoutProps(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			_, _ = w.Write([]byte(`{"data":[
				{"id":"a","context_length":8192,"meta":{"n_ctx_train":131072},"architecture":{"input_modalities":["text","image"]}},
				{"id":"b","meta":{"n_ctx_train":32768}}]}`))
			return
		}
		t.Errorf("unexpected path %s (router mode must not call /props)", r.URL.Path)
		http.NotFound(w, r)
	}))
	defer server.Close()

	got, err := FetchModelsFromProvider(context.Background(), ProviderLlamaCpp, "", "", server.URL+"/v1")
	if err != nil || len(got) != 2 {
		t.Fatalf("got %v, %v", got, err)
	}
	if got[0].ContextWindow != 8192 || !got[0].SupportsAttachments {
		t.Errorf("a = %+v", got[0])
	}
	if got[1].ContextWindow != 32768 {
		t.Errorf("b = %+v", got[1])
	}
}

func TestResolveLlamaCppRawBaseURL(t *testing.T) {
	for in, want := range map[string]string{
		"":                      "http://localhost:8080",
		"http://host:8080/v1":   "http://host:8080",
		"http://host:8080":      "http://host:8080",
		"http://proxy/llama/v1": "http://proxy/llama",
	} {
		if got := ResolveLlamaCppRawBaseURL(in); got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
}

func TestConvertLocalModel(t *testing.T) {
	m := convertLocalModel(localModel{ID: "qwen2.5-coder-7b", LoadedContextLength: 32768, Type: "llm"})
	if m.DefaultMaxTokens != 8192 || m.CanReason || m.SupportsAttachments {
		t.Fatalf("coder = %+v", m)
	}
	m = convertLocalModel(localModel{ID: "deepseek-r1-distill-qwen-7b", Type: "vlm"})
	if m.ContextWindow != 4096 || m.DefaultMaxTokens != 1024 || !m.CanReason || !m.SupportsAttachments {
		t.Fatalf("r1 = %+v", m)
	}
	m = convertLocalModel(localModel{ID: "big", LoadedContextLength: 262144})
	if m.DefaultMaxTokens != 16384 {
		t.Fatalf("big = %+v", m)
	}
}
