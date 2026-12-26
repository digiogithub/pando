package models

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const (
	ProviderLlamaCpp       ModelProvider = "llama-cpp"
	DefaultLlamaCppBaseURL               = "http://localhost:8080/v1"
)

// ResolveLlamaCppBaseURL returns the llama-server base URL, consulting the
// LLAMACPP_BASE_URL environment variable as a fallback before using the
// built-in default (http://localhost:8080/v1).
func ResolveLlamaCppBaseURL(configured string) string {
	baseURL := strings.TrimSpace(configured)
	if baseURL == "" {
		baseURL = strings.TrimSpace(os.Getenv("LLAMACPP_BASE_URL"))
	}
	if baseURL == "" {
		return DefaultLlamaCppBaseURL
	}

	parsed, err := url.Parse(baseURL)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return strings.TrimRight(baseURL, "/")
	}

	// Normalise to end with /v1 — llama-server serves the OpenAI-compat
	// API under that path prefix.
	switch strings.TrimRight(parsed.Path, "/") {
	case "", "/":
		parsed.Path = "/v1"
	case "/v1":
		// already correct
	default:
		// Keep whatever the user specified; they may have a reverse-proxy.
	}

	return strings.TrimRight(parsed.String(), "/")
}

// ResolveLlamaCppRawBaseURL returns the llama-server root URL (without the
// /v1 suffix) for native endpoints such as /props.
func ResolveLlamaCppRawBaseURL(configured string) string {
	base := ResolveLlamaCppBaseURL(configured)
	parsed, err := url.Parse(base)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return strings.TrimSuffix(strings.TrimRight(base, "/"), "/v1")
	}
	parsed.Path = strings.TrimSuffix(strings.TrimRight(parsed.Path, "/"), "/v1")
	return strings.TrimRight(parsed.String(), "/")
}

// llamaCppModelEntry is one /v1/models entry of llama-server.
type llamaCppModelEntry struct {
	ID      string `json:"id"`
	Created int64  `json:"created"`
	// ContextLength is the per-request usable context reported by the router
	// mode listing (slot context of the instance).
	ContextLength int64 `json:"context_length"`
	Architecture  struct {
		InputModalities []string `json:"input_modalities"`
	} `json:"architecture"`
	Meta struct {
		NCtxTrain int64 `json:"n_ctx_train"`
	} `json:"meta"`
}

func (e llamaCppModelEntry) fetched() FetchedModel {
	fm := FetchedModel{ID: e.ID, Name: e.ID, Created: e.Created}
	switch {
	case e.ContextLength > 0:
		fm.ContextWindow = e.ContextLength
	case e.Meta.NCtxTrain > 0:
		// Without runtime data the server runs with the trained context
		// (-c 0 = from the model); /props refines it below.
		fm.ContextWindow = e.Meta.NCtxTrain
	}
	if e.Meta.NCtxTrain > 0 && fm.ContextWindow > e.Meta.NCtxTrain {
		fm.ContextWindow = e.Meta.NCtxTrain
	}
	for _, m := range e.Architecture.InputModalities {
		if strings.EqualFold(m, "image") {
			fm.SupportsAttachments = true
		}
	}
	return fm
}

// parseLlamaCppModels parses llama-server's /v1/models listing.
func parseLlamaCppModels(body []byte) ([]FetchedModel, error) {
	var response struct {
		Data []llamaCppModelEntry `json:"data"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		return nil, fmt.Errorf("parse response: %w", err)
	}
	result := make([]FetchedModel, 0, len(response.Data))
	for _, m := range response.Data {
		result = append(result, m.fetched())
	}
	return result, nil
}

// llamaCppProps is the subset of llama-server's GET /props that Pando uses.
type llamaCppProps struct {
	DefaultGenerationSettings struct {
		// NCtx is the context of one slot: llama-server splits --ctx-size
		// across --parallel slots, so this is already the per-request window.
		NCtx int64 `json:"n_ctx"`
	} `json:"default_generation_settings"`
	TotalSlots       int    `json:"total_slots"`
	ChatTemplate     string `json:"chat_template"`
	ChatTemplateCaps struct {
		SupportsThinking      *bool    `json:"supports_thinking"`
		ReasoningEffortLevels []string `json:"reasoning_effort_levels"`
	} `json:"chat_template_caps"`
	Modalities struct {
		Vision bool `json:"vision"`
	} `json:"modalities"`
}

func fetchLlamaCppProps(ctx context.Context, apiKey, baseURL string) (llamaCppProps, bool) {
	endpoint, err := url.JoinPath(ResolveLlamaCppRawBaseURL(baseURL), "props")
	if err != nil {
		return llamaCppProps{}, false
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return llamaCppProps{}, false
	}
	if k := strings.TrimSpace(apiKey); k != "" {
		req.Header.Set("Authorization", "Bearer "+k)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return llamaCppProps{}, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return llamaCppProps{}, false
	}
	var props llamaCppProps
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&props); err != nil {
		return llamaCppProps{}, false
	}
	return props, true
}

// applyLlamaCppProps refines a listed model with /props: the slot context
// (never above what the listing reported from n_ctx_train or the router),
// vision, and reasoning when the chat template supports it.
func applyLlamaCppProps(fm FetchedModel, props llamaCppProps) FetchedModel {
	if n := props.DefaultGenerationSettings.NCtx; n > 0 {
		if fm.ContextWindow <= 0 || n < fm.ContextWindow {
			fm.ContextWindow = n
		}
	}
	if props.Modalities.Vision {
		fm.SupportsAttachments = true
	}
	caps := props.ChatTemplateCaps
	if (caps.SupportsThinking != nil && *caps.SupportsThinking) || len(caps.ReasoningEffortLevels) > 0 ||
		strings.Contains(props.ChatTemplate, "<think>") {
		fm.CanReason = true
	}
	return fm
}
