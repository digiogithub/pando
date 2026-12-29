package llmproxy

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/digiogithub/pando/internal/llm/provider"
	"github.com/digiogithub/pando/internal/logging"
)

// relayBedrock writes a Bedrock InvokeModel response back in Anthropic shape:
// JSON bodies pass through, event-stream frames become SSE events and Bedrock
// errors become Anthropic error objects with the matching type.
func relayBedrock(w http.ResponseWriter, r *http.Request, resp *http.Response, meter *usageMeter) {
	if id := resp.Header.Get("X-Amzn-Requestid"); id != "" {
		w.Header().Set("Request-Id", id)
	}

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		status, errType := bedrockErrorType(resp.StatusCode, resp.Header.Get("X-Amzn-Errortype"))
		meter.setPassthrough(status, "")
		writeAnthropicErrorType(w, status, errType, bedrockErrorMessage(raw, resp.Status))
		return
	}

	if !provider.IsBedrockEventStream(resp) {
		meter.setPassthrough(resp.StatusCode, "application/json")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(resp.StatusCode)
		raw, _ := io.ReadAll(resp.Body)
		meter.observe(raw)
		_, _ = w.Write(raw)
		return
	}
	meter.setPassthrough(resp.StatusCode, "text/event-stream")

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)

	err := provider.DecodeBedrockStream(resp, func(eventType string, data []byte) error {
		meter.observeEvent(data)
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", eventType, data); err != nil {
			return err
		}
		if flusher != nil {
			flusher.Flush()
		}
		return nil
	})
	if err == nil || r.Context().Err() != nil {
		return
	}
	logging.Warn("llm-proxy bedrock stream ended", "error", err)
	_, errType := bedrockErrorType(0, err.Error())
	payload, _ := json.Marshal(map[string]any{
		"type":  "error",
		"error": map[string]string{"type": errType, "message": err.Error()},
	})
	_, _ = fmt.Fprintf(w, "event: error\ndata: %s\n\n", payload)
	if flusher != nil {
		flusher.Flush()
	}
}

// bedrockErrorType maps a Bedrock HTTP status and exception name to the
// status and Anthropic error type Claude Code expects (it retries 429 and
// 529, and treats overloaded_error as transient).
func bedrockErrorType(status int, exception string) (int, string) {
	e := strings.ToLower(exception)
	switch {
	case status == http.StatusTooManyRequests || strings.Contains(e, "throttling") || strings.Contains(e, "toomanyrequests"):
		return http.StatusTooManyRequests, "rate_limit_error"
	case strings.Contains(e, "serviceunavailable") || strings.Contains(e, "modelnotready") || status == http.StatusServiceUnavailable:
		return 529, "overloaded_error"
	case strings.Contains(e, "modeltimeout") || status == http.StatusRequestTimeout || status == http.StatusGatewayTimeout:
		return 529, "overloaded_error"
	case strings.Contains(e, "accessdenied") || status == http.StatusForbidden:
		return http.StatusForbidden, "permission_error"
	case strings.Contains(e, "unrecognizedclient") || strings.Contains(e, "expiredtoken") || status == http.StatusUnauthorized:
		return http.StatusUnauthorized, "authentication_error"
	case strings.Contains(e, "resourcenotfound") || status == http.StatusNotFound:
		return http.StatusNotFound, "not_found_error"
	case strings.Contains(e, "validation") || status == http.StatusBadRequest:
		return http.StatusBadRequest, "invalid_request_error"
	}
	if status == 0 {
		status = http.StatusInternalServerError
	}
	return status, "api_error"
}

// bedrockErrorMessage extracts the message from a Bedrock error body.
func bedrockErrorMessage(raw []byte, fallback string) string {
	var body struct {
		Message  string `json:"message"`
		MessageU string `json:"Message"`
	}
	if json.Unmarshal(raw, &body) == nil {
		if body.Message != "" {
			return body.Message
		}
		if body.MessageU != "" {
			return body.MessageU
		}
	}
	if s := strings.TrimSpace(string(raw)); s != "" {
		return s
	}
	return fallback
}
