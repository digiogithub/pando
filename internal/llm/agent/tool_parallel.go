package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/digiogithub/pando/internal/llm/provider"
	"github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/logging"
	"github.com/digiogithub/pando/internal/message"
	"github.com/digiogithub/pando/internal/permission"
)

// maxParallelToolCalls bounds how many parallel-safe tool calls of one
// assistant turn run at the same time.
const maxParallelToolCalls = 8

// parallelToolCallsEnv is the kill switch: set it to 0, false, off or no to
// run every tool call of a turn strictly one at a time again.
const parallelToolCallsEnv = "PANDO_PARALLEL_TOOL_CALLS"

// parallelSafeToolNames lists the built-in tools that may run concurrently with
// each other. A tool belongs here only when it
//   - does not write files, project state or the session's plan,
//   - does not run shell commands or spawn agents,
//   - never asks for permission or asks the user anything (prompts must stay
//     sequential: the UIs show one at a time).
//
// That last rule is why fetch, web_search,
// Context7 and Sourcegraph are not listed: each one raises a permission
// request on every call. MCP tools are never parallel either, for the same
// reason (mcpTool.Run always requests permission), whatever their
// readOnlyHint says. fetch and web_search still run concurrently when their
// permission is already granted (see isParallelSafeCall).
var parallelSafeToolNames = map[string]struct{}{
	// Local filesystem reads.
	tools.ViewToolName: {},
	tools.LSToolName:   {},
	tools.GlobToolName: {},
	tools.GrepToolName: {},

	// Session-local reads.
	tools.CacheReadToolName:      {},
	tools.CacheStatsToolName:     {},
	tools.SessionHistoryToolName: {},
	tools.DiagnosticsToolName:    {},
	tools.SkillToolName:          {},
	"tool_search":                {},

	// Memory / knowledge base / code-intelligence reads.
	tools.MemorySearchToolName:   {},
	"recall":                     {},
	"kb_search_documents":        {},
	"kb_get_document":            {},
	"kb_related_documents":       {},
	"search_events":              {},
	"hybrid_search_remembrances": {},
	"code_hybrid_search":         {},
	"code_find_symbol":           {},
	"code_find_references":       {},
	"code_get_symbols_overview":  {},
	"code_get_project_stats":     {},
	"code_list_projects":         {},
	"code_search_pattern":        {},
	"code_index_status":          {},
	"code_impact_analysis":       {},
	"code_related_files":         {},
}

// parallelToolCallsEnabled reports whether the kill switch leaves parallel
// tool execution on (the default).
func parallelToolCallsEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(parallelToolCallsEnv))) {
	case "0", "false", "off", "no":
		return false
	}
	return true
}

// isParallelSafeTool reports whether the tool a call resolved to may run
// concurrently with other parallel-safe calls of the same turn. The resolved
// tool's own name is checked, so an alias ("read" -> "view") classifies like
// its target. Unknown tools (nil), MCP tools and anything outside the
// allowlist are sequential.
func isParallelSafeTool(tool tools.BaseTool) bool {
	if tool == nil {
		return false
	}
	if _, isMCP := tools.UnwrapTool(tool).(*mcpTool); isMCP {
		return false
	}
	_, ok := parallelSafeToolNames[tool.Info().Name]
	return ok
}

// isParallelSafeCall reports whether one call may run concurrently with the
// other parallel-safe calls of its turn. Allowlisted tools always may. A tool
// that asks for permission on every call (tools.PermissionPrechecker: fetch,
// web_search) may only when that permission is granted automatically right
// now, so its Run cannot show a prompt; otherwise it stays a barrier, which
// keeps prompts one at a time and a denial stopping the calls after it. MCP
// tools are never parallel.
//
// The pre-check runs just before the batch starts. A grant revoked in between
// (auto mode switched off mid-turn) can still make a call of the batch prompt
// while a sibling prompts too; the permission service supports concurrent
// pending requests, it is only the one-prompt-at-a-time UX that is lost.
func isParallelSafeCall(ctx context.Context, tool tools.BaseTool, call message.ToolCall) bool {
	if isParallelSafeTool(tool) {
		return true
	}
	if tool == nil {
		return false
	}
	if _, isMCP := tools.UnwrapTool(tool).(*mcpTool); isMCP {
		return false
	}
	pc, ok := tools.UnwrapTool(tool).(tools.PermissionPrechecker)
	if !ok {
		return false
	}
	return pc.PermissionPreGranted(ctx, tools.ToolCall{ID: call.ID, Name: call.Name, Input: call.Input})
}

