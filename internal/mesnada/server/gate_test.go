package server

import (
	"context"
	"errors"
	"testing"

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
