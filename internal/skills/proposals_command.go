package skills

import (
	"fmt"
	"strings"
)

// RunProposalsCommand implements the /proposals slash command shared by the
// TUI, the Web UI chat and ACP:
//
//	/proposals               list pending proposals (and mark them seen)
//	/proposals diff <id>     show one proposal with its diff
//	/proposals apply <id>    apply it (explicit human action)
//	/proposals reject <id>   reject it
//
// actor is recorded in the ledger on apply.
func RunProposalsCommand(m *ProposalManager, args, actor string) (string, error) {
	fields := strings.Fields(args)
	verb := "list"
	if len(fields) > 0 {
		verb = strings.ToLower(fields[0])
	}
	id := ""
	if len(fields) > 1 {
		id = fields[1]
	}
	needID := func() error {
		if id == "" {
			return fmt.Errorf("usage: /proposals %s <id>", verb)
		}
		return nil
	}
	switch verb {
	case "list", "ls", "pending":
		list, err := m.List(ProposalPending)
		if err != nil {
			return "", err
		}
		_ = m.MarkSeen()
		if len(list) == 0 {
			return "No pending skill proposals.", nil
		}
		var b strings.Builder
		fmt.Fprintf(&b, "%d pending skill proposal(s):\n", len(list))
		for _, p := range list {
			fmt.Fprintf(&b, "- %s [%s] %s (%s)", p.ID, p.Kind, p.Skill, p.Origin)
			if r := oneLine(p.Rationale, 100); r != "" {
				fmt.Fprintf(&b, ": %s", r)
			}
			b.WriteString("\n")
		}
		b.WriteString("Review with /proposals diff <id>, then /proposals apply <id> or /proposals reject <id>.")
		return b.String(), nil
	case "diff", "show":
		if err := needID(); err != nil {
			return "", err
		}
		p, err := m.Get(id)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("%s [%s] %s - %s, origin %s\n%s\n\n```diff\n%s```", p.ID, p.Kind, p.Skill, p.Status, p.Origin,
			p.Rationale, strings.TrimRight(p.Diff, "\n")+"\n"), nil
	case "apply":
		if err := needID(); err != nil {
			return "", err
		}
		entry, err := m.Apply(id, actor)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("Applied %s to %s (ledger %s; undo with `pando skills rollback %s`). It reaches new sessions.", id, entry.SkillPath, entry.ID, entry.ID), nil
	case "reject":
		if err := needID(); err != nil {
			return "", err
		}
		if err := m.Reject(id); err != nil {
			return "", err
		}
		return "Rejected " + id + ".", nil
	}
	return "", fmt.Errorf("usage: /proposals [diff|apply|reject <id>]")
}

func oneLine(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len([]rune(s)) > max {
		s = string([]rune(s)[:max]) + "..."
	}
	return s
}