// toolCallOutcome is what running one tool call produced, before it is turned
// into the message.ToolResult stored in the conversation.
type toolCallOutcome struct {
	// canceled: the call never ran because the turn was cancelled first.
	canceled bool
	// final: the result is already complete (tool not found, step limit).
	final  *message.ToolResult
	resp   tools.ToolResponse
	runErr error
}

// invokeToolCall runs one call and brackets it with the extension
// started/completed events. It is safe to run concurrently with other calls.
// Panics anywhere in here (the tool itself is already covered by
// runToolRecovered) become an error result instead of a crash.
func (a *agent) invokeToolCall(ctx, toolCtx context.Context, sessionID string, tool tools.BaseTool, call message.ToolCall) (out toolCallOutcome) {
	if toolCtx.Err() != nil {
		return toolCallOutcome{canceled: true}
	}
	defer func() {
		if r := recover(); r != nil {
			logging.Error("tool dispatch panicked", "tool", call.Name, "call_id", call.ID, "panic", r, "stack", string(debug.Stack()))
			out = toolCallOutcome{resp: tools.NewTextErrorResponse(fmt.Sprintf("tool %s failed with an internal error (panic): %v", call.Name, r))}
		}
	}()

	// The call is bracketed by a started/completed pair on the tool topic.
	// Publishing is a non-blocking hand-off and costs one atomic load when no
	// extension subscribes.
	a.publishToolStarted(sessionID, call)
	start := time.Now()

	if tool == nil {
		a.publishToolCompleted(sessionID, call, start, fmt.Errorf("tool not found: %s", call.Name))
		return toolCallOutcome{final: &message.ToolResult{
			ToolCallID: call.ID,
			Name:       call.Name,
			Content:    fmt.Sprintf("Tool not found: %s", call.Name),
			IsError:    true,
			Input:      call.Input,
		}}
	}
	if ctx.Value(lastStepKey{}) != nil {
		a.publishToolCompleted(sessionID, call, start, errors.New("step limit reached"))
		return toolCallOutcome{final: &message.ToolResult{
			ToolCallID: call.ID,
			Name:       call.Name,
			Content:    toolRefusedAtLastStep,
			IsError:    true,
			Input:      call.Input,
		}}
	}

	waitVoiceBaseline(toolCtx)
	// A panicking tool becomes an error tool result, not a crash.
	resp, err := runToolRecovered(toolCtx, tool, tools.ToolCall{
		ID:    call.ID,
		Name:  call.Name,
		Input: call.Input,
	})
	if err != nil || resp.IsError {
		completionErr := err
		if completionErr == nil {
			completionErr = errToolReportedError
		}
		a.publishToolCompleted(sessionID, call, start, completionErr)
	} else {
		a.publishToolCompleted(sessionID, call, start, nil)
	}
	return toolCallOutcome{resp: resp, runErr: err}
}

// toolBatch runs a group of calls and hands their outcomes back in the
// original order. A single call runs inline; several run on a bounded worker
// pool. Results are read with wait(k), which blocks until call k finished.
type toolBatch struct {
	outcomes []toolCallOutcome
	done     []chan struct{}
	cancel   context.CancelFunc
	wg       sync.WaitGroup
}

