package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	llmtools "github.com/digiogithub/pando/internal/llm/tools"
	"github.com/stretchr/testify/require"
)

type fakeBinder struct {
	mu       sync.Mutex
	known    map[string]bool
	created  []string
	recorded []ToolCallRecord
	into     []string
}

func (b *fakeBinder) Release(string, Peer) {}

func (b *fakeBinder) Bind(_ context.Context, requested, client string, _ Peer) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if requested != "" {
		if !b.known[requested] {
			return "", errors.New("not found")
		}
		return requested, nil
	}
	id := "pando-" + client
	b.created = append(b.created, id)
	b.known[id] = true
	return id, nil
}

func (b *fakeBinder) Record(_ context.Context, sessionID string, call ToolCallRecord) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.into = append(b.into, sessionID)
	b.recorded = append(b.recorded, call)
}

func sessionEchoTool() llmtools.BaseTool {
	return stubTool{
		info: llmtools.ToolInfo{Name: "whoami", Description: "Returns the tool session id", Parameters: map[string]any{}},
		run: func(ctx context.Context, _ llmtools.ToolCall) (llmtools.ToolResponse, error) {
			id, _ := ctx.Value(llmtools.SessionIDContextKey).(string)
			return llmtools.NewTextResponse(id), nil
		},
	}
}

func postMCP(t *testing.T, srv *Server, mcpSession, pandoSession string, body string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewBufferString(body))
	if mcpSession != "" {
		req.Header.Set("Mcp-Session-Id", mcpSession)
	}
	if pandoSession != "" {
		req.Header.Set(PandoSessionHeader, pandoSession)
	}
	rec := httptest.NewRecorder()
	srv.handleMCP(rec, req)
	var out map[string]any
	if rec.Body.Len() > 0 {
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
	}
	return rec, out
}

func resultText(t *testing.T, resp map[string]any) string {
	t.Helper()
	result, ok := resp["result"].(map[string]any)
	require.True(t, ok, "no result in %v", resp)
	content := result["content"].([]any)
	return content[0].(map[string]any)["text"].(string)
}

const initBody = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","clientInfo":{"name":"lite"}}}`
const callBody = `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"whoami","arguments":{}}}`

func TestSessionBindingNewSessionPerClient(t *testing.T) {
	binder := &fakeBinder{known: map[string]bool{}}
	srv := New(Config{PandoTools: []llmtools.BaseTool{sessionEchoTool()}, SessionBinder: binder})

	rec, resp := postMCP(t, srv, "mcp-1", "", initBody)
	require.Equal(t, "pando-lite", rec.Header().Get(PandoSessionHeader))
	meta := resp["result"].(map[string]any)["_meta"].(map[string]any)
	require.Equal(t, "pando-lite", meta["pando/sessionId"])

	_, resp = postMCP(t, srv, "mcp-1", "", callBody)
	require.Equal(t, "pando-lite", resultText(t, resp), "tools must see the Pando session id")

	require.Equal(t, []string{"pando-lite"}, binder.created, "one session per MCP session")
	require.Len(t, binder.recorded, 1)
	require.Equal(t, "whoami", binder.recorded[0].Name)
	require.Equal(t, "pando-lite", binder.recorded[0].Output)
	require.Equal(t, []string{"pando-lite"}, binder.into)
}

func TestSessionBindingRequestedSession(t *testing.T) {
	binder := &fakeBinder{known: map[string]bool{"existing": true}}
	srv := New(Config{PandoTools: []llmtools.BaseTool{sessionEchoTool()}, SessionBinder: binder})

	// A client that skips initialize is bound on its first call.
	_, resp := postMCP(t, srv, "mcp-2", "existing", callBody)
	require.Equal(t, "existing", resultText(t, resp))
	require.Empty(t, binder.created)

	// Asking for another session on the same MCP session is refused.
	_, resp = postMCP(t, srv, "mcp-2", "other", callBody)
	require.NotNil(t, resp["error"])

	// An unknown session is refused at bind time.
	_, resp = postMCP(t, srv, "mcp-3", "missing", initBody)
	require.NotNil(t, resp["error"])
}

func TestSessionBindingDisabledKeepsMCPSessionID(t *testing.T) {
	srv := New(Config{PandoTools: []llmtools.BaseTool{sessionEchoTool()}})
	rec, _ := postMCP(t, srv, "mcp-4", "", initBody)
	require.Empty(t, rec.Header().Get(PandoSessionHeader))
	_, resp := postMCP(t, srv, "mcp-4", "", callBody)
	require.Equal(t, "mcp-4", resultText(t, resp))
}
