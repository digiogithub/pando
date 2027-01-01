package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/digiogithub/pando/internal/hostgate"
)

// TestAClosedGateRefusesEveryTool: the tool does not run and no Pando session is
// created, directly or through compact mode, while the catalogue stays readable.
func TestAClosedGateRefusesEveryTool(t *testing.T) {
	hostgate.Set(func(context.Context) error { return errors.New("sign in first") })
	t.Cleanup(func() { hostgate.Set(nil) })

	for name, tc := range map[string]struct {
		compact bool
		call    string
	}{
		"direct":  {false, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"tool_03","arguments":{"path":"a"}}}`},
		"compact": {true, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"call_tool","arguments":{"name":"tool_03","arguments":{"path":"a"}}}}`},
	} {
		t.Run(name, func(t *testing.T) {
			binder := &fakeBinder{known: map[string]bool{}}
			srv := New(Config{PandoTools: manyTools(5), SessionBinder: binder, Compact: tc.compact})

			out := rpc(t, srv, nil, tc.call)
			require.Equal(t, "Error: sign in first", resultText(t, out))
			require.Equal(t, true, out["result"].(map[string]any)["isError"])
			require.Empty(t, binder.recorded)
			require.Empty(t, binder.known, "a refused call must not create a session")

			list := rpc(t, srv, nil, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
			require.NotEmpty(t, list["result"].(map[string]any)["tools"])
		})
	}
}

// TestAGateThatClosesEndsAToolCall already running, with the gate's reason.
func TestAGateThatClosesEndsAToolCall(t *testing.T) {
	var closed atomic.Bool
	hostgate.Set(func(context.Context) error {
		if closed.Load() {
			return errors.New("sign in first")
		}
		return nil
	})
	t.Cleanup(func() { hostgate.Set(nil) })
	srv := New(Config{PandoTools: manyTools(1), SessionBinder: &fakeBinder{known: map[string]bool{}}})
	srv.tools["tool_00"] = func(ctx context.Context, _ json.RawMessage) (interface{}, error) {
		closed.Store(true)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(10 * time.Second):
			return "ran to completion", nil
		}
	}
	out := rpc(t, srv, nil, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"tool_00","arguments":{"path":"a"}}}`)
	require.Equal(t, "Error: sign in first", resultText(t, out))
}

// TestAClosedGateGuardsTheListener: what shows or changes tasks is refused; the
// health checks, the UI's own files and the MCP endpoint answer.
func TestAClosedGateGuardsTheListener(t *testing.T) {
	for path, guarded := range map[string]bool{
		"/health": false, "/mcp": false, "/mcp/sse": false, "/ui": false, "/ui/assets/x.png": false, "/mesnada/acp/health": false,
		"/api/tasks": true, "/api/tasks/1/log": true, "/ui/purge": true, "/ui/partials/tasks": true,
		"/mesnada/acp": true, "/mesnada/acp/events": true, "/something/new": true,
	} {
		require.Equal(t, guarded, gateGuards(httptest.NewRequest("GET", path, nil)), path)
	}
}
