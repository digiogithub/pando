package retrieval

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/digiogithub/pando/internal/rag/embeddings"
	"github.com/digiogithub/pando/internal/session/history"
)

// leg is one ranking compared in the hybrid scorecard.
type leg struct {
	name     string
	searcher history.Searcher
	ranking  string
	gated    []string // classes on which it must not fall below lexical
}

// scoreLeg runs every query through session_history's default search path
// (SearchAutoWidenRanked) and scores it per class.
func scoreLeg(t *testing.T, ctx context.Context, l leg) (map[string]*score, []string) {
	t.Helper()
	out := map[string]*score{"overall": {}}
	var misses []string
	for _, q := range queries() {
		hits, info, err := history.SearchAutoWidenRanked(ctx, l.searcher, q.session, q.text,
			history.SearchOptions{Limit: evalLimit, Ranking: l.ranking})
		if err != nil {
			t.Fatalf("%s %q: %v", l.name, q.text, err)
		}
		if l.ranking == history.RankingHybrid && info.Ranking != history.RankingHybrid {
			t.Fatalf("%s %q: ran %s, note %q", l.name, q.text, info.Ranking, info.Note)
		}
		rank := rankOf(hits, q.relevant)
		if out[q.class] == nil {
			out[q.class] = &score{}
		}
		out[q.class].add(rank)
		if q.class != classBeyondCap {
			out["overall"].add(rank)
		}
		if rank != 1 {
			misses = append(misses, fmt.Sprintf("  %-12s rank=%-2d %q", q.class, rank, q.text))
		}
	}
	return out, misses
}

// hybridLeg builds a searcher with a fully embedded semantic index.
func hybridLeg(t *testing.T, ctx context.Context, name, model string, emb history.Embedder) leg {
	t.Helper()
	conn := openCorpusDB(t)
	idx := history.NewSemanticIndex(ctx, conn, emb, history.SemanticConfig{Model: model, EnsureWait: 30 * time.Minute, BuildTimeout: 30 * time.Minute})
	start := time.Now()
	for _, s := range []string{sessEN, sessMixed} {
		st, err := idx.Sync(ctx, s)
		if err != nil {
			t.Fatalf("%s: embed %s: %v", name, s, err)
		}
		t.Logf("%s: %s embedded %d chunks of %d messages", name, s, st.Embedded, st.Messages)
	}
	t.Logf("%s: index built in %s", name, time.Since(start).Round(time.Millisecond))
	return leg{name: name, searcher: history.NewSQLiteSearcher(conn).SetSemantic(idx), ranking: history.RankingHybrid}
}

func formatScorecard(title string, legs []string, scores map[string]map[string]*score) string {
	var sb strings.Builder
	sb.WriteString(title + "\n")
	fmt.Fprintf(&sb, "%-22s %-13s %3s %6s %6s %6s %6s\n", "leg", "class", "n", "R@1", "R@5", "R@10", "MRR")
	for _, l := range legs {
		for _, c := range append(append([]string{}, classOrder...), "overall") {
			sc := scores[l][c]
			if sc == nil {
				continue
			}
			fmt.Fprintf(&sb, "%-22s %-13s %3d %6.2f %6.2f %6.2f %6.3f\n", l, c, sc.n, sc.r1(), sc.r5(), sc.r10(), sc.mrr())
		}
	}
	return sb.String()
}

// gateNoRegression fails when hybrid drops below lexical on any of classes.
func gateNoRegression(t *testing.T, name string, lex, hyb map[string]*score, classes []string) {
	t.Helper()
	const eps = 1e-9
	for _, c := range classes {
		l, h := lex[c], hyb[c]
		if l == nil || h == nil {
			continue
		}
		if h.r1()+eps < l.r1() || h.r5()+eps < l.r5() || h.r10()+eps < l.r10() || h.mrr()+eps < l.mrr() {
			t.Errorf("%s regresses %s vs lexical: R@1 %.2f/%.2f R@5 %.2f/%.2f R@10 %.2f/%.2f MRR %.3f/%.3f",
				name, c, h.r1(), l.r1(), h.r5(), l.r5(), h.r10(), l.r10(), h.mrr(), l.mrr())
		}
	}
}

