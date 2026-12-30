package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
)

// Compact mode serves three meta-tools instead of the whole catalog, for
// agents with a small context window: listing 70-130 tool schemas costs more
// tokens than such an agent can spare. The agent finds a tool, reads its
// schema, then calls it through call_tool, which goes through exactly the same
// path as a direct tools/call (session binding, permissions, recording under
// the real tool name).
//
// It is on for every client with Config.Compact, and per HTTP request with
// the header "X-Pando-Tools: compact" (or "full" to turn it off).
const (
	CompactToolsHeader = "X-Pando-Tools"

	metaSearchTools  = "search_tools"
	metaDescribeTool = "describe_tool"
	metaCallTool     = "call_tool"

	compactSearchDefault = 10
	compactSearchMax     = 50
)

type compactModeKey struct{}

// compactFor reports whether this request is served in compact mode.
func (s *Server) compactFor(ctx context.Context) bool {
	if v, ok := ctx.Value(compactModeKey{}).(bool); ok {
		return v
	}
	return s.compact
}

func compactOverride(r *http.Request) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(r.Header.Get(CompactToolsHeader))) {
	case "compact":
		return true, true
	case "full":
		return false, true
	}
	return false, false
}

func metaToolDefinitions() []Tool {
	return []Tool{
		{
			Name:        metaSearchTools,
			Description: "Find Pando tools by keywords. Returns names and one-line summaries; read a tool's parameters with describe_tool before calling it. An empty query lists every tool, paged.",
			InputSchema: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"query":  map[string]interface{}{"type": "string", "description": "Keywords, e.g. \"read file\", \"web search\", \"git diff\""},
					"limit":  map[string]interface{}{"type": "integer", "description": fmt.Sprintf("Max results (default %d, max %d)", compactSearchDefault, compactSearchMax)},
					"offset": map[string]interface{}{"type": "integer", "description": "Skip this many results (paging)"},
				},
			},
		},
		{
			Name:        metaDescribeTool,
			Description: "Full description and JSON input schema of one Pando tool.",
			InputSchema: map[string]interface{}{
				"type":       "object",
				"properties": map[string]interface{}{"name": map[string]interface{}{"type": "string", "description": "Tool name from search_tools"}},
				"required":   []string{"name"},
			},
		},
		{
			Name:        metaCallTool,
			Description: "Run one Pando tool with its arguments (as described by describe_tool).",
			InputSchema: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"name":      map[string]interface{}{"type": "string", "description": "Tool name"},
					"arguments": map[string]interface{}{"type": "object", "description": "Tool arguments"},
				},
				"required": []string{"name"},
			},
		},
	}
}

// firstSentence keeps a description short for search results.
func firstSentence(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, "\n"); i >= 0 {
		s = s[:i]
	}
	if i := strings.Index(s, ". "); i >= 0 {
		s = s[:i+1]
	}
	if len(s) > 160 {
		s = s[:157] + "..."
	}
	return s
}

// searchTools ranks tools by how many query words appear in the name (worth
// more) and the description.
func searchTools(defs []Tool, query string, limit, offset int) (string, int) {
	if limit <= 0 {
		limit = compactSearchDefault
	}
	if limit > compactSearchMax {
		limit = compactSearchMax
	}
	if offset < 0 {
		offset = 0
	}
	words := strings.Fields(strings.ToLower(query))
	type hit struct {
		def   Tool
		score int
	}
	var hits []hit
	for _, d := range defs {
		name, desc := strings.ToLower(d.Name), strings.ToLower(d.Description)
		score := 0
		for _, w := range words {
			if strings.Contains(name, w) {
				score += 3
			}
			if strings.Contains(desc, w) {
				score++
			}
		}
		if len(words) == 0 || score > 0 {
			hits = append(hits, hit{d, score})
		}
	}
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].score != hits[j].score {
			return hits[i].score > hits[j].score
		}
		return hits[i].def.Name < hits[j].def.Name
	})
	total := len(hits)
	if offset > total {
		offset = total
	}
	end := offset + limit
	if end > total {
		end = total
	}
	var b strings.Builder
	if total == 0 {
		fmt.Fprintf(&b, "No tool matches %q. Try other words, or an empty query to list all.", query)
		return b.String(), 0
	}
	fmt.Fprintf(&b, "%d of %d tools", end-offset, total)
	if end < total {
		fmt.Fprintf(&b, " (more with offset=%d)", end)
	}
	b.WriteString(":\n")
	for _, h := range hits[offset:end] {
		fmt.Fprintf(&b, "- %s: %s\n", h.def.Name, firstSentence(h.def.Description))
	}
	return b.String(), total
}

func (s *Server) findToolDefinition(name string) (Tool, bool) {
	for _, d := range s.getToolDefinitions() {
		if d.Name == name {
			return d, true
		}
	}
	return Tool{}, false
}

func textResult(id interface{}, text string, isError bool) *JSONRPCResponse {
	result := map[string]interface{}{
		"content": []map[string]interface{}{{"type": "text", "text": text}},
	}
	if isError {
		result["isError"] = true
	}
	return &JSONRPCResponse{JSONRPC: jsonRPCVersion, ID: id, Result: result}
}

// handleMetaTool answers search_tools and describe_tool. For call_tool it
// returns the inner name and arguments for the normal tools/call path.
func (s *Server) handleMetaTool(id interface{}, name string, args json.RawMessage) (resp *JSONRPCResponse, innerName string, innerArgs json.RawMessage) {
	switch name {
	case metaSearchTools:
		var p struct {
			Query  string `json:"query"`
			Limit  int    `json:"limit"`
			Offset int    `json:"offset"`
		}
		_ = json.Unmarshal(args, &p)
		text, _ := searchTools(s.getToolDefinitions(), p.Query, p.Limit, p.Offset)
		return textResult(id, text, false), "", nil
	case metaDescribeTool:
		var p struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal(args, &p)
		def, ok := s.findToolDefinition(p.Name)
		if !ok {
			return textResult(id, fmt.Sprintf("Unknown tool %q. Use search_tools to find one.", p.Name), true), "", nil
		}
		schema, _ := json.MarshalIndent(def.InputSchema, "", "  ")
		return textResult(id, fmt.Sprintf("%s\n\n%s\n\nInput schema:\n%s", def.Name, def.Description, schema), false), "", nil
	case metaCallTool:
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(args, &p); err != nil || p.Name == "" {
			return textResult(id, "call_tool needs {\"name\": ..., \"arguments\": {...}}", true), "", nil
		}
		if len(p.Arguments) == 0 || string(p.Arguments) == "null" {
			p.Arguments = json.RawMessage("{}")
		}
		return nil, p.Name, p.Arguments
	}
	return nil, name, args
}
