package llmproxy

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"
	"unicode/utf8"

	"github.com/digiogithub/pando/internal/llm/provider"
	"github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/message"
)

// streamOptions carries the per-request settings of a translated stream.
// streamPingInterval spaces the SSE ping events sent while a translated
// stream is open, like Anthropic's own keepalive.
var streamPingInterval = 10 * time.Second

type streamOptions struct {
	msgID   string
	modelID string
	// inputEstimate is reported in message_start, before the provider knows
	// the real input usage; message_delta carries the real figures at the end.
	inputEstimate int64
	// thinking emits provider reasoning as thinking blocks. Off unless the
	// client enabled extended thinking, as the real API does.
	thinking bool
	stops    []string
}

// sseWriter emits Anthropic Messages stream events and tracks the content
// block being written, so text, thinking and tool_use blocks each get their
// own index in the order they arrive.
type sseWriter struct {
	w       http.ResponseWriter
	flusher http.Flusher
	failed  bool

	next     int    // index of the next block to open
	open     string // kind of the open block: "", "text", "thinking", "tool_use"
	openTool string // ID of the open tool_use block

	streamedTools map[string]bool
}

func (s *sseWriter) event(name string, payload any) bool {
	if s.failed {
		return false
	}
	data, err := json.Marshal(payload)
	if err == nil {
		_, err = fmt.Fprintf(s.w, "event: %s\ndata: %s\n\n", name, data)
	}
	if err != nil {
		s.failed = true
		return false
	}
	if s.flusher != nil {
		s.flusher.Flush()
	}
	return true
}

func (s *sseWriter) close() bool {
	if s.open == "" {
		return true
	}
	idx := s.next - 1
	if s.open == "thinking" {
		// Translated providers have no Anthropic signature to hand back.
		if !s.event("content_block_delta", map[string]any{
			"type": "content_block_delta", "index": idx,
			"delta": map[string]any{"type": "signature_delta", "signature": ""},
		}) {
			return false
		}
	}
	s.open, s.openTool = "", ""
	return s.event("content_block_stop", map[string]any{"type": "content_block_stop", "index": idx})
}

func (s *sseWriter) start(kind string, block map[string]any) bool {
	if !s.close() {
		return false
	}
	idx := s.next
	s.next++
	s.open = kind
	return s.event("content_block_start", map[string]any{
		"type": "content_block_start", "index": idx, "content_block": block,
	})
}

func (s *sseWriter) delta(delta map[string]any) bool {
	return s.event("content_block_delta", map[string]any{
		"type": "content_block_delta", "index": s.next - 1, "delta": delta,
	})
}

func (s *sseWriter) text(t string) bool {
	if t == "" {
		return true
	}
	if s.open != "text" && !s.start("text", map[string]any{"type": "text", "text": ""}) {
		return false
	}
	return s.delta(map[string]any{"type": "text_delta", "text": t})
}

func (s *sseWriter) thinking(t string) bool {
	if t == "" {
		return true
	}
	if s.open != "thinking" && !s.start("thinking", map[string]any{"type": "thinking", "thinking": "", "signature": ""}) {
		return false
	}
	return s.delta(map[string]any{"type": "thinking_delta", "thinking": t})
}

func (s *sseWriter) toolStart(id, name string) bool {
	if !s.start("tool_use", map[string]any{"type": "tool_use", "id": id, "name": name, "input": map[string]any{}}) {
		return false
	}
	s.openTool = id
	s.streamedTools[id] = true
	return true
}

func (s *sseWriter) toolDelta(id, partial string) bool {
	if partial == "" || s.open != "tool_use" || s.openTool != id {
		return true
	}
	return s.delta(map[string]any{"type": "input_json_delta", "partial_json": partial})
}

// fullTool writes a tool call the provider only reported at completion.
func (s *sseWriter) fullTool(tc message.ToolCall) bool {
	if !s.toolStart(tc.ID, tc.Name) {
		return false
	}
	if !s.toolDelta(tc.ID, string(toolInputJSON(tc.Input))) {
		return false
	}
	return s.close()
}

// stopScanner holds back text that could be the start of a stop sequence and
// reports the first match, so streamed output ends exactly where the real API
// would stop.
type stopScanner struct {
	stops   []string
	maxLen  int
	acc     string
	emitted int
}

func newStopScanner(stops []string) *stopScanner {
	sc := &stopScanner{stops: stops}
	for _, s := range stops {
		if len(s) > sc.maxLen {
			sc.maxLen = len(s)
		}
	}
	return sc
}

// push adds streamed text and returns what can be emitted now. matched is
// the stop sequence found, if any; nothing after it is ever returned.
func (sc *stopScanner) push(t string) (out string, matched string, found bool) {
	if len(sc.stops) == 0 {
		return t, "", false
	}
	sc.acc += t
	if i, seq := firstStop(sc.acc, sc.stops); i >= 0 {
		out = sc.acc[sc.emitted:i]
		sc.emitted = len(sc.acc)
		return out, seq, true
	}
	safe := len(sc.acc) - (sc.maxLen - 1)
	for safe > sc.emitted && safe < len(sc.acc) && !utf8.RuneStart(sc.acc[safe]) {
		safe--
	}
	if safe <= sc.emitted {
		return "", "", false
	}
	out = sc.acc[sc.emitted:safe]
	sc.emitted = safe
	return out, "", false
}

