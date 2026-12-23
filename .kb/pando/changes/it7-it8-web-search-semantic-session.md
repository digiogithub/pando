---
created_at: 2026-12-23T21:47:23.570586454Z
updated_at: 2026-12-23T21:47:23.570586454Z
tags:
    - pando
    - change
    - search
    - session-search
---
# It7/It8: unified web_search + hybrid session search (2026-12-23)

Plan: [[pando/plans/tools-harness-review-iterations-2026-12.md]]. Previous: [[pando/changes/it6-browser-desktop-native-tools.md]]. Details: [[pando/features/unified-web-search-tool.md]], [[pando/features/session-history-hybrid-semantic-search.md]]. Owner approved both 2026-12-23. Release order swapped because web_search finished first: web_search = v1.21.0, hybrid session search = v1.22.0.

- web_search: single tool replacing brave/exa/perplexity_search (backends kept); config.InternalToolsConfig.WebSearchEngines(); answer -> perplexity, links -> brave, exa, perplexity; fallback with note; engine/mode in schema only when useful; aliases for old names and params; ~1080 -> ~280 schema tokens. Open: one-time permission re-approval for web_search; OpenAI native search does not hide web_search.
- hybrid session_history: message_embeddings (migration 20261224000001), incremental chunk embeddings, lazy 3 s wait, background refresh for searched sessions, ranking auto|lexical|hybrid, normalised score sum (vector 0.7) instead of RRF (RRF hurt en->es), whole-query matches on top, 2% recency boost + newer on near ties. Eval nomic-embed-text overall R@1/MRR 0.64/0.692 -> 0.76/0.770; paraphrase 0.33 -> 0.67; latest value 0 -> 1; es->en still 0 (needs multilingual embedder e.g. bge-m3). Risks: constants tuned on 34 queries; linear scan per session; no off switch (active with remembrances).

Verified: go build ./..., vet, go test ./... ok.
