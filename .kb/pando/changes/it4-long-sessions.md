---
created_at: 2026-12-23T20:24:12.3185154Z
updated_at: 2026-12-23T20:24:12.3185154Z
tags:
    - pando
    - change
    - context
    - session-search
    - compaction
---
# It4: long sessions (2026-12-23)

Plan: [[pando/plans/tools-harness-review-iterations-2026-12.md]]. Previous: [[pando/changes/it3-tool-surface-performance.md]]. Details: [[pando/features/durable-tool-output-store.md]], [[pando/features/session-history-v2-outline-paging-eval.md]], [[pando/features/context-budget-tool-result-clearing.md]].

Commits: durable tool_output_store (migration 20261223000001, gzip, 64 MB/session, 512 MB global, trigger on session delete; cache_read falls back); session_history outline/offset/auto-widen/region/tool_name + internal/evals/retrieval offline scorecard; contextBudgetTokens (default 200000) + client-side toolResultClearing (60%->40% batches, placeholders with recovery ids).

## Answer to the owner's long-session question (evidence)
Retrieval eval (lexical FTS5, auto-widen, R@5/MRR): exact/keyword/tool-only 1.00; paraphrase 0.67/0.46; Spanish query on English fact 0.00; latest value R@1 0; overall 0.79/0.69. => Semantic/hybrid search IS justified for cross-language (es/en) and paraphrase queries and needs recency-aware ranking. Next step (future iteration): message-aligned embeddings for the current session + RRF with FTS5 + recency tie-break, gated by this eval.

Verified: go build ./..., go test ./... all ok.
Follow-ups: recovery footer in context_strategy.go should mention outline/offset; web/native settings UI for the two new knobs; cleared ids in memory only.
