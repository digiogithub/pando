package acp

import (
	"context"

	"github.com/digiogithub/pando/internal/config"
	acpsdk "github.com/madeindigio/acp-go-sdk"
)

// SessionFeedbackRecorder is optionally implemented by the AgentService
// adapter: it stores explicit good/bad feedback for a session and returns a
// one-line summary of the re-score.
type SessionFeedbackRecorder interface {
	RecordSessionFeedback(ctx context.Context, sessionID, rating, note string) (string, error)
}

// SkillProposalsRunner is optionally implemented by the AgentService adapter:
// it runs the shared /proposals command (internal/skills, which this package
// cannot import) for a project directory.
type SkillProposalsRunner interface {
	RunProposalsCommand(workDir, args string) (string, error)
}

// processFeedbackCommand handles `/good [note]` and `/bad [note]`.
func (a *PandoACPAgent) processFeedbackCommand(ctx context.Context, acpSession *ACPServerSession, rating, note string) (acpsdk.StopReason, error) {
	rec, ok := a.agentService.(SessionFeedbackRecorder)
	text := "Session feedback is not available (the self-improvement evaluator is not wired)."
	if ok {
		summary, err := rec.RecordSessionFeedback(ctx, acpSession.PandoSessionID(), rating, note)
		if err != nil {
			text = "Feedback not recorded: " + err.Error()
		} else {
			text = "Feedback recorded. " + summary
		}
	}
	if err := a.sendAgentText(acpSession, text); err != nil {
		return "", err
	}
	return acpsdk.StopReasonEndTurn, nil
}

// proposalsWorkDir is the project whose skill proposals are reviewed.
func proposalsWorkDir(acpSession *ACPServerSession) string {
	if acpSession != nil && acpSession.WorkDir != "" {
		return acpSession.WorkDir
	}
	return config.WorkingDirectory()
}

// processProposalsCommand handles `/proposals [diff|apply|reject <id>]`.
// Applying is the user's explicit action; it is recorded with actor "acp".
func (a *PandoACPAgent) processProposalsCommand(acpSession *ACPServerSession, args string) (acpsdk.StopReason, error) {
	out := "Skill proposals are not available in this session."
	if runner, ok := a.agentService.(SkillProposalsRunner); ok {
		var err error
		out, err = runner.RunProposalsCommand(proposalsWorkDir(acpSession), args)
		if err != nil {
			out = err.Error()
		}
	}
	if err := a.sendAgentText(acpSession, out); err != nil {
		return "", err
	}
	return acpsdk.StopReasonEndTurn, nil
}

// SkillProposalsHinter is optionally implemented by the AgentService adapter:
// it returns the "N skill proposals pending" hint ("" when nothing is new).
type SkillProposalsHinter interface {
	PendingProposalsHint(workDir string) string
}

// maybeSendProposalsHint shows the pending skill proposals hint once per ACP
// session, before its first prompt runs. It is sent to the client only and is
// never part of the model prompt, so the frozen prompt stays byte-stable.
func (a *PandoACPAgent) maybeSendProposalsHint(acpSession *ACPServerSession) {
	if acpSession == nil || !acpSession.proposalsHintShown.CompareAndSwap(false, true) {
		return
	}
	hinter, ok := a.agentService.(SkillProposalsHinter)
	if !ok {
		return
	}
	if hint := hinter.PendingProposalsHint(proposalsWorkDir(acpSession)); hint != "" {
		_ = acpSession.SendUpdate(acpsdk.UpdateAgentMessageText("ℹ️ " + hint + "\n\n"))
	}
}
