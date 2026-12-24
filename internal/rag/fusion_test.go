package rag

import (
	"math"
	"reflect"
	"testing"
)

func fusedKeys(f []FusedKey) []string {
	out := make([]string, len(f))
	for i, k := range f {
		out[i] = k.Key
	}
	return out
}

func TestFuseRRFOrder(t *testing.T) {
	// b is second in list 0 and first in list 1: agreement beats a's single
	// first place. a (1/61) beats d (1/62) beats c (1/63).
	got := FuseRRF([][]string{{"a", "b", "c"}, {"b", "d"}}, 60)
	if want := []string{"b", "a", "d", "c"}; !reflect.DeepEqual(fusedKeys(got), want) {
		t.Fatalf("order = %v, want %v", fusedKeys(got), want)
	}
	if want := 1.0/61 + 1.0/62; math.Abs(got[0].Score-want) > 1e-12 {
		t.Fatalf("b score = %v, want %v", got[0].Score, want)
	}
	if !reflect.DeepEqual(got[0].Lists, []int{0, 1}) || got[0].BestRank != 1 {
		t.Fatalf("b lists/best = %v/%d", got[0].Lists, got[0].BestRank)
	}
}

func TestFuseRRFIgnoresRawScoreScalesAndBreaksTiesDeterministically(t *testing.T) {
	// Equal ranks in different lists tie on score; the earlier list wins.
	got := FuseRRF([][]string{{"x", "z"}, {"y", "w"}}, 0)
	if want := []string{"x", "y", "z", "w"}; !reflect.DeepEqual(fusedKeys(got), want) {
		t.Fatalf("order = %v, want %v", fusedKeys(got), want)
	}
}

func TestFuseRRFCountsDuplicatesOnce(t *testing.T) {
	got := FuseRRF([][]string{{"a", "a", "b"}}, 60)
	if len(got) != 2 || got[0].Key != "a" || got[0].Score != 1.0/61 {
		t.Fatalf("got %+v", got)
	}
	// b keeps its real position (3), not a compacted one.
	if got[1].Score != 1.0/63 {
		t.Fatalf("b score = %v, want %v", got[1].Score, 1.0/63)
	}
}
