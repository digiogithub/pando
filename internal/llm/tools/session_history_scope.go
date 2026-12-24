package tools

import (
	"context"
	"fmt"
	"strings"

	"github.com/digiogithub/pando/internal/session/history"
)

// scopedOutlineLimit is the default number of turns per session section when a
// scoped outline covers several sessions and the caller set no limit.
const scopedOutlineLimit = 10

// runScoped serves the subagents and all scopes: the current session tree
// (never an unrelated session), each result labelled with its session.
func (t *sessionHistoryTool) runScoped(ctx context.Context, searcher history.Searcher, sessionID string, p SessionHistoryParams) (ToolResponse, error) {
	refs, err := history.ResolveScope(ctx, searcher, sessionID, p.Scope)
	if err != nil {
		return NewTextErrorResponse(err.Error()), nil
	}
	if p.ChildSessionID != "" {
		var only []history.SessionRef
		for _, r := range refs {
			if r.ID == p.ChildSessionID {
				only = append(only, r)
			}
		}
		if len(only) == 0 {
			return NewTextErrorResponse(fmt.Sprintf("session %q is not in scope %s of this session", p.ChildSessionID, p.Scope)), nil
		}
		refs = only
	}
	if len(refs) == 0 {
		return NewTextResponse("This session has no subagent sessions yet."), nil
	}

	switch {
	case p.MessageID != "":
		ref, err := history.LocateMessage(ctx, searcher, refs, p.MessageID)
		if err != nil {
			return NewTextErrorResponse(err.Error()), nil
		}
		ex, err := searcher.Read(ctx, ref.ID, p.MessageID, history.ReadOptions{Direction: p.Direction, Limit: p.Limit, Full: p.Full, Offset: p.Offset})
		if err != nil {
			return NewTextErrorResponse(err.Error()), nil
		}
		out := "From " + sessionLabel(ref, sessionID) + "\n" + formatExcerpts(p.MessageID, p.Full, ex)
		return NewTextResponse(capSessionHistoryOutput(ctx, out)), nil
	case p.Query == "":
		opts := history.OutlineOptions{Offset: p.Offset, Limit: p.Limit, Region: p.Region, ToolName: p.ToolName}
		if opts.Limit <= 0 && len(refs) > 1 {
			opts.Limit = scopedOutlineLimit
		}
		var sb strings.Builder
		fmt.Fprintf(&sb, "Outline of %d session(s) (scope=%s), one section per session; offset and limit apply to each section. Page one session with child_session_id.\n", len(refs), p.Scope)
		for _, ref := range refs {
			o, err := searcher.Outline(ctx, ref.ID, opts)
			if err != nil {
				return NewTextErrorResponse(fmt.Sprintf("%s: %v", sessionLabel(ref, sessionID), err)), nil
			}
			fmt.Fprintf(&sb, "\n== %s ==\n", sessionLabel(ref, sessionID))
			sb.WriteString(formatOutline(o, p))
			if !strings.HasSuffix(sb.String(), "\n") {
				sb.WriteString("\n")
			}
		}
		return NewTextResponse(capSessionHistoryOutput(ctx, sb.String())), nil
	}
	hits, info, err := history.SearchScoped(ctx, searcher, refs, p.Query,
		history.SearchOptions{Limit: p.Limit, Roles: p.Roles, Region: p.Region, ToolName: p.ToolName, Ranking: p.Ranking})
	if err != nil {
		return NewTextErrorResponse(err.Error()), nil
	}
	return NewTextResponse(capSessionHistoryOutput(ctx, formatScopedHits(p.Query, p.Scope, len(refs), sessionID, hits, info))), nil
}

// sessionLabel names a session of the scope for the model.
func sessionLabel(ref history.SessionRef, current string) string {
	if ref.ID == current {
		return "session=" + ref.ID + " (current session)"
	}
	label := "session=" + ref.ID
	if ref.Title != "" {
		label += fmt.Sprintf(" %q", ref.Title)
	}
	label += fmt.Sprintf(" (subagent, depth %d", ref.Depth)
	if ref.Depth > 1 && ref.ParentID != "" {
		label += ", parent " + ref.ParentID
	}
	return label + ")"
}

func formatScopedHits(query, scope string, sessions int, current string, hits []history.ScopedHit, info history.SearchInfo) string {
	if len(hits) == 0 {
		msg := fmt.Sprintf("No messages matched %q in %d session(s) (scope=%s)", query, sessions, scope)
		if info.Widened {
			msg += " (user, assistant and tool messages were searched)"
		}
		msg += ". Try fewer or different words, or browse the outline (no query)."
		if info.Note != "" {
			msg += "\nNote: " + info.Note + "."
		}
		return msg
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "%d match(es) for %q across %d session(s) (scope=%s, %s ranking); each session is ranked on its own and the rankings are interleaved. [compacted] = no longer in that session's context. Read around a hit with message_id and the same scope.\n",
		len(hits), query, sessions, scope, info.Ranking)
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
		fmt.Fprintf(&sb, "\n%d. message_id=%s role=%s time=%s%s\n   %s\n   %s\n", i+1, h.MessageID, h.Role,
			h.CreatedAt.UTC().Format(historyTimeFormat), tag, sessionLabel(h.Session, current), h.Snippet)
	}
	return sb.String()
}
