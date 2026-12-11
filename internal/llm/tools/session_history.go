package tools

import (
	"context"
	"fmt"
	"strings"

	"github.com/digiogithub/pando/internal/session/history"
)

// SessionHistoryToolName is the name of the session history search/read tool.
const SessionHistoryToolName = "session_history"

// Output caps for one session_history call. The tool must never be able to
// refill the context it exists to relieve: the total is bounded by an absolute
// cap and by a share of what is left of the model's window.
const (
	sessionHistoryMaxChars       = 12000
	sessionHistoryMinChars       = 1500
	sessionHistoryBudgetShareDiv = 4 // at most 1/4 of the remaining context
	charsPerToken                = 4
)

type remainingContextKey struct{}

// WithRemainingContextBudget records how many tokens are left in the model's
// context window for the tool calls of the current step.
func WithRemainingContextBudget(ctx context.Context, tokens int64) context.Context {
	return context.WithValue(ctx, remainingContextKey{}, tokens)
}

func remainingContextBudget(ctx context.Context) (int64, bool) {
	v, ok := ctx.Value(remainingContextKey{}).(int64)
	return v, ok
}

// sessionHistoryCharCap is the maximum size of one call's output.
func sessionHistoryCharCap(ctx context.Context) int {
	limit := sessionHistoryMaxChars
	if rem, ok := remainingContextBudget(ctx); ok {
		share := int(rem) * charsPerToken / sessionHistoryBudgetShareDiv
		if share < sessionHistoryMinChars {
			share = sessionHistoryMinChars
		}
		if share < limit {
			limit = share
		}
	}
	return limit
}

func capSessionHistoryOutput(ctx context.Context, text string) string {
	limit := sessionHistoryCharCap(ctx)
	r := []rune(text)
	if len(r) <= limit {
		return text
	}
	return string(r[:limit]) + fmt.Sprintf("\n[output truncated to %d chars to protect the remaining context; narrow the query, lower limit, or read fewer messages]\n", limit)
}

// SessionHistoryParams holds the input for the session_history tool.
type SessionHistoryParams struct {
	Query     string   `json:"query,omitempty"`
	MessageID string   `json:"message_id,omitempty"`
	Direction string   `json:"direction,omitempty"`
	Limit     int      `json:"limit,omitempty"`
	Roles     []string `json:"roles,omitempty"`
	Full      bool     `json:"full,omitempty"`
}

type sessionHistoryTool struct {
	// searcher overrides history.Default() (tests).
	searcher history.Searcher
}

// NewSessionHistoryTool creates the session_history tool. It resolves the
// process-wide history.Default() searcher at call time.
func NewSessionHistoryTool() BaseTool { return &sessionHistoryTool{} }

func (t *sessionHistoryTool) Info() ToolInfo {
	return ToolInfo{
		Name: SessionHistoryToolName,
		Description: `Searches and reads this session's full history, including messages that were compacted out of the active context; use it when a detail from earlier in the session is needed instead of guessing.

With "query" it returns the best matching messages with their message ids and a highlighted excerpt; matches marked [compacted] are no longer in your context. With "message_id" it returns that message and its neighbours in order, so a hit can be read in context. Only the current session is ever searched.`,
		Parameters: map[string]any{
			"query": map[string]any{
				"type":        "string",
				"description": "Words to search for (paths, error text, identifiers, user wording). Prefixes match.",
			},
			"message_id": map[string]any{
				"type":        "string",
				"description": "Read the messages around this exact message id (from a search hit).",
			},
			"direction": map[string]any{
				"type":        "string",
				"enum":        []string{"around", "before", "after"},
				"description": "With message_id: which neighbours to include besides the message itself. Default around.",
			},
			"limit": map[string]any{
				"type":        "integer",
				"description": "Search: max hits (default 5, max 20). Read: max messages (default 7, max 30).",
			},
			"roles": map[string]any{
				"type":        "array",
				"items":       map[string]any{"type": "string", "enum": []string{"user", "assistant", "tool"}},
				"description": "Search only these roles. Default user and assistant; add tool to also search tool calls and results.",
			},
			"full": map[string]any{
				"type":        "boolean",
				"description": "With message_id: return up to 12000 chars per message instead of 2000 (the whole reply is capped to a share of the remaining context).",
			},
		},
		Required: []string{},
	}
}

