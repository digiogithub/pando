package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/digiogithub/pando/internal/app"
	"github.com/digiogithub/pando/internal/caveman"
	"github.com/digiogithub/pando/internal/db"
	"github.com/digiogithub/pando/internal/llm/agent"
	"github.com/digiogithub/pando/internal/message"
	"github.com/digiogithub/pando/internal/permission"
	"github.com/digiogithub/pando/internal/session"
	"github.com/digiogithub/pando/internal/userinput"
)

// runningAgent records the prompts it is asked to run and answers with events.
type runningAgent struct {
	*steerMockAgent
	prompts []string
	events  []agent.AgentEvent
}

func (a *runningAgent) Run(_ context.Context, _ string, prompt string, _ ...message.Attachment) (<-chan agent.AgentEvent, error) {
	a.prompts = append(a.prompts, prompt)
	ch := make(chan agent.AgentEvent, len(a.events))
	for _, ev := range a.events {
		ch <- ev
	}
	close(ch)
	return ch, nil
}

type oneSession struct{ session.Service }

func (oneSession) Get(_ context.Context, id string) (session.Session, error) {
	return session.Session{ID: id}, nil
}

type oneGoal struct {
	db.Querier
	goal *db.SessionGoal
}

func (q oneGoal) GetGoalBySession(context.Context, string) (db.SessionGoal, error) {
	if q.goal == nil {
		return db.SessionGoal{}, sql.ErrNoRows
	}
	return *q.goal, nil
}

func postChat(t *testing.T, ag agent.Service, goal *db.SessionGoal, prompt string) (int, map[string]any) {
	t.Helper()
	s := &Server{
		app: &app.App{
			CoderAgent:  ag,
			Sessions:    oneSession{},
			DBQuerier:   oneGoal{goal: goal},
			Permissions: permission.NewPermissionService(),
			UserInput:   userinput.NewService(),
		},
		bgRunner: NewBackgroundSessionManager(),
	}
	body, _ := json.Marshal(ChatRequest{SessionID: "s1", Prompt: prompt})
	rec := httptest.NewRecorder()
	s.handleChat(rec, httptest.NewRequest(http.MethodPost, "/api/v1/chat", strings.NewReader(string(body))))
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("not one JSON answer: %q", rec.Body.String())
	}
	return rec.Code, out
}

func delta(text string) agent.AgentEvent {
	return agent.AgentEvent{Type: agent.AgentEventTypeContentDelta, Delta: text}
}

func TestChatRunsASlashCommandInsteadOfSendingItToTheModel(t *testing.T) {
	ag := &runningAgent{steerMockAgent: newSteerMockAgent()}
	t.Cleanup(func() { agent.SetCavemanMode("s1", caveman.ModeOff) })

	code, out := postChat(t, ag, nil, "/caveman lite")
	mode, _ := caveman.ParseMode("lite")
	if code != http.StatusOK || out["response"] != caveman.ActivationMessage(mode) || out["sessionId"] != "s1" {
		t.Fatalf("%d %v", code, out)
	}
	if len(ag.prompts) != 0 {
		t.Fatalf("the model was asked %q", ag.prompts)
	}
}

func TestChatReportsARefusedSlashCommand(t *testing.T) {
	code, out := postChat(t, newSteerMockAgent(), nil, "/caveman loud")
	if code != http.StatusUnprocessableEntity || !strings.Contains(out["error"].(string), "unknown caveman level") {
		t.Fatalf("%d %v", code, out)
	}
}

func TestChatReturnsTheGoalOfAGoalStatusCommand(t *testing.T) {
	code, out := postChat(t, newSteerMockAgent(), &db.SessionGoal{Objective: "ship it"}, "/goal-status")
	goal, _ := out["goal"].(map[string]any)
	if code != http.StatusOK || goal["objective"] != "ship it" {
		t.Fatalf("%d %v", code, out)
	}
}

// TestChatWaitsForTheRunASlashCommandStarts covers commands that expand to a
// prompt: the answer carries the text of the run, or its error.
func TestChatWaitsForTheRunASlashCommandStarts(t *testing.T) {
	ag := &runningAgent{steerMockAgent: newSteerMockAgent(), events: []agent.AgentEvent{delta("no "), delta("findings")}}
	code, out := postChat(t, ag, nil, "/vulnhunt ./cmd")
	if code != http.StatusOK || !strings.HasSuffix(out["response"].(string), "no findings") {
		t.Fatalf("%d %v", code, out)
	}
	if len(ag.prompts) != 1 || strings.HasPrefix(ag.prompts[0], "/") {
		t.Fatalf("prompts = %q, want the expanded one", ag.prompts)
	}

	ag.events = []agent.AgentEvent{{Type: agent.AgentEventTypeError, Error: errors.New("provider down")}}
	if code, out = postChat(t, ag, nil, "/vulnhunt ./cmd"); code != http.StatusInternalServerError || out["error"] != "provider down" {
		t.Fatalf("%d %v", code, out)
	}
}

// TestChatSendsAPathToTheModel: a leading slash alone does not make a command.
func TestChatSendsAPathToTheModel(t *testing.T) {
	ag := &runningAgent{steerMockAgent: newSteerMockAgent()}
	if code, out := postChat(t, ag, nil, "/etc/hosts explain"); code != http.StatusOK {
		t.Fatalf("%d %v", code, out)
	}
	if len(ag.prompts) != 1 || ag.prompts[0] != "/etc/hosts explain" {
		t.Fatalf("prompts = %q", ag.prompts)
	}
}
