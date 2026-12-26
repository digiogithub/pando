package cmd

import (
	"fmt"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/skills"
)

var skillsProposalsStatus string

// openProposalManager resolves the project directory like the other skills
// commands. Proposals are plain files, so no database is needed.
func openProposalManager() (*skills.ProposalManager, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	if _, err := config.Load(cwd, false, ""); err != nil {
		return nil, fmt.Errorf("load config: %w", err)
	}
	return skills.NewProposalManager(config.WorkingDirectory(), ""), nil
}

var skillsProposalsCmd = &cobra.Command{
	Use:   "proposals",
	Short: "List reviewable patches proposed for SKILL.md skills",
	Long: `The evaluator's judge may propose a targeted edit to a SKILL.md that was active
in a session. Proposals are files under .pando/skills/proposals (project) or
~/.pando/skills/proposals (global skills); nothing is changed until you apply one.

Examples:
  pando skills proposals --status pending
  pando skills diff using-jj-1a2b3c4d
  pando skills apply using-jj-1a2b3c4d
  pando skills rollback <ledger-id>`,
	Args:         cobra.NoArgs,
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		status := strings.ToLower(strings.TrimSpace(skillsProposalsStatus))
		switch status {
		case "", skills.ProposalPending, skills.ProposalApplied, skills.ProposalRejected, skills.ProposalStale, skills.ProposalRolledBack:
		default:
			return fmt.Errorf("--status must be pending, applied, rejected, stale or rolled_back")
		}
		pm, err := openProposalManager()
		if err != nil {
			return err
		}
		props, err := pm.List(status)
		if err != nil {
			return err
		}
		out := cmd.OutOrStdout()
		if len(props) == 0 {
			fmt.Fprintln(out, "No skill proposals.")
			return nil
		}
		w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "ID\tKIND\tSTATUS\tSKILL\tORIGIN\tCONF\tCREATED\tRATIONALE")
		for _, p := range props {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%.2f\t%s\t%s\n", p.ID, p.Kind, p.Status, p.Skill, p.Origin, p.Confidence,
				p.Created.Format("2006-01-02"), truncateOneLine(p.Rationale, 60))
		}
		return w.Flush()
	},
}

var skillsDiffCmd = &cobra.Command{
	Use:          "diff <proposal-id>",
	Short:        "Show the unified diff of a skill proposal",
	Args:         cobra.ExactArgs(1),
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		pm, err := openProposalManager()
		if err != nil {
			return err
		}
		p, err := pm.Get(args[0])
		if err != nil {
			return err
		}
		out := cmd.OutOrStdout()
		fmt.Fprintf(out, "# %s %s (%s) for %s, origin %s", p.ID, p.Kind, p.Status, p.Skill, p.Origin)
		if p.SourceSession != "" {
			fmt.Fprintf(out, ", session %s", p.SourceSession)
		}
		fmt.Fprintln(out)
		if p.Rationale != "" {
			fmt.Fprintf(out, "# rationale: %s\n", p.Rationale)
		}
		fmt.Fprintf(out, "# target: %s\n\n%s", p.SkillPath, p.Diff)
		return nil
	},
}

var skillsApplyCmd = &cobra.Command{
	Use:   "apply <proposal-id>",
	Short: "Apply a pending skill proposal to its SKILL.md",
	Long: `Writes the proposed edit into the skill. It refuses when the skill changed since
the proposal was made, and records the change in .pando/skills/.ledger.jsonl so it
can be undone with "pando skills rollback".`,
	Args:         cobra.ExactArgs(1),
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		pm, err := openProposalManager()
		if err != nil {
			return err
		}
		entry, err := pm.Apply(args[0], "user")
		if err != nil {
			return err
		}
		fmt.Fprintf(cmd.OutOrStdout(), "applied %s to %s\nledger entry: %s (undo with: pando skills rollback %s)\n",
			args[0], entry.SkillPath, entry.ID, entry.ID)
		return nil
	},
}

var skillsRollbackCmd = &cobra.Command{
	Use:          "rollback <ledger-id>",
	Short:        "Undo an applied skill proposal",
	Args:         cobra.ExactArgs(1),
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		pm, err := openProposalManager()
		if err != nil {
			return err
		}
		entry, err := pm.Rollback(args[0], "user")
		if err != nil {
			return err
		}
		fmt.Fprintf(cmd.OutOrStdout(), "rolled back %s: %s restored\nledger entry: %s\n", args[0], entry.SkillPath, entry.ID)
		return nil
	},
}

var skillsLedgerCmd = &cobra.Command{
	Use:          "ledger",
	Short:        "List applied skill changes (use an id with rollback)",
	Args:         cobra.NoArgs,
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		pm, err := openProposalManager()
		if err != nil {
			return err
		}
		entries, err := pm.Ledger()
		if err != nil {
			return err
		}
		out := cmd.OutOrStdout()
		if len(entries) == 0 {
			fmt.Fprintln(out, "The skill ledger is empty.")
			return nil
		}
		w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "ID\tACTION\tSKILL\tPROPOSAL\tORIGIN\tTIME")
		for _, e := range entries {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", e.ID, e.Action, e.Skill, e.ProposalID, e.Origin, e.Timestamp)
		}
		return w.Flush()
	},
}

func truncateOneLine(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= max {
		return s
	}
	return s[:max-1] + "…"
}

func init() {
	skillsProposalsCmd.Flags().StringVar(&skillsProposalsStatus, "status", "", "Only list proposals with this status (pending, applied, rejected, stale, rolled_back)")
	skillsCmd.AddCommand(skillsProposalsCmd, skillsDiffCmd, skillsApplyCmd, skillsRollbackCmd, skillsLedgerCmd)
}

// rejectSkillProposal rejects the SKILL.md proposal with this id, if there is
// one. It reports false when id is not a proposal so the caller can treat it
// as a learned skill id.
func rejectSkillProposal(cmd *cobra.Command, id string) (bool, error) {
	pm, err := openProposalManager()
	if err != nil {
		return false, nil
	}
	if _, err := pm.Get(id); err != nil {
		return false, nil
	}
	if err := pm.Reject(id); err != nil {
		return true, err
	}
	fmt.Fprintf(cmd.OutOrStdout(), "rejected skill proposal: %s\n", id)
	return true, nil
}
