package history

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Hybrid ranking constants. They were tuned on the offline retrieval eval
// (internal/evals/retrieval) with nomic-embed-text and the fake embedders on
// 2026-12-23; plain RRF (k = 60) was tried first and lost to lexical on the
// English-query/Spanish-fact class, because filler that both legs rank in the
// middle outscored the lexical top hit that the vector leg did not see.
const (
	// hybridCandidates is how many hits each leg contributes before fusion.
	hybridCandidates = 50
	// vectorWeight scales the normalised vector score (the lexical one has 1).
	vectorWeight = 0.7
	// recencyBoost is the largest relative boost a message gets for being the
	// newest of the session (linear in its position): a gentle pull towards
	// recent messages that only matters between close scores.
	recencyBoost = 0.02
	// nearTie is the relative score gap under which two messages that both
	// match the whole query count as tied; a run of tied hits is ordered
	// newest first (the later message holds the current value).
	nearTie = 0.12
)

// SearchRanked implements RankedSearcher. auto ranks hybrid when a semantic
// index is attached and the session's vectors are ready within the index's
// wait budget; otherwise it ranks lexically and SearchInfo.Note says why.
func (s *SQLiteSearcher) SearchRanked(ctx context.Context, sessionID, query string, opts SearchOptions) ([]Hit, SearchInfo, error) {
	info := SearchInfo{Ranking: RankingLexical}
	if sessionID == "" {
		return nil, info, errors.New("session id is required")
	}
	p, exprs, err := parseSearchOptions(query, opts)
	if err != nil {
		return nil, info, err
	}
	if err := s.Sync(ctx, sessionID); err != nil {
		return nil, info, fmt.Errorf("index session history: %w", err)
	}
	b, err := s.boundary(ctx, sessionID)
	if err != nil {
		return nil, info, err
	}

	var qvec []float32
	sem := s.sem.Load()
	if p.ranking != RankingLexical {
		qvec, info.Note = s.prepareSemantic(ctx, sem, sessionID, query, p.ranking)
	}
	if qvec == nil {
		hits, err := s.lexicalSearch(ctx, sessionID, exprs, p, b, p.limit, false)
		info.LexicalHits = len(hits)
		return hits, info, err
	}

	lex, err := s.lexicalSearch(ctx, sessionID, exprs, p, b, hybridCandidates, true)
	if err != nil {
		return nil, info, err
	}
	info.LexicalHits = len(lex)
	vec, err := sem.search(ctx, sessionID, qvec, vecFilter{roles: p.roles, withTools: p.withTools, region: p.region, b: b, toolName: p.toolName}, hybridCandidates)
	if err != nil {
		return nil, info, fmt.Errorf("semantic search: %w", err)
	}
	info.Ranking = RankingHybrid
	hits, err := s.fuse(ctx, sessionID, lex, vec, b, p.limit)
	return hits, info, err
}

// prepareSemantic returns the query vector when hybrid ranking can run, or
// nil and a note for the model.
func (s *SQLiteSearcher) prepareSemantic(ctx context.Context, sem *SemanticIndex, sessionID, query, ranking string) ([]float32, string) {
	if sem == nil {
		if ranking == RankingHybrid {
			return nil, "hybrid ranking is not available (no embedding model configured); results are lexical"
		}
		return nil, ""
	}
	ready, err := sem.Ensure(ctx, sessionID, 0)
	if err != nil {
		return nil, "semantic index unavailable (" + shortErr(err) + "); results are lexical"
	}
	if !ready {
		done, total := sem.Progress(ctx, sessionID)
		return nil, fmt.Sprintf("semantic index still building for this session (%d of %d messages embedded); results are lexical, repeat the search shortly for hybrid ranking", done, total)
	}
	qvec, err := sem.EmbedQuery(ctx, query)
	if err != nil {
		return nil, "query embedding failed (" + shortErr(err) + "); results are lexical"
	}
	return qvec, ""
}

func shortErr(err error) string {
	msg := strings.Join(strings.Fields(err.Error()), " ")
	if r := []rune(msg); len(r) > 120 {
		msg = string(r[:120]) + "..."
	}
	return msg
}

type fused struct {
	hit      Hit
	score    float64
	seq      int64
	created  int64
	fromLex  bool
	vecChunk vecHit
	hasVec   bool
}

