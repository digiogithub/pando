package llmproxy

// passthrough.go forwards Anthropic Messages requests unchanged to providers
// that serve the Messages API natively (Anthropic, Copilot Claude models,
// Ollama). Only the model id, the credential and the anthropic-beta list are
// rewritten; the response (JSON or SSE) is streamed back byte for byte. This is
// what makes Claude Code behave through the proxy as it does against the
// Anthropic API: prompt caching, thinking signatures, server tools, usage and
// count_tokens all survive. Other providers use the translating path in
// handlers_messages.go.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/digiogithub/pando/internal/llm/provider"
	"github.com/digiogithub/pando/internal/logging"
)

// maxMessagesBody bounds an inbound /v1/messages body (images and long
// conversations included).
const maxMessagesBody = 64 << 20

const defaultAnthropicVersion = "2023-06-01"

// passthroughHTTPClient has no overall timeout: streams last as long as the
// model generates. Cancellation follows the inbound request context.
var passthroughHTTPClient = &http.Client{}

// forwardedResponseHeaders are the upstream response headers relayed to the
// client (Claude Code reads request-id, retry-after and rate-limit headers).
func forwardResponseHeader(name string) bool {
	n := strings.ToLower(name)
	switch n {
	case "content-type", "request-id", "x-request-id", "retry-after", "x-should-retry", "anthropic-organization-id":
		return true
	}
	return strings.HasPrefix(n, "anthropic-ratelimit-")
}

// safeguardsBeta is the anthropic-beta value that travels with the
// "safeguards" body field of Claude Code's server-side auto-mode review. The
// two must reach the upstream together or not at all: either one alone can
// be refused with a 400.
const safeguardsBeta = "dangerous-tool-use-2026-09-03"

// rewriteModel returns body with its "model" field set to apiModel. When
// dropSafeguards is set (the upstream does not receive safeguardsBeta) the
// "safeguards" field is removed too, so Claude Code falls back to its own
// classifier requests instead of failing.
func rewriteModel(body []byte, apiModel string, dropSafeguards bool) ([]byte, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return nil, err
	}
	m, _ := json.Marshal(apiModel)
	fields["model"] = m
	if dropSafeguards {
		delete(fields, "safeguards")
	}
	return json.Marshal(fields)
}

// containsBeta reports whether betas holds name.
func containsBeta(betas []string, name string) bool {
	for _, b := range betas {
		if b == name {
			return true
		}
	}
	return false
}

// splitBetas splits comma-separated anthropic-beta header values.
func splitBetas(values []string) []string {
	var out []string
	for _, v := range values {
		for _, b := range strings.Split(v, ",") {
			if b = strings.TrimSpace(b); b != "" {
				out = append(out, b)
			}
		}
	}
	return out
}

// requestHints derives, from the raw request, what the upstream needs to know
// about the turn: whether a human started it and whether it carries images.
func requestHints(r *http.Request, body []byte) provider.AnthropicRequestHints {
	hints := provider.AnthropicRequestHints{
		SessionID: r.Header.Get("X-Claude-Code-Session-Id"),
		Vision:    bytes.Contains(body, []byte(`"type":"image"`)),
	}
	var req struct {
		Messages []anthropicInputMessage `json:"messages"`
	}
	if err := json.Unmarshal(body, &req); err != nil || len(req.Messages) == 0 {
		return hints
	}
	last := req.Messages[len(req.Messages)-1]
	if last.Role != "user" {
		return hints
	}
	// A user turn made only of tool results is the agent loop continuing.
	for _, blk := range parseAnthropicContent(last.Content) {
		if blk.Type != "tool_result" {
			hints.UserInitiated = true
			break
		}
	}
	// With CLAUDE_CODE_GATEWAY_HINT_HEADERS=1 Claude Code labels every request
	// (main, subagent, workflow, compaction, auxiliary); only main-conversation
	// turns can be user-initiated.
	if class := strings.ToLower(r.Header.Get("X-Claude-Code-Request-Class")); class != "" && class != "main" {
		hints.UserInitiated = false
	}
	return hints
}

