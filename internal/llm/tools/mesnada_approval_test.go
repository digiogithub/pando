package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/permission"
)

const mesnadaApprovalSession = "session-approval"

var mesnadaLaunches = []struct {
	name  string
	tool  func(t *testing.T, perms permission.Service) BaseTool
	input map[string]any
}{
	{"spawn", func(t *testing.T, p permission.Service) BaseTool {
		return NewMesnadaSpawnTool(newPolicyTestOrchestrator(t), p)
	}, map[string]any{"prompt": "do it", "engine": "disabled-for-test"}},
	{"relaunch", func(t *testing.T, p permission.Service) BaseTool {
		return NewMesnadaSpawnTool(newPolicyTestOrchestrator(t), p)
	}, map[string]any{"task_id": "no-such-task"}},
	{"swarm", func(t *testing.T, p permission.Service) BaseTool {
		return NewMesnadaSwarmTool(newPolicyTestOrchestrator(t), p)
	}, map[string]any{"goal": "g", "workers": []map[string]any{{"prompt": "w", "engine": "disabled-for-test"}}}},
}

func runLaunch(t *testing.T, tool BaseTool, input map[string]any) (ToolResponse, error) {
	t.Helper()
	raw, _ := json.Marshal(input)
	ctx := context.WithValue(context.Background(), SessionIDContextKey, mesnadaApprovalSession)
	ctx = context.WithValue(ctx, MessageIDContextKey, "msg-1")
	return tool.Run(ctx, ToolCall{ID: "c1", Input: string(raw)})
}

// In an explicit-approval session every launch path prompts even with
// auto-approve on, and a denial stops it.
func TestSubagentLaunchPromptsInExplicitApprovalSession(t *testing.T) {
	for _, tc := range mesnadaLaunches {
		t.Run(tc.name, func(t *testing.T) {
			setMesnadaPolicy(t, func(c *config.Config) { c.WorkingDir = t.TempDir() })
			perms := newAnsweringPermissions(t, func(svc permission.Service, req permission.PermissionRequest) {
				svc.Deny(req)
			})
			perms.AutoApproveSession(mesnadaApprovalSession)
			perms.RequireExplicitApprovalSession(mesnadaApprovalSession)

			_, err := runLaunch(t, tc.tool(t, perms), tc.input)
			if !errors.Is(err, permission.ErrorPermissionDenied) {
				t.Fatalf("err = %v, want permission denied", err)
			}
			pub := perms.Published()
			if len(pub) != 1 || pub[0].Action != "launch" || !pub[0].RequireExplicitApproval ||
				pub[0].SessionID != mesnadaApprovalSession || !strings.Contains(pub[0].Description, "aunch") {
				t.Fatalf("published = %+v, want one explicit launch prompt", pub)
			}
		})
	}
}

// Without the mark nothing changes: the launch reaches the orchestrator (which
// rejects these inputs, so no process starts) and nobody is asked.
func TestSubagentLaunchDoesNotPromptInOrdinarySession(t *testing.T) {
	for _, tc := range mesnadaLaunches {
		t.Run(tc.name, func(t *testing.T) {
			setMesnadaPolicy(t, func(c *config.Config) {
				c.WorkingDir = t.TempDir()
				c.Mesnada.Orchestrator.DisabledEngines = []string{"disabled-for-test"}
			})
			perms := newAnsweringPermissions(t, func(svc permission.Service, req permission.PermissionRequest) {
				svc.Deny(req)
			})

			resp, err := runLaunch(t, tc.tool(t, perms), tc.input)
			if err != nil || !resp.IsError {
				t.Fatalf("resp=%+v err=%v, want the orchestrator's own error", resp, err)
			}
			if n := len(perms.Published()); n != 0 {
				t.Fatalf("published = %d prompts, want 0", n)
			}
		})
	}
}
