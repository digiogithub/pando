package rag

import "sort"

// RRFK is the usual reciprocal rank fusion constant. It damps the weight of
// the top ranks so one retriever's first hit cannot dominate the fused list.
const RRFK = 60

// FusedKey is one entry of a reciprocal rank fusion result.
type FusedKey struct {
	Key   string
	Score float64
	// Lists holds the indexes of the input lists the key appeared in, in
	// input order.
	Lists []int
	// BestRank is the best (lowest, 1-based) rank the key had in any list.
	BestRank int
}

// FuseRRF merges ranked lists of keys with reciprocal rank fusion: a key
// scores the sum of 1/(k+rank) over the lists it appears in (rank is 1-based,
// the position in its list). Retrievers score on different scales (cosine,
// BM25, RRF of their own legs), so only ranks are compared, never raw scores.
//
// A key repeated inside one list counts once, at its first position. Ties are
// broken by best rank, then by the first list the key appeared in, then by
// key, so the output is deterministic. k <= 0 uses RRFK.
func FuseRRF(lists [][]string, k int) []FusedKey {
	if k <= 0 {
		k = RRFK
	}
	byKey := make(map[string]*FusedKey)
	order := make([]*FusedKey, 0)
	for li, list := range lists {
		seen := make(map[string]bool, len(list))
		for pos, key := range list {
			if seen[key] {
				continue
			}
			seen[key] = true
			rank := pos + 1
			f, ok := byKey[key]
			if !ok {
				f = &FusedKey{Key: key, BestRank: rank}
				byKey[key] = f
				order = append(order, f)
			}
			f.Score += 1.0 / float64(k+rank)
			f.Lists = append(f.Lists, li)
			if rank < f.BestRank {
				f.BestRank = rank
			}
		}
	}
	sort.SliceStable(order, func(i, j int) bool {
		a, b := order[i], order[j]
		if a.Score != b.Score {
			return a.Score > b.Score
		}
		if a.BestRank != b.BestRank {
			return a.BestRank < b.BestRank
		}
		if a.Lists[0] != b.Lists[0] {
			return a.Lists[0] < b.Lists[0]
		}
		return a.Key < b.Key
	})
	out := make([]FusedKey, len(order))
	for i, f := range order {
		out[i] = *f
	}
	return out
}
