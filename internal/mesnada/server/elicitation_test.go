package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	llmtools "github.com/digiogithub/pando/internal/llm/tools"
	"github.com/stretchr/testify/require"
)

type captureOut struct {
	mu   sync.Mutex
	msgs []map[string]any
	sent chan struct{}
}

func (c *captureOut) send(msg any) error {
	raw, _ := json.Marshal(msg)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	c.mu.Lock()
	c.msgs = append(c.msgs, m)
	c.mu.Unlock()
	c.sent <- struct{}{}
	return nil
}

func TestElicitRoundTrip(t *testing.T) {
	session := &Session{ID: "s"}
	session.setCanElicit(true)
	out := &captureOut{sent: make(chan struct{}, 1)}
	session.pushOut(out)

	done := make(chan ElicitResult, 1)
	go func() {
		res, err := session.Elicit(context.Background(), "ok?", map[string]any{"type": "object"})
		require.NoError(t, err)
		done <- res
	}()
	<-out.sent
	req := out.msgs[0]
	require.Equal(t, "elicitation/create", req["method"])
	id := req["id"].(string)
	require.True(t, session.deliver(id, json.RawMessage(`{"jsonrpc":"2.0","id":"`+id+`","result":{"action":"accept","content":{"decision":"allow_once"}}}`)))
	res := <-done
	require.Equal(t, "accept", res.Action)
	require.Equal(t, "allow_once", res.Content["decision"])
}

func TestElicitWithoutCapabilityOrChannel(t *testing.T) {
	session := &Session{ID: "s"}
	_, err := session.Elicit(context.Background(), "x", nil)
	require.ErrorIs(t, err, ErrCannotElicit)

	session.setCanElicit(true) // declared, but no open channel
	_, err = session.Elicit(context.Background(), "x", nil)
	require.ErrorIs(t, err, ErrCannotElicit)
	require.False(t, session.CanElicit())
}

func TestElicitContextEnds(t *testing.T) {
	session := &Session{ID: "s"}
	session.setCanElicit(true)
	session.pushOut(&captureOut{sent: make(chan struct{}, 1)})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err := session.Elicit(ctx, "x", nil)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Empty(t, session.elicit.pending)
}

// peerBinder hands the bound peer to the test tool.
type peerBinder struct {
	fakeBinder
	mu   sync.Mutex
	peer Peer
}

func (b *peerBinder) Bind(ctx context.Context, requested, client string, peer Peer) (string, error) {
	// A real binder asks the peer about itself while binding (regression:
	// bindSession used to hold the session lock here and deadlocked).
	_ = peer.ElicitationDeclared()
	_ = peer.CanElicit()
	b.mu.Lock()
	b.peer = peer
	b.mu.Unlock()
	return b.fakeBinder.Bind(ctx, requested, client, peer)
}

func (b *peerBinder) getPeer() Peer {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.peer
}

// End to end over HTTP: tools/call answered as SSE, the elicitation travels
// on that stream, the client POSTs its answer, the call completes.
func TestHTTPToolsCallElicitationOverSSE(t *testing.T) {
	binder := &peerBinder{fakeBinder: fakeBinder{known: map[string]bool{}}}
	askTool := stubTool{
		info: llmtools.ToolInfo{Name: "ask", Description: "asks", Parameters: map[string]any{}},
		run: func(ctx context.Context, _ llmtools.ToolCall) (llmtools.ToolResponse, error) {
			res, err := binder.getPeer().Elicit(ctx, "Proceed?", map[string]any{"type": "object"})
			if err != nil {
				return llmtools.NewTextErrorResponse(err.Error()), nil
			}
			return llmtools.NewTextResponse("answer=" + res.Action), nil
		},
	}
	srv := New(Config{PandoTools: []llmtools.BaseTool{askTool}, SessionBinder: binder})
	ts := httptest.NewServer(http.HandlerFunc(srv.handleMCP))
	defer ts.Close()

	post := func(body string, sse bool) *http.Response {
		req, _ := http.NewRequest(http.MethodPost, ts.URL, bytes.NewBufferString(body))
		req.Header.Set("Mcp-Session-Id", "e2e")
		req.Header.Set("Content-Type", "application/json")
		if sse {
			req.Header.Set("Accept", "application/json, text/event-stream")
		}
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		return resp
	}

	resp := post(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{"elicitation":{}},"clientInfo":{"name":"lite"}}}`, true)
	resp.Body.Close()

	resp = post(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"ask","arguments":{}}}`, true)
	defer resp.Body.Close()
	require.Equal(t, "text/event-stream", resp.Header.Get("Content-Type"))
	require.Equal(t, "pando-lite", resp.Header.Get(PandoSessionHeader))

	reader := bufio.NewReader(resp.Body)
	readEvent := func() map[string]any {
		for {
			line, err := reader.ReadString('\n')
			require.NoError(t, err)
			if strings.HasPrefix(line, "data: ") {
				var m map[string]any
				require.NoError(t, json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &m))
				return m
			}
		}
	}

	ev := readEvent()
	require.Equal(t, "elicitation/create", ev["method"])
	answer := post(`{"jsonrpc":"2.0","id":"`+ev["id"].(string)+`","result":{"action":"decline"}}`, false)
	require.Equal(t, http.StatusAccepted, answer.StatusCode)
	answer.Body.Close()

	final := readEvent()
	require.EqualValues(t, 2, final["id"])
	content := final["result"].(map[string]any)["content"].([]any)
	require.Equal(t, "answer=decline", content[0].(map[string]any)["text"])
}

// Without the capability the call keeps its plain JSON answer.
func TestHTTPToolsCallWithoutElicitationStaysJSON(t *testing.T) {
	binder := &fakeBinder{known: map[string]bool{}}
	srv := New(Config{PandoTools: []llmtools.BaseTool{sessionEchoTool()}, SessionBinder: binder})
	postMCP(t, srv, "plain", "", initBody)
	req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewBufferString(callBody))
	req.Header.Set("Mcp-Session-Id", "plain")
	req.Header.Set("Accept", "application/json, text/event-stream")
	rec := httptest.NewRecorder()
	srv.handleMCP(rec, req)
	require.Equal(t, "application/json", rec.Header().Get("Content-Type"))
}