// flush returns the text still held back.
func (sc *stopScanner) flush() string {
	out := sc.acc[sc.emitted:]
	sc.emitted = len(sc.acc)
	return out
}

// streamAnthropicMessages translates a provider event stream into the
// Anthropic Messages streaming protocol: thinking, text and tool_use blocks
// stream as they arrive, and the final usage includes cache figures.
func (s *LLMProxyServer) streamAnthropicMessages(
	ctx context.Context,
	w http.ResponseWriter,
	prov provider.Provider,
	msgs []message.Message,
	reqTools []tools.BaseTool,
	opts streamOptions,
) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	out := &sseWriter{w: w, streamedTools: map[string]bool{}}
	if f, ok := w.(http.Flusher); ok {
		out.flusher = f
	}

	if !out.event("message_start", map[string]any{
		"type": "message_start",
		"message": map[string]any{
			"id":            opts.msgID,
			"type":          "message",
			"role":          "assistant",
			"model":         opts.modelID,
			"content":       []any{},
			"stop_reason":   nil,
			"stop_sequence": nil,
			"usage":         map[string]any{"input_tokens": opts.inputEstimate, "output_tokens": 0},
		},
	}) {
		return
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stops := newStopScanner(opts.stops)

	finish := func(stopReason string, stopSeq *string, usage anthropicUsage) {
		meterFrom(ctx).setUsage(usage)
		if !out.close() {
			return
		}
		out.event("message_delta", map[string]any{
			"type":  "message_delta",
			"delta": map[string]any{"stop_reason": stopReason, "stop_sequence": stopSeq},
			"usage": usage,
		})
		out.event("message_stop", map[string]any{"type": "message_stop"})
	}

	var outputChars int64
	events := prov.StreamResponse(ctx, msgs, reqTools)
	ping := time.NewTicker(streamPingInterval)
	defer ping.Stop()
	for {
		var event provider.ProviderEvent
		var ok bool
		select {
		case event, ok = <-events:
		case <-ping.C:
			// Keep idle-timeout watchdogs (Claude Code, reverse proxies)
			// quiet while the upstream model reasons without emitting.
			if !out.event("ping", map[string]any{"type": "ping"}) {
				return
			}
			continue
		}
		if !ok {
			break
		}
		switch event.Type {
		case provider.EventThinkingDelta:
			if opts.thinking && !out.thinking(event.Thinking) {
				return
			}
		case provider.EventContentDelta:
			outputChars += int64(len(event.Content))
			text, seq, matched := stops.push(event.Content)
			if !out.text(text) {
				return
			}
			if matched {
				cancel()
				finish("stop_sequence", &seq, anthropicUsage{
					InputTokens: opts.inputEstimate, OutputTokens: outputChars/4 + 1,
				})
				return
			}
		case provider.EventToolUseStart:
			tc := event.ToolCall
			if tc == nil || tc.ID == "" || tc.Type == provider.ServerToolCallType {
				continue
			}
			if !out.text(stops.flush()) || !out.toolStart(tc.ID, tc.Name) {
				return
			}
		case provider.EventToolUseDelta:
			if tc := event.ToolCall; tc != nil && !out.toolDelta(tc.ID, tc.Input) {
				return
			}
		case provider.EventToolUseStop:
			if tc := event.ToolCall; tc != nil && out.open == "tool_use" && out.openTool == tc.ID && !out.close() {
				return
			}
		case provider.EventComplete:
			if !out.text(stops.flush()) {
				return
			}
			stopReason, usage := "end_turn", anthropicUsage{InputTokens: opts.inputEstimate}
			if resp := event.Response; resp != nil {
				for _, tc := range resp.ToolCalls {
					if tc.Type == provider.ServerToolCallType || out.streamedTools[tc.ID] {
						continue
					}
					if !out.fullTool(tc) {
						return
					}
				}
				stopReason = anthropicStopReason(resp.FinishReason, len(resp.ToolCalls) > 0)
				usage = usageFromProvider(resp.Usage)
				if usage.InputTokens == 0 && usage.CacheReadInputTokens == 0 {
					usage.InputTokens = opts.inputEstimate
				}
			}
			finish(stopReason, nil, usage)
			return
		case provider.EventError:
			_ = out.close()
			errMsg, errType, status := "stream error", "api_error", http.StatusBadGateway
			if event.Error != nil {
				errMsg = event.Error.Error()
				status, errType = anthropicProviderError(event.Error)
			}
			meterFrom(ctx).setStatus(status)
			out.event("error", map[string]any{
				"type":  "error",
				"error": map[string]string{"type": errType, "message": errMsg},
			})
			return
		}
	}
	// The provider closed the stream without a completion event.
	if !out.text(stops.flush()) {
		return
	}
	finish("end_turn", nil, anthropicUsage{InputTokens: opts.inputEstimate, OutputTokens: outputChars/4 + 1})
}
