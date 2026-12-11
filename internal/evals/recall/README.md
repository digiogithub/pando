# Live recall eval for context strategies

Measures what each `contextStrategy` (`compact`, `recall`, `hybrid`) costs in
recall after automatic compaction, on live models. Everything is behind the
`recalleval` build tag, so `go test ./...` never runs it (it spends real model
calls).

## What it does

One session per cell (strategy x model), real app wiring (`app.New`, real
provider, real tools, real `session_history` and compaction code):

1. Setup turns plant facts: user constraints (codename, forbidden file, port,
   on-call name), tool-only facts (a runbook token, a config value, the output
   of `sh scripts/buildinfo.sh`) and a mid-session decision.
2. Filler turns read large shard files until at least two compaction
   boundaries exist (the agent window is shrunk with
   `contextWindowOverride` + `autoCompactThreshold` instead of generating 100k
   tokens), plus one more filler turn.
3. One recall turn asks 10 questions about the compacted region and demands a
   JSON object. Grading is a case-insensitive substring match of the exact
   expected value(s).

Recorded per cell: recall, compactions (distinct `SummaryMessageID` values),
`session_history` calls, tool calls, per-turn timing and session token
counters, the last boundary text.

## Isolation

Each cell runs in its own process with a temporary `HOME`/`XDG_*`, a fixture
repo generated under the temp dir, `data.directory` pointing into the temp
dir (own `pando.db`) and a project-local `.pando.json` written in the temp
project. The only read of the user's setup is a copy of
`~/.config/pando/auth/github-copilot.json` into the temp config dir. Nothing is
written to `~/.config/pando`, `~/.pando` or the repo.

## Run

```bash
export PATH=/home/sevir/.g/go/bin:$PATH
RECALL_OUT_DIR=/tmp/recall-eval \
go test -tags recalleval ./internal/evals/recall -run TestRecall -v -timeout 90m
```

Environment knobs: `RECALL_MODELS` (default `copilot.gpt-6-luna,copilot.claude-sonnet-5.5`),
`RECALL_STRATEGIES` (default `compact,recall,hybrid`), `RECALL_REPS` (default 1),
`RECALL_WINDOW` (default 64000), `RECALL_THRESHOLD` (default 0.6),
`RECALL_OUT_DIR`. A single cell: `RECALL_STRATEGY=recall RECALL_MODEL=... RECALL_OUT=cell.json
go test -tags recalleval ./internal/evals/recall -run '^TestRecallCell$' -v`.

Output: `results.json`, `scorecard.md`, and per-cell `cell_*.json` / `cell_*.log`.
Requires a saved Copilot login (`pando auth copilot login`).

## Caveats

- `session_history` is always advertised, so every strategy can recover details
  from storage; the matrix measures summary quality plus recovery behaviour, not
  summary alone. There is no config switch to hide the tool.
- Models retry on 429/5xx with backoff; a small run is ~20 user turns per cell.