func (a *agent) startToolBatch(ctx, toolCtx context.Context, sessionID string, calls []message.ToolCall, resolved []tools.BaseTool) *toolBatch {
	n := len(calls)
	b := &toolBatch{
		outcomes: make([]toolCallOutcome, n),
		done:     make([]chan struct{}, n),
	}
	for k := range b.done {
		b.done[k] = make(chan struct{})
	}
	if n == 1 {
		b.cancel = func() {}
		b.outcomes[0] = a.invokeToolCall(ctx, toolCtx, sessionID, resolved[0], calls[0])
		close(b.done[0])
		return b
	}

	batchCtx, cancel := context.WithCancel(toolCtx)
	b.cancel = cancel
	sem := make(chan struct{}, maxParallelToolCalls)
	logging.Debug("running tool calls in parallel", "sessionID", sessionID, "count", n)
	for k := range calls {
		b.wg.Add(1)
		go func(k int) {
			defer b.wg.Done()
			defer close(b.done[k])
			select {
			case sem <- struct{}{}:
			case <-batchCtx.Done():
				b.outcomes[k] = toolCallOutcome{canceled: true}
				return
			}
			defer func() { <-sem }()
			b.outcomes[k] = a.invokeToolCall(ctx, batchCtx, sessionID, resolved[k], calls[k])
		}(k)
	}
	return b
}

// wait blocks until call k of the batch finished and returns its outcome.
func (b *toolBatch) wait(k int) toolCallOutcome {
	<-b.done[k]
	return b.outcomes[k]
}

// stop cancels whatever is still running in the batch and waits for it.
func (b *toolBatch) stop() {
	b.cancel()
	b.wg.Wait()
}

