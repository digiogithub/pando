package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	llmtools "github.com/digiogithub/pando/internal/llm/tools"
	"github.com/stretchr/testify/require"
)

func manyTools(n int) []llmtools.BaseTool {
	out := []llmtools.BaseTool{sessionEchoTool()}
	for i := 0; i < n; i++ {
		name := fmt.Sprintf("tool_%02d", i)
		out = append(out, stubTool{
			info: llmtools.ToolInfo{
				Name:        name,
				Description: "Does thing number " + name + ". " + strings.Repeat("Long explanation. ", 30),
				Parameters:  map[string]any{"path": map[string]any{"type": "string", "description": strings.Repeat("x", 200)}},
				Required:    []string{"path"},
			},
			run: func(context.Context, llmtools.ToolCall) (llmtools.ToolResponse, error) {
				return llmtools.NewTextResponse("ran " + name), nil
			},
		})
	}
	return out
}

func rpc(t *testing.T, srv *Server, header http.Header, body string) map[string]any {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewBufferString(body))
	req.Header.Set("Mcp-Session-Id", "compact")
	for k, v := range header {
		req.Header[k] = v
	}
	rec := httptest.NewRecorder()
	srv.handleMCP(rec, req)
	var out map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
	return out
}

func TestCompactModeMetaTools(t *testing.T) {
	binder := &fakeBinder{known: map[string]bool{}}
	srv := New(Config{PandoTools: manyTools(60), SessionBinder: binder, Compact: true})

	list := rpc(t, srv, nil, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	raw, _ := json.Marshal(list["result"])
	tools := list["result"].(map[string]any)["tools"].([]any)
	require.Len(t, tools, 3)
	require.Less(t, len(raw), 2500, "compact tools/list must stay small")

	full := rpc(t, srv, http.Header{CompactToolsHeader: {"full"}}, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	fullRaw, _ := json.Marshal(full["result"])
	require.Greater(t, len(fullRaw), 10*len(raw), "full catalog is the big one")

	search := rpc(t, srv, nil, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"search_tools","arguments":{"query":"tool_07"}}}`)
	require.Contains(t, resultText(t, search), "tool_07: Does thing number tool_07.")

	page := rpc(t, srv, nil, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"search_tools","arguments":{"limit":5}}}`)
	require.Contains(t, resultText(t, page), "5 of 61 tools (more with offset=5)")

	desc := rpc(t, srv, nil, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"describe_tool","arguments":{"name":"tool_03"}}}`)
	require.Contains(t, resultText(t, desc), `"required"`)

	call := rpc(t, srv, nil, `{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"call_tool","arguments":{"name":"tool_03","arguments":{"path":"a"}}}}`)
	require.Equal(t, "ran tool_03", resultText(t, call))

	// Recorded under the real tool name; search/describe are not recorded.
	require.Len(t, binder.recorded, 1)
	require.Equal(t, "tool_03", binder.recorded[0].Name)

	unknown := rpc(t, srv, nil, `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"call_tool","arguments":{"name":"nope"}}}`)
	require.NotNil(t, unknown["error"])
}

func TestCompactHeaderTurnsItOnPerRequest(t *testing.T) {
	srv := New(Config{PandoTools: manyTools(3)})
	list := rpc(t, srv, http.Header{CompactToolsHeader: {"compact"}}, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	require.Len(t, list["result"].(map[string]any)["tools"].([]any), 3)
	require.Equal(t, metaSearchTools, list["result"].(map[string]any)["tools"].([]any)[0].(map[string]any)["name"])
	plain := rpc(t, srv, nil, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	require.Len(t, plain["result"].(map[string]any)["tools"].([]any), 4)
}
