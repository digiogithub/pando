# Recall eval scorecard 2026-12-11

Models: `copilot.gpt-6-luna`, `copilot.claude-sonnet-5.5` (GitHub Copilot). Summarizer = same model as coder. Agent window shrunk via `contextWindowOverride` to force compaction.

## Run A: base scenario (10 questions, window 64000, threshold 0.6, 2 compactions, 1 rep)

| model | strategy | rep | recall | user | tool | decision | compactions | session_history calls | tool calls | filler turns | wall s |
|---|---|---|---|---|---|---|---|---|---|---|---|
| copilot.gpt-6-luna | compact | 1 | 10/10 (100%) | 4/4 | 5/5 | 1/1 | 2 | 8 | 23 | 11 | 71 |
| copilot.gpt-6-luna | recall | 1 | 10/10 (100%) | 4/4 | 5/5 | 1/1 | 3 | 11 | 23 | 9 | 54 |
| copilot.gpt-6-luna | hybrid | 1 | 10/10 (100%) | 4/4 | 5/5 | 1/1 | 2 | 7 | 23 | 11 | 79 |
| copilot.claude-sonnet-5.5 | compact | 1 | 10/10 (100%) | 4/4 | 5/5 | 1/1 | 2 | 0 | 10 | 7 | 51 |
| copilot.claude-sonnet-5.5 | recall | 1 | 10/10 (100%) | 4/4 | 5/5 | 1/1 | 4 | 4 | 12 | 5 | 46 |
| copilot.claude-sonnet-5.5 | hybrid | 1 | 10/10 (100%) | 4/4 | 5/5 | 1/1 | 2 | 2 | 12 | 7 | 48 |

## Run B: hard scenario (14 questions, window 64000, threshold 0.5, 3+ compactions, 6+ shards read, 2 reps)

| model | strategy | rep | recall | user | tool | decision | compactions | session_history calls | tool calls | filler turns | wall s |
|---|---|---|---|---|---|---|---|---|---|---|---|
| copilot.gpt-6-luna | compact | 1 | 14/14 (100%) | 4/4 | 9/9 | 1/1 | 3 | 15 | 31 | 12 | 90 |
| copilot.gpt-6-luna | recall | 1 | 14/14 (100%) | 4/4 | 9/9 | 1/1 | 6 | 9 | 22 | 9 | 67 |
| copilot.gpt-6-luna | hybrid | 1 | 14/14 (100%) | 4/4 | 9/9 | 1/1 | 3 | 8 | 23 | 12 | 76 |
| copilot.claude-sonnet-5.5 | compact | 1 | 14/14 (100%) | 4/4 | 9/9 | 1/1 | 4 | 2 | 12 | 7 | 64 |
| copilot.claude-sonnet-5.5 | recall | 1 | 14/14 (100%) | 4/4 | 9/9 | 1/1 | 5 | 7 | 16 | 6 | 52 |
| copilot.claude-sonnet-5.5 | hybrid | 1 | 14/14 (100%) | 4/4 | 9/9 | 1/1 | 4 | 2 | 14 | 6 | 63 |
| copilot.gpt-6-luna | compact | 2 | 14/14 (100%) | 4/4 | 9/9 | 1/1 | 3 | 5 | 21 | 12 | 75 |
| copilot.gpt-6-luna | recall | 2 | 14/14 (100%) | 4/4 | 9/9 | 1/1 | 6 | 5 | 18 | 9 | 75 |
| copilot.gpt-6-luna | hybrid | 2 | 14/14 (100%) | 4/4 | 9/9 | 1/1 | 3 | 16 | 32 | 12 | 68 |
| copilot.claude-sonnet-5.5 | compact | 2 | 14/14 (100%) | 4/4 | 9/9 | 1/1 | 4 | 1 | 11 | 7 | 64 |
| copilot.claude-sonnet-5.5 | recall | 2 | 14/14 (100%) | 4/4 | 9/9 | 1/1 | 5 | 5 | 14 | 6 | 54 |
| copilot.claude-sonnet-5.5 | hybrid | 2 | 14/14 (100%) | 4/4 | 9/9 | 1/1 | 4 | 2 | 12 | 7 | 58 |

## Findings

- Ceiling effect: every valid cell scored 100% in runs A and B (24/24 cells valid). Recall is not discriminating between compact, recall and hybrid at this difficulty. User-stated constraints and the decision survive in every strategy because the checkpoint/summary carries user requests verbatim.
- Tool-only facts were recovered either from the summary (compact/hybrid, e.g. sonnet used 1-2 session_history calls) or via session_history (recall strategy used more calls: sonnet 5-7, luna 5-9). Compact with sonnet needed the least tool use.
- Invalid earlier run (harness bug, fixed): questions about shards that were never read were correctly answered "unknown". The cell now reads at least 6 shards.
- Stress configuration (window 40000, threshold 0.5): the fixed prompt+tools overhead (~14k tokens) is already near the compaction threshold (18.7k), so compaction thrashes. gpt-6-luna/hybrid: 24 compactions and 86 session_history calls inside the single recall turn (213 s), still 14/14. Cause: the model reads a message with `full=true` (19.5 KB result), the next step crosses the threshold, compaction removes it from context, the model searches again. Evidence: `run3/cell_hybrid_copilot-gpt-6-luna_r1.json`. Low-severity hazard for small windows (no minimum-progress guard on auto-compaction when overhead is close to the threshold, and session_history reads can exceed the headroom).
- session_history index audit (sonnet/recall, 3 shards): tool results stored whole (14176 chars) and found by `roles=["tool"]`; default roles (user,assistant) do not find tool-only facts, models must pass `tool` (the "no match" hint helps).
- Observation: `session.PromptTokens/CompletionTokens` after a turn show a large constant (~13-14k) in the completion counter that looks like system prompt/tool overhead rather than generated tokens; auto-compact sums both.
- session_history is always advertised, so no strategy is tested without recovery.
