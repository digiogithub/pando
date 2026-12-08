package cmd

import (
	"encoding/json"
	"fmt"
	"os"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/db"
	"github.com/digiogithub/pando/internal/skills"
)

var skillsUsageJSON bool

var skillsUsageCmd = &cobra.Command{
	Use:   "usage",
	Short: "Show which SKILL.md skills were used and how they scored",
	Long: `Lists every discovered SKILL.md skill with the number of sessions that used it
(keyword auto-activation or the model's skill tool), the mean reward of the
evaluated sessions and when it was last used. Skills never used, or not used for
30 days, are flagged.`,
	Args:         cobra.NoArgs,
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		cwd, err := os.Getwd()
		if err != nil {
			return err
		}
		cfg, err := config.Load(cwd, false, "")
		if err != nil {
			return fmt.Errorf("load config: %w", err)
		}
		wd := config.WorkingDirectory()
		discovered, err := skills.DiscoverSkills(skills.ConfiguredDiscoveryPaths(wd, cfg.Skills.Paths))
		if err != nil {
			return fmt.Errorf("discover skills: %w", err)
		}
		names := make([]string, 0, len(discovered))
		for _, sk := range discovered {
			names = append(names, sk.Metadata.Name)
		}

		var stats []db.SkillStat
		conn, err := db.Connect()
		if err != nil {
			fmt.Fprintf(cmd.ErrOrStderr(), "warning: usage database unavailable: %v\n", err)
		} else {
			defer conn.Close()
			if stats, err = db.New(conn).ListSkillStats(skillsCtx(cmd)); err != nil {
				return err
			}
		}
		rows := skills.BuildUsageRows(names, stats, time.Now())

		out := cmd.OutOrStdout()
		if skillsUsageJSON {
			enc := json.NewEncoder(out)
			enc.SetIndent("", "  ")
			return enc.Encode(rows)
		}
		if len(rows) == 0 {
			fmt.Fprintln(out, "No skills discovered.")
			return nil
		}
		w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "SKILL\tSESSIONS\tEVALUATED\tSUCCESS\tLAST USED\tFLAG")
		for _, r := range rows {
			last, success, flag := "-", "-", ""
			if !r.LastUsed.IsZero() {
				last = r.LastUsed.Format("2006-01-02")
			}
			if r.EvalCount > 0 {
				success = fmt.Sprintf("%.2f", r.SuccessRate)
			}
			switch {
			case r.NeverUsed:
				flag = "never used"
			case r.Stale:
				flag = "unused 30d"
			}
			fmt.Fprintf(w, "%s\t%d\t%d\t%s\t%s\t%s\n", r.Name, r.Sessions, r.EvalCount, success, last, flag)
		}
		return w.Flush()
	},
}

func init() {
	skillsUsageCmd.Flags().BoolVar(&skillsUsageJSON, "json", false, "Print the usage as JSON")
	skillsCmd.AddCommand(skillsUsageCmd)
}
