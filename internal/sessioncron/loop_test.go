package sessioncron

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestParseLoop(t *testing.T) {
	c, err := ParseLoop("5m check the build")
	if err != nil || c.Action != LoopStart || c.Interval != 5*time.Minute || c.Prompt != "check the build" {
		t.Fatalf("%+v %v", c, err)
	}
	c, _ = ParseLoop("check the build")
	if c.Interval != DefaultLoopInterval || c.Prompt != "check the build" {
		t.Fatalf("default interval: %+v", c)
	}
	c, _ = ParseLoop("2H summarize")
	if c.Interval != 2*time.Hour {
		t.Fatalf("%+v", c)
	}
	if c, _ := ParseLoop("stop abc"); c.Action != LoopStop || c.ID != "abc" {
		t.Fatalf("%+v", c)
	}
	if c, _ := ParseLoop("list"); c.Action != LoopList {
		t.Fatalf("%+v", c)
	}
	for _, bad := range []string{"", "5m", "0m go"} {
		if _, err := ParseLoop(bad); err == nil {
			t.Errorf("expected error for %q", bad)
		}
	}
}

func TestIntervalToCron(t *testing.T) {
	cases := []struct {
		in   time.Duration
		expr string
		eff  time.Duration
	}{
		{30 * time.Second, "* * * * *", time.Minute},
		{90 * time.Second, "*/2 * * * *", 2 * time.Minute},
		{5 * time.Minute, "*/5 * * * *", 5 * time.Minute},
		{time.Hour, "0 * * * *", time.Hour},
		{2 * time.Hour, "0 */2 * * *", 2 * time.Hour},
		{24 * time.Hour, "0 0 * * *", 24 * time.Hour},
		{7 * time.Minute, "*/6 * * * *", 6 * time.Minute},   // */7 would restart each hour
		{8 * time.Minute, "*/10 * * * *", 10 * time.Minute}, // nearest divisor of 60
		{45 * time.Minute, "0 * * * *", time.Hour},          // tie goes to the longer period; never 45
		{90 * time.Minute, "0 */2 * * *", 2 * time.Hour},    // tie goes to the longer period
		{5 * time.Hour, "0 */6 * * *", 6 * time.Hour},       // */5 hours restarts each day
		{7 * time.Hour, "0 */8 * * *", 8 * time.Hour},
		{3 * 24 * time.Hour, "0 0 * * *", 24 * time.Hour},
	}
	for _, c := range cases {
		expr, eff := IntervalToCron(c.in)
		if expr != c.expr || eff != c.eff {
			t.Errorf("%v -> %q %v, want %q %v", c.in, expr, eff, c.expr, c.eff)
		}
		if _, err := parseCron(expr); err != nil {
			t.Errorf("%q does not parse: %v", expr, err)
		}
	}
}

func TestExecuteLoop(t *testing.T) {
	e := newEnv()
	s := e.svc()
	out, err := s.ExecuteLoop("s1", "5m ping")
	if err != nil || out.RunNow != "ping" || !strings.Contains(out.Message, "every 5m") {
		t.Fatalf("%+v %v", out, err)
	}
	jobs := s.List("s1")
	if len(jobs) != 1 || !jobs[0].Recurring {
		t.Fatalf("%+v", jobs)
	}
	if o, _ := s.ExecuteLoop("s1", "list"); !strings.Contains(o.Message, jobs[0].ID) {
		t.Fatalf("list lacks id: %s", o.Message)
	}
	if _, err := s.ExecuteLoop("s2", "stop "+jobs[0].ID); err == nil {
		t.Fatal("stopped another session's job")
	}
	if _, err := s.ExecuteLoop("s1", "stop"); err != nil || s.Count("s1") != 0 {
		t.Fatalf("stop all failed: %v", err)
	}
}

func TestIntervalToCronOnlyExactPeriods(t *testing.T) {
	for d := time.Second; d <= 72*time.Hour; d += 37 * time.Second {
		expr, eff := IntervalToCron(d)
		if eff <= 0 || (eff < time.Hour && time.Hour%eff != 0) || (eff >= time.Hour && (24*time.Hour)%eff != 0) {
			t.Fatalf("%v -> %q %v is not an exact period", d, expr, eff)
		}
	}
}

func TestExecuteLoopReportsAdjustedInterval(t *testing.T) {
	e := newEnv()
	s := e.svc()
	out, err := s.ExecuteLoop("s1", "7m ping")
	if err != nil || !strings.Contains(out.Message, "adjusted to 6m") || !strings.Contains(out.Message, "cron_create") {
		t.Fatalf("%+v %v", out, err)
	}
}

func TestExecuteLoopUnknownSessionFails(t *testing.T) {
	s := New(Options{
		Fire:          func(context.Context, Job) error { return nil },
		SessionExists: func(id string) bool { return id == "known" },
	})
	if _, err := s.ExecuteLoop("ghost", "5m ping"); !errors.Is(err, ErrUnknownSession) {
		t.Fatalf("want ErrUnknownSession, got %v", err)
	}
	if _, err := s.ExecuteLoop("known", "5m ping"); err != nil {
		t.Fatal(err)
	}
}
