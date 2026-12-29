package cmd

import (
	"encoding/json"
	"fmt"
	"os"
	"text/tabwriter"
	"time"

	"github.com/digiogithub/pando/internal/llmproxy"
	"github.com/spf13/cobra"
)

var llmProxyUsageCmd = &cobra.Command{
	Use:   "usage",
	Short: "Show token usage and estimated cost of requests served by the LLM proxy",
	Long: `Summarise the LLM proxy usage ledger ($XDG_CONFIG_HOME/pando/llm-proxy/usage.jsonl,
written by "pando llm-proxy" and "pando launch") per model: requests, errors,
how many were forwarded natively, input/output/cache tokens and the cost
estimated from Pando's model prices (0 for models without a price, such as
Copilot subscriptions or local models).`,
	Example: `  pando llm-proxy usage
  pando llm-proxy usage --since 7d
  pando llm-proxy usage --since 2026-12-01 --json`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		sinceFlag, _ := cmd.Flags().GetString("since")
		asJSON, _ := cmd.Flags().GetBool("json")
		since, err := parseSince(sinceFlag, time.Now())
		if err != nil {
			return err
		}
		rows, err := llmproxy.SummarizeUsage(since)
		if err != nil {
			return err
		}
		if asJSON {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			if rows == nil {
				rows = []llmproxy.UsageSummary{}
			}
			return enc.Encode(rows)
		}
		if len(rows) == 0 {
			fmt.Printf("No proxied requests since %s.\n", since.Format(time.RFC3339))
			return nil
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', tabwriter.AlignRight)
		fmt.Fprintln(tw, "MODEL\tREQUESTS\tERRORS\tNATIVE\tINPUT\tOUTPUT\tCACHE READ\tCACHE WRITE\tCOST USD\t")
		var total llmproxy.UsageSummary
		for _, r := range rows {
			fmt.Fprintf(tw, "%s\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%.4f\t\n", r.Model, r.Requests, r.Errors, r.Passthrough,
				r.InputTokens, r.OutputTokens, r.CacheReadTokens, r.CacheCreationTokens, r.CostUSD)
			total.Requests += r.Requests
			total.Errors += r.Errors
			total.Passthrough += r.Passthrough
			total.InputTokens += r.InputTokens
			total.OutputTokens += r.OutputTokens
			total.CacheReadTokens += r.CacheReadTokens
			total.CacheCreationTokens += r.CacheCreationTokens
			total.CostUSD += r.CostUSD
		}
		fmt.Fprintf(tw, "TOTAL\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%.4f\t\n", total.Requests, total.Errors, total.Passthrough,
			total.InputTokens, total.OutputTokens, total.CacheReadTokens, total.CacheCreationTokens, total.CostUSD)
		return tw.Flush()
	},
}

// parseSince accepts a duration with a day unit ("7d", "36h", "90m") or a
// date / RFC 3339 timestamp; "" means 30 days.
func parseSince(v string, now time.Time) (time.Time, error) {
	if v == "" {
		return now.AddDate(0, 0, -30), nil
	}
	if n := len(v); n > 1 && v[n-1] == 'd' {
		var days int
		if _, err := fmt.Sscanf(v[:n-1], "%d", &days); err == nil && days >= 0 {
			return now.AddDate(0, 0, -days), nil
		}
	}
	if d, err := time.ParseDuration(v); err == nil {
		return now.Add(-d), nil
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02"} {
		if t, err := time.ParseInLocation(layout, v, time.Local); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("invalid --since %q: use a duration (7d, 36h) or a date (2026-12-01)", v)
}

func init() {
	llmProxyCmd.AddCommand(llmProxyUsageCmd)
	llmProxyUsageCmd.Flags().String("since", "30d", "Window start: duration (7d, 36h) or date (2026-12-01)")
	llmProxyUsageCmd.Flags().Bool("json", false, "Print the summary as JSON")
}
