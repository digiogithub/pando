package tools

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/permission"
	"github.com/digiogithub/pando/internal/pubsub"
)

func precheckCtx(sessionID string) context.Context {
	ctx := context.WithValue(context.Background(), SessionIDContextKey, sessionID)
	return context.WithValue(ctx, MessageIDContextKey, "m1")
}

func TestWebToolsPermissionPreGranted(t *testing.T) {
	prev := config.Get()
	config.SetForTests(&config.Config{WorkingDir: t.TempDir()})
	t.Cleanup(func() { config.SetForTests(prev) })

	perms := permission.NewPermissionService()
	webTools := []BaseTool{NewFetchTool(perms), NewWebSearchTool(perms)}
	for _, tool := range webTools {
		pc, ok := tool.(PermissionPrechecker)
		if !ok {
			t.Fatalf("%s must implement PermissionPrechecker", tool.Info().Name)
		}
		if pc.PermissionPreGranted(precheckCtx("s1"), ToolCall{Name: tool.Info().Name}) {
			t.Fatalf("%s pre-checked as granted with no grant", tool.Info().Name)
		}
	}

	perms.AutoApproveSession("s1")
	for _, tool := range webTools {
		pc := tool.(PermissionPrechecker)
		if !pc.PermissionPreGranted(precheckCtx("s1"), ToolCall{Name: tool.Info().Name}) {
			t.Fatalf("%s must pre-check as granted in an auto-approved session", tool.Info().Name)
		}
		if pc.PermissionPreGranted(precheckCtx("s2"), ToolCall{Name: tool.Info().Name}) {
			t.Fatalf("%s: auto-approve of s1 must not cover s2", tool.Info().Name)
		}
	}

	// A service without the optional pre-check (wrappers, fakes) answers false.
	wrapped := &recordingPermissions{Service: perms}
	if NewFetchTool(wrapped).(PermissionPrechecker).PermissionPreGranted(precheckCtx("s1"), ToolCall{}) {
		t.Fatal("a service without Prechecker must never pre-check as granted")
	}
}

// The pre-check covers exactly the request Run raises: after the user answers
// a fetch prompt with "allow for session", the next fetch pre-checks as
// granted and runs without a new prompt.
func TestFetchPreCheckMatchesRunRequestScope(t *testing.T) {
	prev := config.Get()
	config.SetForTests(&config.Config{WorkingDir: t.TempDir()})
	t.Cleanup(func() { config.SetForTests(prev) })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("hello"))
	}))
	defer srv.Close()

	perms := permission.NewPermissionService()
	var prompts atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events := perms.Subscribe(ctx)
	go func() {
		for ev := range events {
			if ev.Type == pubsub.CreatedEvent {
				prompts.Add(1)
				perms.GrantPersistant(ev.Payload)
			}
		}
	}()

	tool := NewFetchTool(perms)
	pc := tool.(PermissionPrechecker)
	call := ToolCall{ID: "c1", Name: FetchToolName, Input: `{"url":"` + srv.URL + `/a","format":"text","browser":"http"}`}
	if pc.PermissionPreGranted(precheckCtx("s1"), call) {
		t.Fatal("first fetch must not be pre-granted")
	}
	if resp, err := tool.Run(precheckCtx("s1"), call); err != nil || resp.IsError {
		t.Fatalf("first fetch: %v %+v", err, resp)
	}
	if prompts.Load() != 1 {
		t.Fatalf("prompts = %d, want 1", prompts.Load())
	}

	call2 := ToolCall{ID: "c2", Name: FetchToolName, Input: `{"url":"` + srv.URL + `/b","format":"text","browser":"http"}`}
	if !pc.PermissionPreGranted(precheckCtx("s1"), call2) {
		t.Fatal("after an allow-for-session grant the next fetch must pre-check as granted")
	}
	if resp, err := tool.Run(precheckCtx("s1"), call2); err != nil || resp.IsError {
		t.Fatalf("second fetch: %v %+v", err, resp)
	}
	if prompts.Load() != 1 {
		t.Fatalf("prompts = %d, want still 1 (second fetch was pre-granted)", prompts.Load())
	}
}
