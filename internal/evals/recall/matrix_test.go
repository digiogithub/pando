//go:build recalleval

package recall

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// TestRecall runs the strategy x model matrix, one child process per cell, and
// writes results.json and scorecard.md under RECALL_OUT_DIR.
//
//	RECALL_MODELS   comma list of Copilot model ids (default: see defaultModels)
//	RECALL_STRATEGIES comma list (default compact,recall,hybrid)
//	RECALL_REPS     repetitions per cell (default 1)
//	RECALL_OUT_DIR  output dir
func TestRecall(t *testing.T) {
	modelsList := splitEnv("RECALL_MODELS", defaultModels)
	strategies := splitEnv("RECALL_STRATEGIES", "compact,recall,hybrid")
	reps := 1
	fmt.Sscanf(os.Getenv("RECALL_REPS"), "%d", &reps)
	outDir := os.Getenv("RECALL_OUT_DIR")
	if outDir == "" {
		outDir = filepath.Join(os.TempDir(), "recall-eval")
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var all []CellResult
	for rep := 1; rep <= reps; rep++ {
		for _, m := range modelsList {
			for _, s := range strategies {
				name := fmt.Sprintf("%s_%s_r%d", s, strings.ReplaceAll(m, ".", "-"), rep)
				out := filepath.Join(outDir, "cell_"+name+".json")
				cmd := exec.Command(exe, "-test.run", "^TestRecallCell$", "-test.v", "-test.timeout", "40m")
				cmd.Env = append(os.Environ(), "RECALL_STRATEGY="+s, "RECALL_MODEL="+m, "RECALL_OUT="+out, fmt.Sprintf("RECALL_REP=%d", rep))
				var buf bytes.Buffer
				cmd.Stdout, cmd.Stderr = &buf, &buf
				t.Logf("running cell %s", name)
				runErr := cmd.Run()
				_ = os.WriteFile(filepath.Join(outDir, "cell_"+name+".log"), buf.Bytes(), 0o644)
				var r CellResult
				if b, err := os.ReadFile(out); err == nil {
					_ = json.Unmarshal(b, &r)
				} else {
					r = CellResult{Strategy: s, Model: m, Rep: rep, Error: "no result file"}
				}
				if runErr != nil && r.Error == "" {
					r.Error = runErr.Error()
				}
				t.Logf("cell %s: %d/%d compactions=%d sh=%d valid=%v err=%q", name, r.Correct, r.Total, r.Compactions, r.SessionHistory, r.Valid, r.Error)
				all = append(all, r)
			}
		}
	}
	b, _ := json.MarshalIndent(all, "", "  ")
	_ = os.WriteFile(filepath.Join(outDir, "results.json"), b, 0o644)
	_ = os.WriteFile(filepath.Join(outDir, "scorecard.md"), []byte(scorecard(all)), 0o644)
}

const defaultModels = "copilot.gpt-6-luna,copilot.claude-sonnet-5.5"

func splitEnv(k, def string) []string {
	v := os.Getenv(k)
	if v == "" {
		v = def
	}
	var out []string
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func scorecard(all []CellResult) string {
	var b strings.Builder
	b.WriteString("# Context strategy recall scorecard\n\n")
	b.WriteString("| model | strategy | rep | recall | user | tool | decision | compactions | session_history calls (recall turn) | filler turns | wall s | valid |\n|---|---|---|---|---|---|---|---|---|---|---|---|\n")
	for _, r := range all {
		kinds := map[string][2]int{}
		for _, g := range r.Graded {
			k := kinds[g.Kind]
			k[1]++
			if g.Pass {
				k[0]++
			}
			kinds[g.Kind] = k
		}
		kf := func(n string) string { return fmt.Sprintf("%d/%d", kinds[n][0], kinds[n][1]) }
		pct := 0.0
		if r.Total > 0 {
			pct = 100 * float64(r.Correct) / float64(r.Total)
		}
		fmt.Fprintf(&b, "| %s | %s | %d | %d/%d (%.0f%%) | %s | %s | %s | %d | %d (%d) | %d | %.0f | %v |\n",
			r.Model, r.Strategy, r.Rep, r.Correct, r.Total, pct, kf("user"), kf("tool"), kf("decision"), r.Compactions, r.SessionHistory, r.SHCallsInRecall, r.FillerTurns, r.WallSeconds, r.Valid)
	}
	b.WriteString("\n## Failures\n\n")
	sort.SliceStable(all, func(i, j int) bool { return all[i].Model+all[i].Strategy < all[j].Model+all[j].Strategy })
	for _, r := range all {
		for _, g := range r.Graded {
			if !g.Pass {
				fmt.Fprintf(&b, "- %s / %s r%d %s: expected %v, got %q\n", r.Model, r.Strategy, r.Rep, g.ID, g.Expected, g.Answer)
			}
		}
		if r.Error != "" {
			fmt.Fprintf(&b, "- %s / %s r%d ERROR: %s\n", r.Model, r.Strategy, r.Rep, r.Error)
		}
	}
	return b.String()
}