// forwardAnthropic sends body to upstream+path and relays the response.
func (s *LLMProxyServer) forwardAnthropic(w http.ResponseWriter, r *http.Request, up *provider.AnthropicUpstream, body []byte, path string) {
	betas := up.FilterBetas(splitBetas(r.Header.Values("Anthropic-Beta")))
	out, err := rewriteModel(body, up.APIModel, !containsBeta(betas, safeguardsBeta))
	if err != nil {
		writeAnthropicError(w, http.StatusBadRequest, fmt.Sprintf("invalid request body: %s", err))
		return
	}

	version := r.Header.Get("Anthropic-Version")
	if version == "" {
		version = defaultAnthropicVersion
	}
	req, err := up.NewRequest(r.Context(), path, out, version, betas, requestHints(r, body))
	if err != nil {
		writeAnthropicErrorType(w, http.StatusBadGateway, "api_error", fmt.Sprintf("upstream %s: %s", up.Kind, err))
		return
	}
	if accept := r.Header.Get("Accept"); accept != "" && up.Kind != provider.AnthropicUpstreamBedrock {
		req.Header.Set("Accept", accept)
	}

	resp, err := passthroughHTTPClient.Do(req)
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		writeAnthropicErrorType(w, http.StatusBadGateway, "api_error", fmt.Sprintf("upstream %s unreachable: %s", up.Kind, err))
		return
	}
	defer resp.Body.Close()

	if s.config.Debug {
		logging.Debug("llm-proxy passthrough", "upstream", string(up.Kind), "model", up.APIModel, "path", path, "status", resp.StatusCode)
	}

	meter := meterFrom(r.Context())
	if path != "/v1/messages" {
		meter = nil
	}
	if up.Kind == provider.AnthropicUpstreamBedrock {
		relayBedrock(w, r, resp, meter)
		return
	}
	meter.setPassthrough(resp.StatusCode, resp.Header.Get("Content-Type"))

	for name, values := range resp.Header {
		if !forwardResponseHeader(name) {
			continue
		}
		for _, v := range values {
			w.Header().Add(name, v)
		}
	}
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("X-Accel-Buffering", "no")
	}
	w.WriteHeader(resp.StatusCode)

	flusher, _ := w.(http.Flusher)
	buf := make([]byte, 32<<10)
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			meter.observe(buf[:n])
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if readErr != nil {
			if readErr != io.EOF && r.Context().Err() == nil {
				logging.Warn("llm-proxy passthrough stream ended", "upstream", string(up.Kind), "error", readErr)
			}
			return
		}
	}
}

// handleCountTokens handles POST /v1/messages/count_tokens. Native Anthropic
// upstreams answer it exactly; otherwise the proxy returns an estimate so
// clients that size their context with it keep working.
func (s *LLMProxyServer) handleCountTokens(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxMessagesBody))
	if err != nil {
		writeAnthropicError(w, http.StatusBadRequest, fmt.Sprintf("invalid request body: %s", err))
		return
	}
	var head struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(body, &head); err != nil {
		writeAnthropicError(w, http.StatusBadRequest, fmt.Sprintf("invalid request body: %s", err))
		return
	}
	if resolved, ok := s.resolve(head.Model); ok && !s.config.NoPassthrough {
		if up, ok := provider.NativeAnthropicUpstream(resolved.account, resolved.model); ok && up.SupportsCountTokens() {
			s.forwardAnthropic(w, r, up, body, "/v1/messages/count_tokens")
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]int64{"input_tokens": estimateTokens(body)})
}

// estimateTokens approximates the prompt size of a Messages request: about
// four bytes of JSON text per token, with base64 image payloads counted at a
// flat rate instead of by length.
func estimateTokens(body []byte) int64 {
	const imageTokens = 1600
	var n int64
	rest := body
	for {
		i := bytes.Index(rest, []byte(`"data":"`))
		if i < 0 {
			n += int64(len(rest))
			break
		}
		n += int64(i)
		rest = rest[i+len(`"data":"`):]
		end := bytes.IndexByte(rest, '"')
		if end < 0 {
			break
		}
		if end > 1024 {
			n += imageTokens * 4
		} else {
			n += int64(end)
		}
		rest = rest[end+1:]
	}
	return n/4 + 1
}