func (t *sessionHistoryTool) Run(ctx context.Context, call ToolCall) (ToolResponse, error) {
	var p SessionHistoryParams
	if err := DecodeToolInput(call.Input, &p); err != nil {
		return NewTextErrorResponse("invalid input: " + err.Error()), nil
	}
	p.Query = strings.TrimSpace(p.Query)
	p.MessageID = strings.TrimSpace(p.MessageID)
	if p.Query == "" && p.MessageID == "" {
		return NewTextErrorResponse("provide either query (search) or message_id (read)"), nil
	}
	switch strings.ToLower(p.Direction) {
	case "", "around", "before", "after":
	default:
		return NewTextErrorResponse(fmt.Sprintf("direction must be around, before or after, got %q", p.Direction)), nil
	}
	for _, r := range p.Roles {
		switch strings.ToLower(strings.TrimSpace(r)) {
		case "user", "assistant", "tool":
		default:
			return NewTextErrorResponse(fmt.Sprintf("roles accepts user, assistant or tool, got %q", r)), nil
		}
	}
	searcher := t.searcher
	if searcher == nil {
		searcher = history.Default()
	}
	if searcher == nil {
		return NewTextErrorResponse("session history is not available in this runtime"), nil
	}
	// The session always comes from the runtime, never from the model.
	sessionID, _ := GetContextValues(ctx)
	if sessionID == "" {
		return NewTextErrorResponse("no active session"), nil
	}

	if p.MessageID != "" {
		ex, err := searcher.Read(ctx, sessionID, p.MessageID, history.ReadOptions{Direction: p.Direction, Limit: p.Limit, Full: p.Full})
		if err != nil {
			return NewTextErrorResponse(err.Error()), nil
		}
		return NewTextResponse(capSessionHistoryOutput(ctx, formatExcerpts(p.MessageID, ex))), nil
	}
	hits, err := searcher.Search(ctx, sessionID, p.Query, history.SearchOptions{Limit: p.Limit, Roles: p.Roles})
	if err != nil {
		return NewTextErrorResponse(err.Error()), nil
	}
	return NewTextResponse(capSessionHistoryOutput(ctx, formatHits(p.Query, hits))), nil
}

func formatHits(query string, hits []history.Hit) string {
	if len(hits) == 0 {
		return fmt.Sprintf("No messages matched %q in this session. Try fewer or different words, or roles=[\"user\",\"assistant\",\"tool\"] to include tool calls and results.", query)
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "%d match(es) for %q, best first. [compacted] = no longer in your context. Read around a hit with message_id.\n", len(hits), query)
	for i, h := range hits {
		tag := ""
		if h.BeforeBoundary {
			tag = " [compacted]"
		}
		fmt.Fprintf(&sb, "\n%d. message_id=%s role=%s time=%s%s\n   %s\n", i+1, h.MessageID, h.Role, h.CreatedAt.UTC().Format("2006-01-02T15:04:05Z"), tag, h.Snippet)
	}
	return sb.String()
}

func formatExcerpts(anchor string, ex []history.Excerpt) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "%d message(s) in order; the requested message is marked >>.\n", len(ex))
	for _, e := range ex {
		mark := "---"
		if e.MessageID == anchor {
			mark = ">>>"
		}
		fmt.Fprintf(&sb, "\n%s message_id=%s role=%s time=%s\n%s\n", mark, e.MessageID, e.Role, e.CreatedAt.UTC().Format("2006-01-02T15:04:05Z"), e.Text)
		if e.Truncated {
			sb.WriteString("[truncated; call again with full=true for more]\n")
		}
	}
	return sb.String()
}
