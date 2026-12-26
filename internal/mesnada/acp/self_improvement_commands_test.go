package acp

import (
	"context"
	"testing"

	acpsdk "github.com/madeindigio/acp-go-sdk"
)

type selfImprovementAgent struct {
	*mockAgentService
	ratings  []string
	runs     []string
	workDirs []string
}

func (s *selfImprovementAgent) RecordSessionFeedback(_ context.Context, sessionID, rating, note string) (string, error) {
	s.ratings = append(s.ratings, sessionID+"|"+rating+"|"+note)
	return "ok", nil
}

func (s *selfImprovementAgent) RunProposalsCommand(workDir, args string) (string, error) {
	s.runs = append(s.runs, args)
	s.workDirs = append(s.workDirs, workDir)
	return "No pending skill proposals.", nil
}

func TestParseSelfImprovementSlashCommands(t *testing.T) {
	for input, want := range map[string]slashCommandKind{
		"/good":               slashCommandGood,
		"/bad wrong file":     slashCommandBad,
		"/proposals":          slashCommandProposals,
		"/proposals apply x1": slashCommandProposals,
	} {
		cmd, ok := parseSlashCommand(input)
		if !ok || cmd.Kind != want {
			t.Fatalf("%q -> %+v %v", input, cmd, ok)
		}
	}
}

func TestPandoACPAgent_FeedbackAndProposalsCommands(t *testing.T) {
	agent, mock, sessionID, acpSession := newCavemanTestSession(t)
	wrapped := &selfImprovementAgent{mockAgentService: mock}
	agent.agentService = wrapped
	ctx := context.Background()

	stop, err := agent.handleSlashCommand(ctx, sessionID, acpSession, slashCommand{Kind: slashCommandBad, Objective: "edited the wrong file"})
	if err != nil || stop != acpsdk.StopReasonEndTurn {
		t.Fatalf("bad: %q %v", stop, err)
	}
	want := acpSession.PandoSessionID() + "|bad|edited the wrong file"
	if len(wrapped.ratings) != 1 || wrapped.ratings[0] != want {
		t.Fatalf("ratings = %v, want %q", wrapped.ratings, want)
	}
	if _, err := agent.handleSlashCommand(ctx, sessionID, acpSession, slashCommand{Kind: slashCommandProposals, Objective: "apply p1"}); err != nil {
		t.Fatal(err)
	}
	if len(wrapped.runs) != 1 || wrapped.runs[0] != "apply p1" || wrapped.workDirs[0] != "/tmp" {
		t.Fatalf("runs = %v dirs = %v", wrapped.runs, wrapped.workDirs)
	}
}

func TestPandoACPAgent_FeedbackWithoutRecorder(t *testing.T) {
	agent, _, sessionID, acpSession := newCavemanTestSession(t)
	if stop, err := agent.handleSlashCommand(context.Background(), sessionID, acpSession, slashCommand{Kind: slashCommandGood}); err != nil || stop != acpsdk.StopReasonEndTurn {
		t.Fatalf("%q %v", stop, err)
	}
}

type hintAgent struct {
	*mockAgentService
	calls int
}

func (h *hintAgent) PendingProposalsHint(string) string {
	h.calls++
	return "1 skill proposal pending review (1 new) - /proposals"
}

func TestProposalsHintShownOncePerSession(t *testing.T) {
	agent, mock, _, acpSession := newCavemanTestSession(t)
	h := &hintAgent{mockAgentService: mock}
	agent.agentService = h
	agent.maybeSendProposalsHint(acpSession)
	agent.maybeSendProposalsHint(acpSession)
	if h.calls != 1 {
		t.Fatalf("hint computed %d times, want once per session", h.calls)
	}
}
