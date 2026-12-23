package history

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/digiogithub/pando/internal/message"
)

// outlineParts is the part of a message the outline needs: visible text and
// the names of the tools it calls.
func outlineParts(partsJSON string) (text string, calls []string) {
	var wrapped []partWrapper
	if err := json.Unmarshal([]byte(partsJSON), &wrapped); err != nil {
		return "", nil
	}
	var texts []string
	for _, p := range wrapped {
		switch p.Type {
		case "text":
			var d struct {
				Text string `json:"text"`
			}
			if json.Unmarshal(p.Data, &d) == nil && strings.TrimSpace(d.Text) != "" {
				texts = append(texts, d.Text)
			}
		case "tool_call":
			var d struct {
				Name string `json:"name"`
			}
			if json.Unmarshal(p.Data, &d) == nil && d.Name != "" {
				calls = append(calls, d.Name)
			}
		}
	}
	return strings.Join(texts, "\n"), calls
}

// gist collapses whitespace and cuts s to n runes, with an ellipsis when cut.
func gist(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	out, cut := capRunes(s, n)
	if cut {
		out += "..."
	}
	return out
}

// Outline implements Searcher: one entry per user turn (the user message and
// everything up to the next user message) plus one per summary/checkpoint
// message, oldest first, paged by opts.
func (s *SQLiteSearcher) Outline(ctx context.Context, sessionID string, opts OutlineOptions) (Outline, error) {
	if sessionID == "" {
		return Outline{}, errors.New("session id is required")
	}
	if !ValidRegion(opts.Region) {
		return Outline{}, fmt.Errorf("region must be all, compacted or active, got %q", opts.Region)
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = DefaultOutlineLimit
	}
	if limit > MaxOutlineLimit {
		limit = MaxOutlineLimit
	}
	b, err := s.boundary(ctx, sessionID)
	if err != nil {
		return Outline{}, err
	}
	var summaryID string
	_ = s.conn.QueryRowContext(ctx, `SELECT COALESCE(summary_message_id, '') FROM sessions WHERE id = ?`, sessionID).Scan(&summaryID)

	rows, err := s.conn.QueryContext(ctx, `SELECT id, role, parts, created_at, rowid FROM messages
WHERE session_id = ? ORDER BY created_at ASC, rowid ASC`, sessionID)
	if err != nil {
		return Outline{}, err
	}
	defer rows.Close()

	type building struct {
		Turn
		tools map[string]int
	}
	var turns []*building
	var cur *building
	start := func(id string, created, seq int64) *building {
		t := &building{Turn: Turn{
			Index:          len(turns),
			MessageID:      id,
			CreatedAt:      time.Unix(created, 0).UTC(),
			BeforeBoundary: b.before(created, seq),
		}, tools: map[string]int{}}
		turns = append(turns, t)
		return t
	}
	for rows.Next() {
		var id, role, parts string
		var created, seq int64
		if err := rows.Scan(&id, &role, &parts, &created, &seq); err != nil {
			return Outline{}, err
		}
		text, calls := outlineParts(parts)
		switch {
		case role == "assistant" && (id == summaryID || HasTailMarker(text)):
			t := start(id, created, seq)
			t.Summary = true
			t.Messages = 1
			if body, _ := SplitTailMarker(text); body != "" {
				text = body
			}
			t.AssistantGist = gist(text, outlineAssistGist)
			cur = nil
			continue
		case role == "user" && !message.IsSystemUpdateText(text):
			cur = start(id, created, seq)
			cur.UserGist = gist(text, outlineUserGist)
		case cur == nil:
			cur = start(id, created, seq)
		}
		cur.Messages++
		if role == "assistant" && strings.TrimSpace(text) != "" {
			cur.AssistantGist = gist(text, outlineAssistGist)
		}
		for _, c := range calls {
			cur.tools[c]++
		}
	}
	if err := rows.Err(); err != nil {
		return Outline{}, err
	}

	toolName := strings.ToLower(strings.TrimSpace(opts.ToolName))
	var filtered []Turn
	for _, t := range turns {
		switch opts.Region {
		case RegionCompacted:
			if !t.BeforeBoundary {
				continue
			}
		case RegionActive:
			if t.BeforeBoundary {
				continue
			}
		}
		matched := toolName == ""
		for name, n := range t.tools {
			t.Tools = append(t.Tools, ToolCount{Name: name, Count: n})
			if strings.ToLower(name) == toolName {
				matched = true
			}
		}
		if !matched {
			continue
		}
		sort.Slice(t.Tools, func(i, j int) bool {
			if t.Tools[i].Count != t.Tools[j].Count {
				return t.Tools[i].Count > t.Tools[j].Count
			}
			return t.Tools[i].Name < t.Tools[j].Name
		})
		filtered = append(filtered, t.Turn)
	}

	out := Outline{Total: len(filtered), NextOffset: -1}
	off := opts.Offset
	if off < 0 {
		off += len(filtered)
		if off < 0 {
			off = 0
		}
	}
	out.Offset = off
	if off >= len(filtered) {
		return out, nil
	}
	end := off + limit
	if end < len(filtered) {
		out.NextOffset = end
	} else {
		end = len(filtered)
	}
	out.Turns = filtered[off:end]
	return out, nil
}