// executeToolCalls runs the tool calls of one assistant turn and returns their
// results in the order the model emitted them.
//
// Consecutive parallel-safe calls (see isParallelSafeCall) run together on a
// bounded worker pool; every other call is a barrier that runs alone, after
// everything before it finished and before anything after it starts. Result
// events are published strictly in call order, as each result becomes
// available, so UIs see the same sequence as with serial execution.
func (a *agent) executeToolCalls(
	ctx, toolCtx context.Context,
	sessionID string,
	assistantMsg *message.Message,
	toolCalls []message.ToolCall,
	eventCh chan<- AgentEvent,
	tokenBasePrompt, tokenBaseCompletion, tokenContextWindow int64,
) []message.ToolResult {
	toolResults := make([]message.ToolResult, len(toolCalls))
	parallel := parallelToolCallsEnabled()
	var estimatedToolTokens int64

	emit := func(tr *message.ToolResult) {
		a.publishEvent(AgentEvent{Type: AgentEventTypeToolResult, SessionID: sessionID, ToolResult: tr})
		select {
		case eventCh <- AgentEvent{Type: AgentEventTypeToolResult, SessionID: sessionID, ToolResult: tr}:
		default:
		}
	}
	cancelFrom := func(i int) {
		a.finishMessage(context.Background(), assistantMsg, message.FinishReasonCanceled)
		for j := i; j < len(toolCalls); j++ {
			toolResults[j] = message.ToolResult{
				ToolCallID: toolCalls[j].ID,
				Content:    "Tool execution canceled by user",
				IsError:    true,
			}
		}
	}

	for i := 0; i < len(toolCalls); {
		if toolCtx.Err() != nil {
			cancelFrom(i)
			return toolResults
		}

		// Resolve against the current tool list: an earlier call of this turn
		// (e.g. tool_search) may have changed it.
		runTools := a.toolsForRun(ctx, sessionID)
		resolved := []tools.BaseTool{findToolForCall(runTools, toolCalls[i].Name)}
		end := i + 1
		if parallel && isParallelSafeCall(toolCtx, resolved[0], toolCalls[i]) {
			for end < len(toolCalls) {
				t := findToolForCall(runTools, toolCalls[end].Name)
				if !isParallelSafeCall(toolCtx, t, toolCalls[end]) {
					break
				}
				resolved = append(resolved, t)
				end++
			}
		}

		batch := a.startToolBatch(ctx, toolCtx, sessionID, toolCalls[i:end], resolved)
		for k := 0; k < end-i; k++ {
			idx := i + k
			toolCall := toolCalls[idx]
			outcome := batch.wait(k)

			if outcome.canceled {
				batch.stop()
				cancelFrom(idx)
				return toolResults
			}
			if outcome.final != nil {
				toolResults[idx] = *outcome.final
				emit(&toolResults[idx])
				continue
			}
			if outcome.runErr != nil {
				if errors.Is(outcome.runErr, permission.ErrorPermissionDenied) {
					// The user refused: nothing after this call runs.
					batch.stop()
					toolResults[idx] = message.ToolResult{
						ToolCallID: toolCall.ID,
						Name:       toolCall.Name,
						Content:    "Permission denied",
						IsError:    true,
						Input:      toolCall.Input,
					}
					emit(&toolResults[idx])
					for j := idx + 1; j < len(toolCalls); j++ {
						toolResults[j] = message.ToolResult{
							ToolCallID: toolCalls[j].ID,
							Name:       toolCalls[j].Name,
							Content:    "Tool execution canceled by user",
							IsError:    true,
							Input:      toolCalls[j].Input,
						}
						emit(&toolResults[j])
					}
					a.finishMessage(ctx, assistantMsg, message.FinishReasonPermissionDenied)
					return toolResults
				}
				toolResults[idx] = message.ToolResult{
					ToolCallID: toolCall.ID,
					Name:       toolCall.Name,
					Content:    outcome.runErr.Error(),
					IsError:    true,
					Input:      toolCall.Input,
				}
				emit(&toolResults[idx])
				continue
			}

			toolResult := outcome.resp
			if toolResult.Type == tools.ToolResponseTypeImage {
				// Image tool responses (e.g. screenshots) are routed as real image
				// blocks to the model; the base64 never enters the prompt text or
				// the session cache.
				toolResults[idx] = buildImageToolResult(a.provider.Model(), toolCall, toolResult)
			} else {
				// Auto-cache large responses to reduce context token usage.
				if cache := tools.GetSessionCache(ctx); cache != nil {
					toolResult = tools.InterceptToolResponse(cache, toolCall.ID, toolCall.Name, toolResult)
				}
				// Nested AGENTS.md of the touched file's subtree, once per
				// session; appended after caching so it is never cached away.
				if note := nestedContextNote(nil, sessionID, toolCall, outcome.resp); note != "" {
					toolResult.Content = strings.TrimRight(toolResult.Content, "\n") + "\n\n" + note
				}
				toolResults[idx] = message.ToolResult{
					ToolCallID: toolCall.ID,
					Name:       toolCall.Name,
					Content:    toolResult.Content,
					Metadata:   toolResult.Metadata,
					IsError:    toolResult.IsError,
					Input:      toolCall.Input,
				}
			}
			emit(&toolResults[idx])

			// Emit a live (estimated) context-window update so the TUI/WebUI
			// counter grows as this tool result enters the conversation, before
			// the next LLM request confirms the real usage.
			estimatedToolTokens += estimateToolResultTokens(toolResults[idx])
			a.publishTokenUsage(sessionID, eventCh, TokenUsageInfo{
				PromptTokens:     tokenBasePrompt + estimatedToolTokens,
				CompletionTokens: tokenBaseCompletion,
				ContextWindow:    tokenContextWindow,
				Estimated:        true,
			})

			// Emit todos_updated so the TUI and WebUI can display the current plan.
			if toolCall.Name == tools.TodoWriteToolName && !toolResult.IsError {
				if currentTodos := tools.GetSessionTodos(sessionID); currentTodos != nil {
					// The model wrote this list itself: it is not news to it.
					sysUpdates.noteTodoWrite(sessionID, currentTodos)
					todosEvent := AgentEvent{
						Type:      AgentEventTypeTodosUpdated,
						SessionID: sessionID,
						Todos:     currentTodos,
					}
					a.publishEvent(todosEvent)
					select {
					case eventCh <- todosEvent:
					default:
					}
				}
			}
		}
		batch.stop()
		i = end
	}
	return toolResults
}

// publishServerToolResults emits a tool result event for every call the
// provider executed itself (provider.ServerToolCallType), so live UIs close
// the call with a short summary (hits, fetched URL or error), and returns the
// results so the caller stores them (display-only: converters skip them, the
// provider's own result is replayed from the assistant turn).
func (a *agent) publishServerToolResults(sessionID string, eventCh chan<- AgentEvent, msg *message.Message) []message.ToolResult {
	results := provider.ServerToolResults(msg.ToolCalls())
	for i := range results {
		tr := &results[i]
		a.publishEvent(AgentEvent{Type: AgentEventTypeToolResult, SessionID: sessionID, ToolResult: tr})
		select {
		case eventCh <- AgentEvent{Type: AgentEventTypeToolResult, SessionID: sessionID, ToolResult: tr}:
		default:
		}
	}
	return results
}
