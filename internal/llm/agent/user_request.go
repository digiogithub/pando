package agent

import (
	"context"
	"strings"

	"github.com/digiogithub/pando/internal/llm/prompt"
	"github.com/digiogithub/pando/internal/message"
)

// userRequestContextKey carries the session's first real user request, used by
// the prompt builder to pick the task type of the learned rules it injects.
type userRequestContextKey struct{}

func withUserRequest(ctx context.Context, request string) context.Context {
	return context.WithValue(ctx, userRequestContextKey{}, request)
}

// userRequestFromContext returns the session's first user request, falling
// back to the memory query (the current turn's text) when none was set.
// Harness notices and synthetic turns are never a request.
func userRequestFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	req, ok := ctx.Value(userRequestContextKey{}).(string)
	if !ok {
		req = memoryQueryFromContext(ctx)
	}
	if message.IsSystemUpdateText(req) || prompt.IsSyntheticUserText(req) {
		return ""
	}
	return req
}

// firstUserRequest returns the text of the session's first user message that
// a person typed (not a harness notice nor a synthetic goal continuation), or
// current when the history has none yet.
func firstUserRequest(history []message.Message, current string) string {
	for i := range history {
		m := &history[i]
		if m.Role != message.User || m.IsSystemUpdate() {
			continue
		}
		text := m.Content().Text
		if prompt.IsSyntheticUserText(text) || strings.TrimSpace(text) == "" {
			continue
		}
		return text
	}
	if message.IsSystemUpdateText(current) || prompt.IsSyntheticUserText(current) {
		return ""
	}
	return current
}
