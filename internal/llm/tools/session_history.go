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
	Offset    int      `json:"offset,omitempty"`
	Region    string   `json:"region,omitempty"`
	ToolName  string   `json:"tool_name,omitempty"`
	Ranking   string   `json:"ranking,omitempty"`
	Scope     string   `json:"scope,omitempty"`
	// ChildSessionID narrows a subagents/all scope to one session of the tree
	// (validated against it: unrelated sessions stay out of reach).
	ChildSessionID string `json:"child_session_id,omitempty"`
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
		Description: `Searches, browses and reads this session's full history, including messages compacted out of your context ([compacted]). Use it to recover an earlier detail instead of guessing. By default only the current session is covered; scope=subagents or all also covers the transcripts of the subagents (child sessions) it started.

- No query and no message_id: outline, one line per user turn (message_id, time, user request, tools used), oldest first, paged with offset (negative = from the end).
- query: best matching messages with message ids and excerpts. If nothing matches in user/assistant messages, tool calls and results are searched automatically. Ranking combines exact words with meaning (other wording or language) when an embedding model is configured, and prefers the newer message when several say about the same thing.
- message_id: that message and its neighbours. A cut message reports where it stopped; continue with the same message_id and offset.
- scope: session (default) = this session; subagents = the child sessions of this session (subagent/task transcripts, up to 3 levels deep); all = both. Results name the session each hit comes from; the outline has one section per session. child_session_id narrows the scope to one of those sessions (e.g. to page its outline).`,
		Parameters: map[string]any{
			"query": map[string]any{
				"type":        "string",
				"description": "Words to search for (paths, error text, identifiers, user wording). Prefixes match.",
			},
			"message_id": map[string]any{
				"type":        "string",
				"description": "Read the messages around this exact message id (from a search hit or the outline).",
			},
			"direction": map[string]any{
				"type":        "string",
				"enum":        []string{"around", "before", "after"},
				"description": "With message_id: which neighbours to include besides the message itself. Default around.",
			},
			"limit": map[string]any{
				"type":        "integer",
				"description": "Search: max hits (default 5, max 20). Read: max messages (default 7, max 30). Outline: turns per page (default 40, max 100).",
			},
			"offset": map[string]any{
				"type":        "integer",
				"description": "With message_id: char offset to continue reading that one message. Outline: first turn of the page; negative counts from the end.",
			},
			"roles": map[string]any{
				"type":        "array",
				"items":       map[string]any{"type": "string", "enum": []string{"user", "assistant", "tool"}},
				"description": "Search only these roles. Default user and assistant, widened to tool when they find nothing.",
			},
			"region": map[string]any{
				"type":        "string",
				"enum":        []string{"all", "compacted", "active"},
				"description": "Search/outline: compacted = only what is no longer in your context, active = only what still is. Default all.",
			},
			"tool_name": map[string]any{
				"type":        "string",
				"description": "Search/outline: only messages or turns that called this tool (e.g. bash, edit).",
			},
			"ranking": map[string]any{
				"type":        "string",
				"enum":        []string{"auto", "lexical", "hybrid"},
				"description": "Search: lexical = exact words only; hybrid = words plus meaning; auto (default) = hybrid when available.",
			},
			"scope": map[string]any{
				"type":        "string",
				"enum":        []string{"session", "subagents", "all"},
				"description": "Which transcripts to cover: session (default) = this session, subagents = its subagent (child) sessions recursively, all = both.",
			},
			"child_session_id": map[string]any{
				"type":        "string",
				"description": "With scope subagents or all: only this session of the scope (an id shown in scoped results).",
			},
			"full": map[string]any{
				"type":        "boolean",
				"description": "With message_id: up to 12000 chars per message instead of 2000.",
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
	p.ToolName = strings.TrimSpace(p.ToolName)
	p.Region = strings.ToLower(strings.TrimSpace(p.Region))
	p.Ranking = strings.ToLower(strings.TrimSpace(p.Ranking))
	p.Scope = strings.ToLower(strings.TrimSpace(p.Scope))
	p.ChildSessionID = strings.TrimSpace(p.ChildSessionID)
	if !history.ValidScope(p.Scope) {
		return NewTextErrorResponse(fmt.Sprintf("scope must be session, subagents or all, got %q", p.Scope)), nil
	}
	if p.ChildSessionID != "" && (p.Scope == "" || p.Scope == history.ScopeSession) {
		return NewTextErrorResponse("child_session_id needs scope subagents or all"), nil
	}
	if !history.ValidRanking(p.Ranking) {
		return NewTextErrorResponse(fmt.Sprintf("ranking must be auto, lexical or hybrid, got %q", p.Ranking)), nil
	}
	switch strings.ToLower(p.Direction) {
	case "", "around", "before", "after":
	default:
		return NewTextErrorResponse(fmt.Sprintf("direction must be around, before or after, got %q", p.Direction)), nil
	}
	if !history.ValidRegion(p.Region) {
		return NewTextErrorResponse(fmt.Sprintf("region must be all, compacted or active, got %q", p.Region)), nil
	}
	if p.MessageID != "" && p.Offset < 0 {
		return NewTextErrorResponse("offset must be >= 0 when reading a message"), nil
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
	if p.Scope == history.ScopeSubagents || p.Scope == history.ScopeAll {
		return t.runScoped(ctx, searcher, sessionID, p)
	}

	switch {
	case p.MessageID != "":
		ex, err := searcher.Read(ctx, sessionID, p.MessageID, history.ReadOptions{Direction: p.Direction, Limit: p.Limit, Full: p.Full, Offset: p.Offset})
		if err != nil {
			return NewTextErrorResponse(err.Error()), nil
		}
		return NewTextResponse(capSessionHistoryOutput(ctx, formatExcerpts(p.MessageID, p.Full, ex))), nil
	case p.Query == "":
		o, err := searcher.Outline(ctx, sessionID, history.OutlineOptions{Offset: p.Offset, Limit: p.Limit, Region: p.Region, ToolName: p.ToolName})
		if err != nil {
			return NewTextErrorResponse(err.Error()), nil
		}
		return NewTextResponse(capSessionHistoryOutput(ctx, formatOutline(o, p))), nil
	}
	hits, info, err := history.SearchAutoWidenRanked(ctx, searcher, sessionID, p.Query,
		history.SearchOptions{Limit: p.Limit, Roles: p.Roles, Region: p.Region, ToolName: p.ToolName, Ranking: p.Ranking})
	if err != nil {
		return NewTextErrorResponse(err.Error()), nil
	}
	return NewTextResponse(capSessionHistoryOutput(ctx, formatHits(p.Query, hits, info))), nil
}

const (
	historyTimeFormat = "2006-01-02T15:04:05Z"
	maxOutlineTools   = 5 // tool names listed per outline line
)

func formatHits(query string, hits []history.Hit, info history.SearchInfo) string {
	note := ""
	if info.Note != "" {
		note = "\nNote: " + info.Note + "."
	}
	if len(hits) == 0 {
		msg := fmt.Sprintf("No messages matched %q in this session", query)
		if info.Widened {
			msg += " (user, assistant and tool messages were searched)"
		}
		return msg + ". Try fewer or different words, or browse the outline (no query)." + note
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "%d match(es) for %q, best first (%s ranking). [compacted] = no longer in your context. Read around a hit with message_id.\n", len(hits), query, info.Ranking)
	if info.Note != "" {
		sb.WriteString("Note: " + info.Note + ".\n")
	}
	if info.Widened {
		sb.WriteString("Nothing matched in user/assistant messages; these hits come from tool calls and results.\n")
	}
	for i, h := range hits {
		tag := ""
		if h.BeforeBoundary {
			tag = " [compacted]"
		}
		if len(h.Tools) > 0 {
			tag += " tool=" + strings.Join(h.Tools, ",")
		}
		if h.Offset > 0 {
			tag += fmt.Sprintf(" offset=%d", h.Offset)
		}
		fmt.Fprintf(&sb, "\n%d. message_id=%s role=%s time=%s%s\n   %s\n", i+1, h.MessageID, h.Role, h.CreatedAt.UTC().Format(historyTimeFormat), tag, h.Snippet)
	}
	return sb.String()
}

func formatExcerpts(anchor string, full bool, ex []history.Excerpt) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "%d message(s) in order; the requested message is marked >>.\n", len(ex))
	for _, e := range ex {
		mark := "---"
		if e.MessageID == anchor {
			mark = ">>>"
		}
		span := ""
		if e.Offset > 0 || e.Truncated {
			span = fmt.Sprintf(" chars=%d-%d of %d", e.Offset, e.Offset+len([]rune(e.Text)), e.Total)
		}
		fmt.Fprintf(&sb, "\n%s message_id=%s role=%s time=%s%s\n%s\n", mark, e.MessageID, e.Role, e.CreatedAt.UTC().Format(historyTimeFormat), span, e.Text)
		if e.Truncated {
			next := e.Offset + len([]rune(e.Text))
			hint := fmt.Sprintf("continue with message_id=%s offset=%d", e.MessageID, next)
			if !full && e.Offset == 0 {
				hint += " (or full=true for 12000 chars)"
			}
			fmt.Fprintf(&sb, "[truncated at char %d of %d; %s]\n", next, e.Total, hint)
		}
	}
	return sb.String()
}

