package retrieval

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/digiogithub/pando/internal/db"
	"github.com/digiogithub/pando/internal/session/history"
	"github.com/pressly/goose/v3"
)

// evalLimit is the number of hits scored per query (recall@10, MRR@10).
const evalLimit = 10

// mode is one way of calling the lexical searcher.
type mode struct {
	name string
	run  func(ctx context.Context, s history.Searcher, session, q string) ([]history.Hit, error)
}

var modes = []mode{
	{"default-roles", func(ctx context.Context, s history.Searcher, session, q string) ([]history.Hit, error) {
		return s.Search(ctx, session, q, history.SearchOptions{Limit: evalLimit})
	}},
	{"auto-widen", func(ctx context.Context, s history.Searcher, session, q string) ([]history.Hit, error) {
		hits, _, err := history.SearchAutoWiden(ctx, s, session, q, history.SearchOptions{Limit: evalLimit})
		return hits, err
	}},
	{"all-roles", func(ctx context.Context, s history.Searcher, session, q string) ([]history.Hit, error) {
		return s.Search(ctx, session, q, history.SearchOptions{Limit: evalLimit, Roles: []string{"user", "assistant", "tool"}})
	}},
}

type score struct {
	n                 int
	at1, at5, at10    int
	reciprocalRankSum float64
}

func (s *score) add(rank int) {
	s.n++
	if rank == 0 {
		return
	}
	if rank <= 1 {
		s.at1++
	}
	if rank <= 5 {
		s.at5++
	}
	if rank <= 10 {
		s.at10++
	}
	s.reciprocalRankSum += 1 / float64(rank)
}

func (s score) r1() float64  { return ratio(s.at1, s.n) }
func (s score) r5() float64  { return ratio(s.at5, s.n) }
func (s score) r10() float64 { return ratio(s.at10, s.n) }
func (s score) mrr() float64 {
	if s.n == 0 {
		return 0
	}
	return s.reciprocalRankSum / float64(s.n)
}

func ratio(a, b int) float64 {
	if b == 0 {
		return 0
	}
	return float64(a) / float64(b)
}