// hybridBaseline is the fake-concept hybrid scorecard on 2026-12-23 (floored
// to 3 decimals). It guards the fusion and the recency tie-break, not model
// quality.
var hybridBaseline = map[string]struct{ r1, mrr float64 }{
	classParaphrase: {0.666, 0.666},
	classEsToEn:     {0.4, 0.44},
	classLatest:     {0.5, 0.75},
	"overall":       {0.787, 0.824},
}

// TestHybridRetrievalScorecard is the gate for hybrid ranking in CI: with
// deterministic fake embedders (no model) hybrid must not fall below lexical
// on any class. Set PANDO_RETRIEVAL_EMBEDDER=provider:model[@baseURL] (for
// example ollama:nomic-embed-text) to add a leg with a real embedding model;
// its scorecard is logged and gated the same way.
func TestHybridRetrievalScorecard(t *testing.T) {
	ctx := context.Background()
	lexConn := openCorpusDB(t)
	scores := map[string]map[string]*score{}
	var names []string
	lexScores, _ := scoreLeg(t, ctx, leg{name: "lexical", searcher: history.NewSQLiteSearcher(lexConn), ranking: history.RankingLexical})
	scores["lexical"] = lexScores
	names = append(names, "lexical")

	all := append(append([]string{}, classOrder...), "overall")
	// fake-hash has no semantic knowledge: a second, IDF-less lexical signal.
	// It may cost the classes where only weak lexical matches exist, but never
	// the ones lexical search gets right through a whole-query match.
	hash := hybridLeg(t, ctx, "hybrid fake-hash", "fake-hash", fakeEmbedder{})
	hash.gated = []string{classExact, classKeyword, classToolOnly, classDeepTool, classLatest}
	concept := hybridLeg(t, ctx, "hybrid fake-concept", "fake-concept", fakeEmbedder{lexicon: true})
	concept.gated = all
	legs := []leg{hash, concept}
	if spec := strings.TrimSpace(os.Getenv("PANDO_RETRIEVAL_EMBEDDER")); spec != "" {
		emb, model, err := embedderFromSpec(spec)
		if err != nil {
			t.Fatal(err)
		}
		real := hybridLeg(t, ctx, "hybrid "+model, spec, emb)
		real.gated = all
		legs = append(legs, real)
	}
	var misses []string
	for _, l := range legs {
		sc, m := scoreLeg(t, ctx, l)
		scores[l.name] = sc
		names = append(names, l.name)
		misses = append(misses, l.name+":")
		misses = append(misses, m...)
		gateNoRegression(t, l.name, lexScores, sc, l.gated)
	}
	card := formatScorecard(fmt.Sprintf("Hybrid session_history scorecard: %d queries, top %d scored, default search path (auto-widen).", len(queries()), evalLimit), names, scores)
	card += "queries not ranked first:\n" + strings.Join(misses, "\n") + "\n"
	t.Log("\n" + card)
	if path := os.Getenv("PANDO_RETRIEVAL_SCORECARD"); path != "" {
		if err := os.WriteFile(path+".hybrid", []byte(card), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	conceptScores := scores["hybrid fake-concept"]
	for c, b := range hybridBaseline {
		if got := conceptScores[c]; got.r1()+1e-9 < b.r1 || got.mrr()+1e-9 < b.mrr {
			t.Errorf("fake-concept %s below baseline: R@1 %.2f (%.2f), MRR %.3f (%.3f)", c, got.r1(), b.r1, got.mrr(), b.mrr)
		}
	}
}

// embedderFromSpec parses provider:model[@baseURL]. API keys come from
// PANDO_RETRIEVAL_EMBEDDER_KEY.
func embedderFromSpec(spec string) (history.Embedder, string, error) {
	provider, rest, ok := strings.Cut(spec, ":")
	if !ok || rest == "" {
		return nil, "", fmt.Errorf("PANDO_RETRIEVAL_EMBEDDER must be provider:model[@baseURL], got %q", spec)
	}
	model, baseURL, _ := strings.Cut(rest, "@")
	e, err := embeddings.NewEmbedder(provider, model, os.Getenv("PANDO_RETRIEVAL_EMBEDDER_KEY"), baseURL)
	if err != nil {
		return nil, "", err
	}
	return e, model, nil
}