func formatOutline(o history.Outline, p SessionHistoryParams) string {
	var sb strings.Builder
	filter := ""
	if p.Region != "" && p.Region != history.RegionAll {
		filter += " region=" + p.Region
	}
	if p.ToolName != "" {
		filter += " tool_name=" + p.ToolName
	}
	if o.Total == 0 {
		if filter != "" {
			return "No turns match" + filter + "."
		}
		return "This session has no turns yet."
	}
	if len(o.Turns) == 0 {
		return fmt.Sprintf("Offset %d is past the end: the outline has %d entries%s.", o.Offset, o.Total, filter)
	}
	fmt.Fprintf(&sb, "Session outline%s: entries %d-%d of %d, oldest first. [compacted] = no longer in your context. Read a turn with message_id.\n\n",
		filter, o.Offset, o.Offset+len(o.Turns)-1, o.Total)
	for _, t := range o.Turns {
		fmt.Fprintf(&sb, "turn=%d message_id=%s time=%s", t.Index, t.MessageID, t.CreatedAt.UTC().Format(historyTimeFormat))
		if t.BeforeBoundary {
			sb.WriteString(" [compacted]")
		}
		if t.Summary {
			fmt.Fprintf(&sb, " [summary] %q\n", t.AssistantGist)
			continue
		}
		fmt.Fprintf(&sb, " msgs=%d", t.Messages)
		if t.UserGist != "" {
			fmt.Fprintf(&sb, " user: %q", t.UserGist)
		}
		if len(t.Tools) > 0 {
			var parts []string
			calls := 0
			for i, tc := range t.Tools {
				calls += tc.Count
				if i < maxOutlineTools {
					parts = append(parts, fmt.Sprintf("%s x%d", tc.Name, tc.Count))
				}
			}
			if len(t.Tools) > maxOutlineTools {
				parts = append(parts, "...")
			}
			fmt.Fprintf(&sb, " | %d tool calls (%s)", calls, strings.Join(parts, ", "))
		}
		if t.AssistantGist != "" {
			fmt.Fprintf(&sb, " | assistant: %q", t.AssistantGist)
		}
		sb.WriteString("\n")
	}
	if o.NextOffset >= 0 {
		fmt.Fprintf(&sb, "\nNext page: offset=%d\n", o.NextOffset)
	} else {
		sb.WriteString("\nEnd of outline.\n")
	}
	return sb.String()
}
