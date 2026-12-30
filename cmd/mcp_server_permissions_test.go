package cmd

import (
	"context"
	"errors"
	"testing"

	mesnadaServer "github.com/digiogithub/pando/internal/mesnada/server"
	"github.com/digiogithub/pando/internal/permission"
	"github.com/digiogithub/pando/internal/userinput"
)

type fakePeer struct {
	can     bool
	answer  mesnadaServer.ElicitResult
	err     error
	asked   int
	schemas []map[string]any
}

func (p *fakePeer) CanElicit() bool { return p.can }

func (p *fakePeer) ElicitationDeclared() bool { return p.can }

func (p *fakePeer) Elicit(_ context.Context, _ string, schema map[string]any) (mesnadaServer.ElicitResult, error) {
	p.asked++
	p.schemas = append(p.schemas, schema)
	if !p.can {
		return mesnadaServer.ElicitResult{}, mesnadaServer.ErrCannotElicit
	}
	return p.answer, p.err
}

func accept(decision string) mesnadaServer.ElicitResult {
	return mesnadaServer.ElicitResult{Action: "accept", Content: map[string]any{"decision": decision}}
}

func decisionsOffered(schema map[string]any) []string {
	props := schema["properties"].(map[string]any)
	return props["decision"].(map[string]any)["enum"].([]string)
}

func TestMCPPermissionPolicyDecide(t *testing.T) {
	req := permission.CreatePermissionRequest{SessionID: "s", ToolName: "bash", Action: "execute", Path: "/w"}

	t.Run("allow once asks every time", func(t *testing.T) {
		p := newMCPPermissionPolicy(mcpPermAsk, nil)
		peer := &fakePeer{can: true, answer: accept(decisionAllowOnce)}
		if !p.decide("s", peer, req) || !p.decide("s", peer, req) || peer.asked != 2 {
			t.Fatalf("allow once: asked=%d", peer.asked)
		}
	})
	t.Run("allow for session is remembered", func(t *testing.T) {
		p := newMCPPermissionPolicy(mcpPermAsk, nil)
		peer := &fakePeer{can: true, answer: accept(decisionAllowSession)}
		if !p.decide("s", peer, req) || !p.decide("s", peer, req) || peer.asked != 1 {
			t.Fatalf("session grant: asked=%d", peer.asked)
		}
	})
	t.Run("dangerous request never offers or reuses a session grant", func(t *testing.T) {
		p := newMCPPermissionPolicy(mcpPermAsk, nil)
		peer := &fakePeer{can: true, answer: accept(decisionAllowSession)}
		danger := req
		danger.ForcePrompt = true
		p.decide("s", peer, danger)
		p.decide("s", peer, danger)
		if peer.asked != 2 {
			t.Fatalf("ForcePrompt reused a grant: asked=%d", peer.asked)
		}
		for _, d := range decisionsOffered(peer.schemas[0]) {
			if d == decisionAllowSession {
				t.Fatal("ForcePrompt offered allow_session")
			}
		}
	})
	t.Run("deny answer, decline and errors deny", func(t *testing.T) {
		p := newMCPPermissionPolicy(mcpPermAsk, nil)
		for _, peer := range []*fakePeer{
			{can: true, answer: accept(decisionDeny)},
			{can: true, answer: mesnadaServer.ElicitResult{Action: "decline"}},
			{can: true, err: errors.New("boom")},
			{can: false},
		} {
			if p.decide("s", peer, req) {
				t.Fatalf("approved with %+v", peer)
			}
		}
	})
	t.Run("deny mode never asks", func(t *testing.T) {
		p := newMCPPermissionPolicy(mcpPermDeny, nil)
		peer := &fakePeer{can: true, answer: accept(decisionAllowOnce)}
		if p.decide("s", peer, req) || peer.asked != 0 {
			t.Fatal("deny mode approved or asked")
		}
	})
}

