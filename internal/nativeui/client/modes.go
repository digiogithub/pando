package client

import (
	"context"
	"net/url"
	"strings"
)

// CoderModelPath is the configuration path whose UI-policy visibility decides
// whether the chat shows models at all (CORE-19). It mirrors
// extensions.CoderModelPath; the client keeps its own copy so the native UI
// depends on the HTTP API only.
const CoderModelPath = "agents.coder.model"

// ModeItem is one operating mode an extension offers.
type ModeItem struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Description string `json:"description"`
}

// ModesResponse is GET /api/v1/modes: the modes the user may pick, which one
// is in force, and whether any exist (a plain Pando answers Available=false).
type ModesResponse struct {
	Available   bool       `json:"available"`
	Modes       []ModeItem `json:"modes"`
	Default     string     `json:"default"`
	UserDefault string     `json:"userDefault"`
	Selected    string     `json:"selected"`
}

// Modes lists the operating modes; with a sessionID, Selected is that
// session's mode.
func (c *Client) Modes(ctx context.Context, sessionID string) (ModesResponse, error) {
	path := "/api/v1/modes"
	if sessionID != "" {
		path += "?sessionId=" + url.QueryEscape(sessionID)
	}
	var out ModesResponse
	err := c.Get(ctx, path, &out)
	return out, err
}

// SetSessionMode selects the mode of one session.
func (c *Client) SetSessionMode(ctx context.Context, sessionID, mode string) (ModesResponse, error) {
	var out ModesResponse
	err := c.Put(ctx, "/api/v1/modes/active", map[string]string{"sessionId": sessionID, "mode": mode}, &out)
	return out, err
}

// SetDefaultMode records the mode new sessions start in.
func (c *Client) SetDefaultMode(ctx context.Context, mode string) (ModesResponse, error) {
	var out ModesResponse
	err := c.Put(ctx, "/api/v1/modes/default", map[string]string{"mode": mode}, &out)
	return out, err
}

// IsHidden reports whether the policy hides path: a hidden section covers the
// path when one is equal to, an ancestor of, or beneath the other, compared
// segment by segment on '.' and case-insensitively (the server's rule).
func (p UIPolicy) IsHidden(path string) bool {
	want := dotSegments(path)
	if len(want) == 0 {
		return false
	}
	for _, h := range p.HiddenSections {
		got := dotSegments(h)
		if len(got) == 0 {
			continue
		}
		n := min(len(got), len(want))
		match := true
		for i := 0; i < n; i++ {
			if !strings.EqualFold(got[i], want[i]) {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

// dotSegments splits a configuration path on '.' and drops empty segments.
func dotSegments(path string) []string {
	var out []string
	for _, s := range strings.Split(strings.TrimSpace(path), ".") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}