func openCorpusDB(t *testing.T) *sql.DB {
	t.Helper()
	conn, err := sql.Open(db.DriverName, filepath.Join(t.TempDir(), "pando.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	goose.SetBaseFS(db.FS)
	if err := goose.SetDialect("sqlite3"); err != nil {
		t.Fatal(err)
	}
	goose.SetLogger(goose.NopLogger())
	if err := goose.Up(conn, "migrations"); err != nil {
		t.Fatal(err)
	}
	corpus := buildCorpus()
	tx, err := conn.Begin()
	if err != nil {
		t.Fatal(err)
	}
	ts := int64(1_766_000_000)
	for _, s := range []string{sessEN, sessMixed} {
		if _, err := tx.Exec(`INSERT INTO sessions (id, title, created_at, updated_at) VALUES (?, ?, ?, ?)`, s, s, ts, ts); err != nil {
			t.Fatal(err)
		}
		for _, m := range corpus[s] {
			ts++
			if _, err := tx.Exec(`INSERT INTO messages (id, session_id, role, parts, created_at, updated_at) VALUES (?,?,?,?,?,?)`,
				m.id, s, m.role, m.partsJSON(), ts, ts); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return conn
}

func rankOf(hits []history.Hit, relevant []string) int {
	for i, h := range hits {
		for _, id := range relevant {
			if h.MessageID == id {
				return i + 1
			}
		}
	}
	return 0
}

// baseline is the scorecard of the auto-widen mode (what session_history does
// by default) on 2026-12-23. A drop below any value fails the test; when a
// change raises a value, raise the baseline with it.
// Values are floored to 3 decimals.
var baseline = map[string]struct{ r5, mrr float64 }{
	classExact:      {1, 1},
	classKeyword:    {1, 1},
	classParaphrase: {0.666, 0.458},
	classEsToEn:     {0, 0},
	classEnToEs:     {1, 0.812},
	classToolOnly:   {1, 1},
	classDeepTool:   {1, 1},
	classBeyondCap:  {0, 0},
	classLatest:     {1, 0.416},
	"overall":       {0.787, 0.691},
}

func TestOfflineRetrievalScorecard(t *testing.T) {
	conn := openCorpusDB(t)
	s := history.NewSQLiteSearcher(conn)
	ctx := context.Background()

	var corpusMsgs int
	for _, ms := range buildCorpus() {
		corpusMsgs += len(ms)
	}
	qs := queries()
	scores := map[string]map[string]*score{} // mode -> class -> score
	var misses []string
	for _, m := range modes {
		scores[m.name] = map[string]*score{"overall": {}}
		for _, q := range qs {
			hits, err := m.run(ctx, s, q.session, q.text)
			if err != nil {
				t.Fatalf("%s %q: %v", m.name, q.text, err)
			}
			rank := rankOf(hits, q.relevant)
			if scores[m.name][q.class] == nil {
				scores[m.name][q.class] = &score{}
			}
			scores[m.name][q.class].add(rank)
			if q.class != classBeyondCap {
				scores[m.name]["overall"].add(rank)
			}
			if m.name == "auto-widen" && rank != 1 {
				misses = append(misses, fmt.Sprintf("  %-12s rank=%-2d %q", q.class, rank, q.text))
			}
		}
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "Offline session_history retrieval scorecard: %d messages in 2 sessions, %d queries, top %d scored.\n", corpusMsgs, len(qs), evalLimit)
	fmt.Fprintf(&sb, "%-14s %-13s %3s %6s %6s %6s %6s\n", "mode", "class", "n", "R@1", "R@5", "R@10", "MRR")
	for _, m := range modes {
		for _, c := range append(append([]string{}, classOrder...), "overall") {
			sc := scores[m.name][c]
			if sc == nil {
				continue
			}
			fmt.Fprintf(&sb, "%-14s %-13s %3d %6.2f %6.2f %6.2f %6.3f\n", m.name, c, sc.n, sc.r1(), sc.r5(), sc.r10(), sc.mrr())
		}
	}
	sb.WriteString("auto-widen queries not ranked first (overall excludes beyond-cap):\n")
	sb.WriteString(strings.Join(misses, "\n"))
	t.Log("\n" + sb.String())
	if path := os.Getenv("PANDO_RETRIEVAL_SCORECARD"); path != "" {
		if err := os.WriteFile(path, []byte(sb.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Widening never loses a hit compared with the default roles.
	for _, c := range append(append([]string{}, classOrder...), "overall") {
		w, d := scores["auto-widen"][c], scores["default-roles"][c]
		if w.r10() < d.r10() || w.mrr() < d.mrr() {
			t.Errorf("auto-widen below default-roles on %s: R@10 %.2f < %.2f or MRR %.3f < %.3f", c, w.r10(), d.r10(), w.mrr(), d.mrr())
		}
	}
	// Regression gate against the recorded baseline.
	const eps = 1e-9
	for c, b := range baseline {
		got := scores["auto-widen"][c]
		if got == nil {
			t.Errorf("class %s missing from the scorecard", c)
			continue
		}
		if got.r5()+eps < b.r5 || got.mrr()+eps < b.mrr {
			t.Errorf("regression on %s: R@5 %.2f (baseline %.2f), MRR %.3f (baseline %.3f)", c, got.r5(), b.r5, got.mrr(), b.mrr)
		}
		if got.r5() > b.r5+0.001 || got.mrr() > b.mrr+0.001 {
			t.Logf("%s improved over the baseline (R@5 %.2f, MRR %.3f): raise it", c, got.r5(), got.mrr())
		}
	}
}

func TestCorpusIsDeterministic(t *testing.T) {
	a, b := buildCorpus(), buildCorpus()
	for _, s := range []string{sessEN, sessMixed} {
		if len(a[s]) != len(b[s]) {
			t.Fatalf("%s: %d vs %d messages", s, len(a[s]), len(b[s]))
		}
		for i := range a[s] {
			if a[s][i].id != b[s][i].id || a[s][i].partsJSON() != b[s][i].partsJSON() {
				t.Fatalf("%s: message %d differs", s, i)
			}
		}
	}
	// Every relevant id exists in its session.
	ids := map[string]string{}
	for s, ms := range a {
		for _, m := range ms {
			ids[m.id] = s
		}
	}
	for _, q := range queries() {
		for _, id := range q.relevant {
			if ids[id] != q.session {
				t.Fatalf("query %q: %s not in %s", q.text, id, q.session)
			}
		}
	}
}