func TestMCPPermissionModeValidation(t *testing.T) {
	for in, want := range map[string]string{"": "ask", "ASK": "ask", "auto": "auto", " deny ": "deny"} {
		got, err := normalizeMCPPermissionMode(in)
		if err != nil || got != want {
			t.Errorf("normalize(%q) = %q, %v", in, got, err)
		}
	}
	if _, err := normalizeMCPPermissionMode("yolo"); err == nil {
		t.Error("accepted unknown mode")
	}
	if err := validateMCPPermissionMode(mcpPermAuto, true, "0.0.0.0"); err == nil {
		t.Error("auto allowed on a non-loopback HTTP listener")
	}
	for _, ok := range []struct {
		mode string
		http bool
		host string
	}{{mcpPermAuto, true, "127.0.0.1"}, {mcpPermAuto, false, "0.0.0.0"}, {mcpPermAsk, true, "0.0.0.0"}} {
		if err := validateMCPPermissionMode(ok.mode, ok.http, ok.host); err != nil {
			t.Errorf("validate(%+v): %v", ok, err)
		}
	}
}

// The real permission service routes a bound session's request to the peer.
func TestMCPPermissionPolicyWithPermissionService(t *testing.T) {
	svc := permission.NewPermissionService()
	p := newMCPPermissionPolicy(mcpPermAsk, svc)
	peer := &fakePeer{can: true, answer: accept(decisionAllowOnce)}
	p.attach("bound", peer)
	if !svc.Request(permission.CreatePermissionRequest{SessionID: "bound", ToolName: "write", Action: "write", Path: "/x"}) {
		t.Fatal("bound session request not approved through the peer")
	}
	p.detach("bound", peer)
	if p.peer("bound") != nil {
		t.Fatal("detach kept the peer")
	}
}

func TestMCPAnswerQuestion(t *testing.T) {
	svc := userinput.NewService()
	p := newMCPPermissionPolicy(mcpPermAsk, nil)
	peer := &fakePeer{can: true, answer: mesnadaServer.ElicitResult{Action: "accept", Content: map[string]any{"q1": "B", "q1_other": "note"}}}
	p.peers["s"] = peer
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p.serveUserInput(ctx, svc)

	resp := svc.Ask(userinput.CreateAskRequest{SessionID: "s", Questions: []userinput.Question{{
		ID: "q1", Question: "Pick", Options: []userinput.Option{{Label: "A"}, {Label: "B"}},
	}}})
	if resp.Cancelled || len(resp.Answers) != 1 || resp.Answers[0].Selected[0] != "B" || resp.Answers[0].OtherText != "note" {
		t.Fatalf("unexpected answer: %+v", resp)
	}

	p.peers["s"] = &fakePeer{can: false}
	resp = svc.Ask(userinput.CreateAskRequest{SessionID: "s", Questions: []userinput.Question{{ID: "q1", Question: "Pick"}}})
	if !resp.Cancelled {
		t.Fatal("a client that cannot be asked must cancel the question")
	}
}

func TestMCPPermissionPolicyInstance(t *testing.T) {
	req := permission.CreatePermissionRequest{SessionID: "s", ToolName: "write", Action: "write", Path: "/x"}

	// ask + client without elicitation: no handler, Pando's UI answers.
	svc := permission.NewPermissionService()
	p := newMCPPermissionPolicy(mcpPermAsk, svc)
	p.instance = true
	p.attach("s", &fakePeer{can: false})
	events := svc.Subscribe(context.Background())
	done := make(chan bool, 1)
	go func() { done <- svc.Request(req) }()
	ev := <-events
	svc.Grant(ev.Payload) // the UI approves
	if !<-done {
		t.Fatal("UI grant did not reach the request")
	}

	// auto in an instance approves the bound session only, never
	// NeverAutoApprove requests.
	svc2 := permission.NewPermissionService()
	p2 := newMCPPermissionPolicy(mcpPermAuto, svc2)
	p2.instance = true
	p2.attach("bound", &fakePeer{})
	if !svc2.Request(permission.CreatePermissionRequest{SessionID: "bound", ToolName: "bash", Action: "execute"}) {
		t.Fatal("auto did not approve the bound session")
	}
	never := permission.CreatePermissionRequest{SessionID: "bound", ToolName: "bash", Action: "execute", NeverAutoApprove: true}
	if svc2.Request(never) {
		t.Fatal("auto approved a NeverAutoApprove request")
	}
}