// fuse merges the two legs by score (CombSUM): the bm25 of each lexical hit
// divided by the best bm25, plus vectorWeight times the cosine min-max
// normalised over the vector candidates. Then the recency boost and the
// near-tie rule apply. Vector-only hits get a snippet from their best chunk.
func (s *SQLiteSearcher) fuse(ctx context.Context, sessionID string, lex []Hit, vec []vecHit, b boundary, limit int) ([]Hit, error) {
	byID := map[string]*fused{}
	order := []string{}
	lexMax := 0.0
	for _, h := range lex {
		if h.Score > lexMax {
			lexMax = h.Score
		}
	}
	for _, h := range lex {
		c := 0.0
		if lexMax > 0 {
			c = h.Score / lexMax
		}
		f := &fused{hit: h, score: c, fromLex: true, created: h.CreatedAt.Unix(), seq: h.seq}
		byID[h.MessageID] = f
		order = append(order, h.MessageID)
	}
	var cosMax, cosMin float64
	if len(vec) > 0 {
		cosMax, cosMin = vec[0].score, vec[len(vec)-1].score
	}
	for _, v := range vec {
		f := byID[v.messageID]
		if f == nil {
			f = &fused{created: v.created}
			byID[v.messageID] = f
			order = append(order, v.messageID)
		}
		if cosMax > cosMin {
			f.score += vectorWeight * (v.score - cosMin) / (cosMax - cosMin)
		} else {
			f.score += vectorWeight
		}
		f.vecChunk, f.hasVec = v, true
		f.seq = v.seq
	}
	if len(byID) == 0 {
		return nil, nil
	}
	minSeq, maxSeq := int64(-1), int64(-1)
	if err := s.conn.QueryRowContext(ctx, `SELECT MIN(rowid), MAX(rowid) FROM messages WHERE session_id = ?`, sessionID).Scan(&minSeq, &maxSeq); err != nil {
		return nil, err
	}
	for _, id := range order {
		f := byID[id]
		pos := 0.0
		if maxSeq > minSeq {
			pos = float64(f.seq-minSeq) / float64(maxSeq-minSeq)
		}
		f.score *= 1 + recencyBoost*pos
	}
	list := make([]*fused, 0, len(byID))
	for _, id := range order {
		list = append(list, byID[id])
	}
	// Messages that match the whole query lexically (phrase or all terms) stay
	// ahead of the rest, so hybrid never buries an exact identifier under a
	// nearest neighbour; inside each group the fused score orders.
	sort.SliceStable(list, func(i, j int) bool {
		if si, sj := isStrongFused(list[i]), isStrongFused(list[j]); si != sj {
			return si
		}
		if list[i].score != list[j].score {
			return list[i].score > list[j].score
		}
		return list[i].seq > list[j].seq
	})
	for i := 0; i < len(list); {
		j := i + 1
		// Only messages that each match the whole query (phrase or all terms)
		// can tie: they talk about the same thing, so the newer one is the
		// current value. Partial matches keep their fused order.
		for isStrongFused(list[i]) && j < len(list) && isStrongFused(list[j]) && list[j].score >= list[i].score*(1-nearTie) {
			j++
		}
		run := list[i:j]
		sort.SliceStable(run, func(a, b int) bool { return run[a].seq > run[b].seq })
		i = j
	}
	if len(list) > limit {
		list = list[:limit]
	}
	out := make([]Hit, 0, len(list))
	for _, f := range list {
		h := f.hit
		if !f.fromLex {
			var err error
			h, err = s.vectorHit(ctx, sessionID, f.vecChunk, b)
			if err != nil {
				return nil, err
			}
		}
		if f.hasVec && f.vecChunk.offset > 0 {
			h.Offset = f.vecChunk.offset
		}
		h.Score = f.score
		out = append(out, h)
	}
	return out, nil
}

// vectorHit builds a Hit for a message found only by the vector leg, with the
// best chunk as snippet.
func (s *SQLiteSearcher) vectorHit(ctx context.Context, sessionID string, v vecHit, b boundary) (Hit, error) {
	var parts string
	if err := s.conn.QueryRowContext(ctx, `SELECT parts FROM messages WHERE id = ? AND session_id = ?`, v.messageID, sessionID).Scan(&parts); err != nil {
		return Hit{}, err
	}
	full := []rune(renderParts(parts).full)
	start, end := v.offset, v.offset+v.length
	if start > len(full) {
		start = len(full)
	}
	if end > len(full) {
		end = len(full)
	}
	snip := strings.Join(strings.Fields(string(full[start:end])), " ")
	snip, cut := capRunes(snip, maxSnippetChars)
	if cut {
		snip += "..."
	}
	var tools []string
	seen := map[string]bool{}
	for _, seg := range renderSegments(parts) {
		if seg.tool != "" && !seen[seg.tool] {
			seen[seg.tool] = true
			tools = append(tools, seg.tool)
		}
	}
	return Hit{
		MessageID:      v.messageID,
		Role:           v.role,
		CreatedAt:      time.Unix(v.created, 0).UTC(),
		Snippet:        snip,
		BeforeBoundary: b.before(v.created, v.seq),
		Tools:          tools,
	}, nil
}

func isStrongFused(f *fused) bool { return f.fromLex && f.hit.strong }

