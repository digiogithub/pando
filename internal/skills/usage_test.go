package skills

import (
	"context"
	"testing"
	"time"

	"github.com/digiogithub/pando/internal/db"
)

type fakeStore struct{ rows map[string]int }

func (f *fakeStore) InsertSkillActivation(_ context.Context, a db.InsertSkillActivationParams) error {
	f.rows[a.SessionID+"|"+a.SkillName+"|"+a.Source]++
	return nil
}

func TestDBRecorderSkipsEmptyAndNil(t *testing.T) {
	store := &fakeStore{rows: map[string]int{}}
	r := NewDBRecorder(store)
	r.RecordActivation(context.Background(), "", "demo", SourceTool)
	r.RecordActivation(context.Background(), "s", "", SourceTool)
	r.RecordActivation(context.Background(), "s", "demo", "")
	if len(store.rows) != 1 || store.rows["s|demo|auto"] != 1 {
		t.Fatalf("rows = %v", store.rows)
	}
	if NewDBRecorder(nil) != nil {
		t.Fatal("nil store must yield a nil recorder")
	}
	RecordActivation(context.Background(), nil, "s", "demo", SourceAuto) // must not panic
}

func TestBuildUsageRows(t *testing.T) {
	now := time.Unix(10_000_000, 0)
	stats := []db.SkillStat{
		{SkillName: "fresh", Sessions: 3, EvalCount: 2, RewardTotal: 1.0, LastUsedAt: now.Add(-time.Hour).Unix()},
		{SkillName: "old", Sessions: 1, LastUsedAt: now.Add(-40 * 24 * time.Hour).Unix()},
		{SkillName: "removed", Sessions: 1, LastUsedAt: now.Unix()},
	}
	rows := BuildUsageRows([]string{"fresh", "old", "never"}, stats, now)
	by := map[string]UsageRow{}
	for _, r := range rows {
		by[r.Name] = r
	}
	if len(rows) != 4 || rows[0].Name != "fresh" {
		t.Fatalf("rows = %+v", rows)
	}
	if by["fresh"].Stale || by["fresh"].SuccessRate != 0.5 {
		t.Fatalf("fresh = %+v", by["fresh"])
	}
	if !by["old"].Stale || by["old"].NeverUsed {
		t.Fatalf("old = %+v", by["old"])
	}
	if !by["never"].NeverUsed || !by["never"].Stale {
		t.Fatalf("never = %+v", by["never"])
	}
}

func TestManagerExistsAndModelInvocable(t *testing.T) {
	root := t.TempDir()
	p := writeSkillFixture(t, root, "alpha", "A.", nil)
	m := NewSkillManager(2)
	if err := m.LoadAll([]string{p}); err != nil {
		t.Fatal(err)
	}
	if !m.Exists("alpha") || m.Exists("nope") || !m.ModelInvocable("alpha") {
		t.Fatal("Exists/ModelInvocable wrong")
	}
	if names := m.ModelInvocableNames(); len(names) != 1 || names[0] != "alpha" {
		t.Fatalf("names = %v", names)
	}
}
