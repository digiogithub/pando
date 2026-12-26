package page

import (
	"context"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/evaluator"
	"github.com/digiogithub/pando/internal/skills"
	"github.com/digiogithub/pando/internal/tui/components/chat"
	"github.com/digiogithub/pando/internal/tui/util"
)

// handleSelfImprovementCommand handles /good [note], /bad [note],
// /feedback good|bad [note] and /proposals [diff|apply|reject <id>]. Output is
// a local notice (never sent to the model).
func (p *ChatPageModel) handleSelfImprovementCommand(input string) (tea.Cmd, bool) {
	line := strings.TrimSpace(input)
	name, args, _ := strings.Cut(strings.TrimPrefix(line, "/"), " ")
	if !strings.HasPrefix(line, "/") {
		return nil, false
	}
	switch name {
	case "proposals":
		out, err := skills.RunProposalsCommand(skills.NewProposalManager(config.WorkingDirectory(), ""), args, "tui")
		if err != nil {
			return util.ReportWarn(err.Error()), true
		}
		return util.CmdHandler(chat.NoticeMsg{Text: out}), true
	case "good", "bad", "feedback":
		rating, note := name, strings.TrimSpace(args)
		if name == "feedback" {
			rating, note, _ = strings.Cut(note, " ")
		}
		if _, ok := evaluator.ParseFeedbackRating(rating); !ok {
			return util.ReportWarn("usage: /good [note] | /bad [note] | /feedback good|bad [note]"), true
		}
		svc := p.app.Evaluator
		if svc == nil || !svc.IsEnabled() {
			return util.ReportWarn("Evaluator is not enabled"), true
		}
		id := p.session.ID
		if id == "" {
			return util.ReportWarn("Open or start a session first."), true
		}
		return func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			res, err := svc.RecordFeedback(ctx, id, rating, strings.TrimSpace(note))
			if err != nil {
				return util.InfoMsg{Type: util.InfoTypeError, Msg: err.Error()}
			}
			return util.InfoMsg{Type: util.InfoTypeInfo, Msg: "Feedback recorded. " + res.Summary()}
		}, true
	}
	return nil, false
}
