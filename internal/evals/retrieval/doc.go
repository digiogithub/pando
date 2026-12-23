// Package retrieval holds the offline retrieval eval for session_history: a
// deterministic corpus of synthetic long sessions with planted facts and a
// table of queries (exact, keyword, paraphrase, Spanish/English cross-language,
// tool-only, deep tool output, beyond the index cap, latest value). The test
// scores recall@k and MRR of the lexical searcher without any model call and
// fails when a change drops below the recorded baseline. It is the gate for
// any future semantic or hybrid ranking.
package retrieval
