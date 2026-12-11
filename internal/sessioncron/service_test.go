package sessioncron

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeEnv struct {
	mu    sync.Mutex
	now   time.Time
	busy  map[string]bool
	fired []Job
}

func newEnv() *fakeEnv {
	return &fakeEnv{
		now:  time.Date(2026, 12, 11, 10, 7, 13, 0, time.Local),
		busy: map[string]bool{},
	}
}

func (e *fakeEnv) svc() *Service {
	return New(Options{
		Now: func() time.Time { e.mu.Lock(); defer e.mu.Unlock(); return e.now },
		IsBusy: func(id string) bool {
			e.mu.Lock()
			defer e.mu.Unlock()
			return e.busy[id]
		},
		Fire: func(_ context.Context, j Job) error {
			e.mu.Lock()
			defer e.mu.Unlock()
			if e.busy[j.SessionID] {
				return ErrBusy
			}
			e.fired = append(e.fired, j)
			e.busy[j.SessionID] = true // a fired run makes the session busy
			return nil
		},
	})
}

func (e *fakeEnv) advance(d time.Duration) {
	e.mu.Lock()
	e.now = e.now.Add(d)
	e.mu.Unlock()
}

func (e *fakeEnv) setBusy(id string, b bool) {
	e.mu.Lock()
	e.busy[id] = b
	e.mu.Unlock()
}

func (e *fakeEnv) firedCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.fired)
}

func TestRecurringFiresAndReschedulesFromNow(t *testing.T) {
	e := newEnv()
	s := e.svc()
	j, err := s.Create(CreateParams{SessionID: "s1", Cron: "*/5 * * * *", Prompt: "check", Recurring: true})
	if err != nil {
		t.Fatal(err)
	}
	if !j.NextFire.After(e.now) {
		t.Fatalf("next fire %v must be in the future", j.NextFire)
	}
	ctx := context.Background()
	s.Tick(ctx)
	if e.firedCount() != 0 {
		t.Fatal("fired before due")
	}
	e.advance(10 * time.Minute)
	s.Tick(ctx)
	if e.firedCount() != 1 {
		t.Fatalf("fired %d, want 1", e.firedCount())
	}
	got := s.List("s1")
	if len(got) != 1 || !got[0].NextFire.After(e.now) {
		t.Fatalf("recurring job not rescheduled from now: %+v", got)
	}
	if got[0].LastFiredAt.IsZero() {
		t.Fatal("LastFiredAt not set")
	}
}

func TestOneShotDeletedAfterFire(t *testing.T) {
	e := newEnv()
	s := e.svc()
	if _, err := s.Create(CreateParams{SessionID: "s1", At: e.now.Add(2 * time.Minute), Prompt: "once"}); err != nil {
		t.Fatal(err)
	}
	e.advance(3 * time.Minute)
	s.Tick(context.Background())
	if e.firedCount() != 1 || s.Count("s1") != 0 {
		t.Fatalf("fired=%d left=%d", e.firedCount(), s.Count("s1"))
	}
}

func TestIdleGatingNoCatchUpStorm(t *testing.T) {
	e := newEnv()
	s := e.svc()
	if _, err := s.Create(CreateParams{SessionID: "s1", Cron: "* * * * *", Prompt: "tick", Recurring: true}); err != nil {
		t.Fatal(err)
	}
	e.setBusy("s1", true)
	ctx := context.Background()
	for i := 0; i < 30; i++ {
		e.advance(time.Minute)
		s.Tick(ctx)
	}
	if e.firedCount() != 0 {
		t.Fatal("fired while the session was busy")
	}
	e.setBusy("s1", false)
	s.Tick(ctx)
	if e.firedCount() != 1 {
		t.Fatalf("fired %d after idle, want exactly 1 (no catch-up)", e.firedCount())
	}
	if n := s.List("s1")[0].NextFire; !n.After(e.now) {
		t.Fatalf("next fire %v not computed from now %v", n, e.now)
	}
}

func TestSeveralDueFireOnePerIdlePeriodInOrder(t *testing.T) {
	e := newEnv()
	s := e.svc()
	a, _ := s.Create(CreateParams{SessionID: "s1", At: e.now.Add(2 * time.Minute), Prompt: "A"})
	b, _ := s.Create(CreateParams{SessionID: "s1", At: e.now.Add(3 * time.Minute), Prompt: "B"})
	e.advance(10 * time.Minute)
	ctx := context.Background()
	s.Tick(ctx)
	s.Tick(ctx) // session now busy: nothing more
	if e.firedCount() != 1 || e.fired[0].ID != a.ID {
		t.Fatalf("first idle period should fire A, got %+v", e.fired)
	}
	e.setBusy("s1", false)
	s.Tick(ctx)
	if e.firedCount() != 2 || e.fired[1].ID != b.ID {
		t.Fatalf("second idle period should fire B, got %+v", e.fired)
	}
}

func TestSessionsIndependent(t *testing.T) {
	e := newEnv()
	s := e.svc()
	_, _ = s.Create(CreateParams{SessionID: "s1", At: e.now.Add(time.Minute), Prompt: "A"})
	_, _ = s.Create(CreateParams{SessionID: "s2", At: e.now.Add(time.Minute), Prompt: "B"})
	e.setBusy("s1", true)
	e.advance(2 * time.Minute)
	s.Tick(context.Background())
	if e.firedCount() != 1 || e.fired[0].SessionID != "s2" {
		t.Fatalf("only the idle session may fire: %+v", e.fired)
	}
}

func TestRecurringExpiresAfterFinalFire(t *testing.T) {
	e := newEnv()
	s := e.svc()
	_, _ = s.Create(CreateParams{SessionID: "s1", Cron: "0 9 * * *", Prompt: "daily", Recurring: true})
	e.advance(RecurringExpiry + time.Hour)
	s.Tick(context.Background())
	if e.firedCount() != 1 {
		t.Fatalf("expired job must fire one final time, fired %d", e.firedCount())
	}
	if s.Count("s1") != 0 {
		t.Fatal("expired job must be deleted after its final fire")
	}
}

func TestRecurringDroppedAtExpiryWhenNextFireIsLater(t *testing.T) {
	e := newEnv()
	s := e.svc()
	// Created 10:07; fires daily 09:00. After the first fire at day 7 the next
	// occurrence (day 8) lies past the expiry (day 7 10:07).
	j, _ := s.Create(CreateParams{SessionID: "s1", Cron: "0 9 * * *", Prompt: "daily", Recurring: true})
	ctx := context.Background()
	e.advance(j.ExpiresAt.Sub(e.now) + time.Minute) // just past expiry, job was due day 7 09:00
	s.Tick(ctx)
	if e.firedCount() != 1 || s.Count("s1") != 0 {
		t.Fatalf("due-in-window job: fired=%d left=%d", e.firedCount(), s.Count("s1"))
	}

	// A job whose next fire is already beyond the expiry is dropped silently.
	e2 := newEnv()
	s2 := e2.svc()
	j2, _ := s2.Create(CreateParams{SessionID: "s1", Cron: "0 9 * * *", Prompt: "daily", Recurring: true})
	s2.mu.Lock()
	s2.jobs[j2.ID].NextFire = j2.ExpiresAt.Add(20 * time.Hour)
	s2.mu.Unlock()
	e2.advance(j2.ExpiresAt.Sub(e2.now) + time.Minute)
	s2.Tick(ctx)
	if e2.firedCount() != 0 || s2.Count("s1") != 0 {
		t.Fatalf("job past expiry must be dropped unfired: fired=%d left=%d", e2.firedCount(), s2.Count("s1"))
	}
}

func TestCreateValidatesSession(t *testing.T) {
	s := New(Options{
		Fire:          func(context.Context, Job) error { return nil },
		SessionExists: func(id string) bool { return id == "known" },
	})
	if _, err := s.Create(CreateParams{SessionID: "ghost", Cron: "*/5 * * * *", Prompt: "p", Recurring: true}); !errors.Is(err, ErrUnknownSession) {
		t.Fatalf("want ErrUnknownSession, got %v", err)
	}
	if _, err := s.Create(CreateParams{SessionID: "known", Cron: "*/5 * * * *", Prompt: "p", Recurring: true}); err != nil {
		t.Fatal(err)
	}
}

func TestChainDepthAndRootExpiry(t *testing.T) {
	e := newEnv()
	s := e.svc()
	root, err := s.Create(CreateParams{SessionID: "s1", Cron: "*/5 * * * *", Prompt: "p", Recurring: true})
	if err != nil {
		t.Fatal(err)
	}
	if root.ChainDepth != 0 || !root.RootExpiresAt.Equal(root.ExpiresAt) {
		t.Fatalf("root job: %+v", root)
	}
	// A child created by the run inherits depth+1 and cannot outlive the root.
	e.advance(3 * 24 * time.Hour)
	child, err := s.Create(CreateParams{SessionID: "s1", Cron: "*/5 * * * *", Prompt: "p", Recurring: true,
		Chain: &Chain{Depth: root.ChainDepth, RootExpiresAt: root.RootExpiresAt}})
	if err != nil {
		t.Fatal(err)
	}
	if child.ChainDepth != 1 || !child.ExpiresAt.Equal(root.RootExpiresAt) {
		t.Fatalf("child must keep the root expiry (not refresh to +7d): %+v", child)
	}
	// One-shots past the root expiry are refused.
	if _, err := s.Create(CreateParams{SessionID: "s1", At: root.RootExpiresAt.Add(time.Hour), Prompt: "p",
		Chain: &Chain{Depth: 1, RootExpiresAt: root.RootExpiresAt}}); err == nil {
		t.Fatal("one-shot past the chain end must be rejected")
	}
	// Expired chain.
	e.advance(5 * 24 * time.Hour)
	if _, err := s.Create(CreateParams{SessionID: "s1", Cron: "*/5 * * * *", Prompt: "p", Recurring: true,
		Chain: &Chain{Depth: 1, RootExpiresAt: root.RootExpiresAt}}); err == nil {
		t.Fatal("expired chain must be rejected")
	}
}

func TestChainDepthLimit(t *testing.T) {
	e := newEnv()
	s := e.svc()
	exp := e.now.Add(RecurringExpiry)
	if _, err := s.Create(CreateParams{SessionID: "s1", At: e.now.Add(time.Minute), Prompt: "p",
		Chain: &Chain{Depth: MaxChainDepth - 1, RootExpiresAt: exp}}); err != nil {
		t.Fatalf("depth %d must be accepted: %v", MaxChainDepth, err)
	}
	_, err := s.Create(CreateParams{SessionID: "s1", At: e.now.Add(time.Minute), Prompt: "p",
		Chain: &Chain{Depth: MaxChainDepth, RootExpiresAt: exp}})
	if err == nil || !strings.Contains(err.Error(), "in a row") {
		t.Fatalf("depth > %d must be rejected clearly, got %v", MaxChainDepth, err)
	}
}

func TestChainContextRoundTrip(t *testing.T) {
	if ChainFromContext(context.Background()) != nil {
		t.Fatal("plain context must carry no chain")
	}
	c := Chain{Depth: 3, RootExpiresAt: time.Now()}
	got := ChainFromContext(WithChain(context.Background(), c))
	if got == nil || got.Depth != 3 {
		t.Fatalf("%+v", got)
	}
}

func TestOneShotFireFailureRetriedThenDropped(t *testing.T) {
	e := newEnv()
	calls := 0
	var errs []error
	s := New(Options{
		Now:    func() time.Time { return e.now },
		IsBusy: func(string) bool { return false },
		Fire:   func(context.Context, Job) error { calls++; return errors.New("provider down") },
		OnError: func(_ Job, err error) {
			errs = append(errs, err)
		},
	})
	_, _ = s.Create(CreateParams{SessionID: "s1", At: e.now.Add(2 * time.Minute), Prompt: "once"})
	e.advance(3 * time.Minute)
	ctx := context.Background()
	for i := 1; i < MaxFireFailures; i++ {
		s.Tick(ctx)
		if s.Count("s1") != 1 || calls != i {
			t.Fatalf("attempt %d: calls=%d left=%d (must be retried)", i, calls, s.Count("s1"))
		}
	}
	s.Tick(ctx)
	if calls != MaxFireFailures || s.Count("s1") != 0 {
		t.Fatalf("calls=%d left=%d (must be dropped after %d)", calls, s.Count("s1"), MaxFireFailures)
	}
	if last := errs[len(errs)-1]; !strings.Contains(last.Error(), "dropped") {
		t.Fatalf("drop must be logged: %v", last)
	}
}

func TestRecurringFireFailureWaitsForNextPeriod(t *testing.T) {
	e := newEnv()
	calls := 0
	s := New(Options{
		Now:    func() time.Time { return e.now },
		IsBusy: func(string) bool { return false },
		Fire:   func(context.Context, Job) error { calls++; return errors.New("boom") },
	})
	_, _ = s.Create(CreateParams{SessionID: "s1", Cron: "*/5 * * * *", Prompt: "p", Recurring: true})
	e.advance(10 * time.Minute)
	s.Tick(context.Background())
	s.Tick(context.Background())
	if calls != 1 || s.Count("s1") != 1 {
		t.Fatalf("recurring failure must wait for the next period: calls=%d left=%d", calls, s.Count("s1"))
	}
}

func TestSlowFireDoesNotBlockTickerOrOtherSessions(t *testing.T) {
	var mu sync.Mutex
	now := time.Date(2026, 12, 11, 10, 7, 13, 0, time.Local)
	release := make(chan struct{})
	started := make(chan string, 4)
	var fired []string
	s := New(Options{
		Now:    func() time.Time { mu.Lock(); defer mu.Unlock(); return now },
		IsBusy: func(string) bool { return false },
		Fire: func(_ context.Context, j Job) error {
			started <- j.SessionID
			if j.SessionID == "slow" {
				<-release
			}
			mu.Lock()
			fired = append(fired, j.SessionID)
			mu.Unlock()
			return nil
		},
	})
	_, _ = s.Create(CreateParams{SessionID: "slow", Cron: "* * * * *", Prompt: "a", Recurring: true})
	_, _ = s.Create(CreateParams{SessionID: "fast", Cron: "* * * * *", Prompt: "b", Recurring: true})
	mu.Lock()
	now = now.Add(2 * time.Minute)
	mu.Unlock()

	done := make(chan struct{})
	go func() { s.dispatch(context.Background()); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("dispatch blocked on a slow delivery")
	}
	seen := map[string]bool{<-started: true, <-started: true}
	if !seen["slow"] || !seen["fast"] {
		t.Fatalf("both sessions should start: %v", seen)
	}
	// While "slow" is still in flight another dispatch must not double-fire it.
	mu.Lock()
	now = now.Add(2 * time.Minute)
	mu.Unlock()
	s.dispatch(context.Background())
	select {
	case id := <-started:
		if id == "slow" {
			t.Fatal("in-flight session fired twice")
		}
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	s.wg.Wait()
}

func TestLimits(t *testing.T) {
	e := newEnv()
	s := e.svc()
	for i := 0; i < MaxJobsPerSession; i++ {
		if _, err := s.Create(CreateParams{SessionID: "s1", Cron: "*/5 * * * *", Prompt: "p", Recurring: true}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Create(CreateParams{SessionID: "s1", Cron: "*/5 * * * *", Prompt: "p", Recurring: true}); err != ErrSessionLimit {
		t.Fatalf("want ErrSessionLimit, got %v", err)
	}
	for sess := 2; s.Count("") < MaxJobsTotal; sess++ {
		id := string(rune('a' + sess))
		for i := 0; i < MaxJobsPerSession && s.Count("") < MaxJobsTotal; i++ {
			if _, err := s.Create(CreateParams{SessionID: id, Cron: "*/5 * * * *", Prompt: "p", Recurring: true}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := s.Create(CreateParams{SessionID: "zz", Cron: "*/5 * * * *", Prompt: "p", Recurring: true}); err != ErrTotalLimit {
		t.Fatalf("want ErrTotalLimit, got %v", err)
	}
}

func TestValidation(t *testing.T) {
	e := newEnv()
	s := e.svc()
	bad := []CreateParams{
		{SessionID: "s", Cron: "", Prompt: "p"},
		{SessionID: "s", Cron: "* * * *", Prompt: "p"},
		{SessionID: "s", Cron: "@daily", Prompt: "p"},
		{SessionID: "s", Cron: "* * * * * *", Prompt: "p"},
		{SessionID: "s", Cron: "0 0 30 2 *", Prompt: "p"}, // Feb 30 never matches
		{SessionID: "s", Cron: "*/5 * * * *", Prompt: "  "},
		{SessionID: "", Cron: "*/5 * * * *", Prompt: "p"},
		{SessionID: "s", At: e.now.Add(-time.Minute), Prompt: "p"},
	}
	for i, p := range bad {
		if _, err := s.Create(p); err == nil {
			t.Errorf("case %d: expected error for %+v", i, p)
		}
	}
}

func TestJitterDeterministicAndBounded(t *testing.T) {
	if jitterFraction("abc12345") != jitterFraction("abc12345") {
		t.Fatal("jitter not deterministic")
	}
	for _, id := range []string{"00000000", "ffffffff", "deadbeef", "12345678"} {
		d := recurringJitter(id, 24*time.Hour)
		if d < 0 || d > recurringJitterMax {
			t.Fatalf("recurring jitter %v out of range", d)
		}
		d2 := recurringJitter(id, time.Minute)
		if d2 < 0 || d2 > 6*time.Second {
			t.Fatalf("minute-period jitter %v exceeds 10%%", d2)
		}
		at := time.Date(2026, 12, 11, 11, 0, 0, 0, time.Local)
		if early := oneShotEarly(id, at); early < 0 || early >= oneShotEarlyMax {
			t.Fatalf("one-shot early %v out of range", early)
		}
		if oneShotEarly(id, at.Add(7*time.Minute)) != 0 {
			t.Fatal("only :00 and :30 get early jitter")
		}
	}
}

func TestSessionCleanupAndIsolation(t *testing.T) {
	e := newEnv()
	s := e.svc()
	a, _ := s.Create(CreateParams{SessionID: "s1", Cron: "*/5 * * * *", Prompt: "p", Recurring: true})
	_, _ = s.Create(CreateParams{SessionID: "s2", Cron: "*/5 * * * *", Prompt: "p", Recurring: true})
	if s.Delete("s2", a.ID) {
		t.Fatal("deleted another session's job")
	}
	if !s.Delete("s1", a.ID) {
		t.Fatal("owner could not delete")
	}
	if n := s.RemoveSession("s2"); n != 1 || s.Count("") != 0 {
		t.Fatalf("session cleanup removed %d, left %d", n, s.Count(""))
	}
}

func TestDescribe(t *testing.T) {
	cases := map[string]string{
		"*/5 * * * *": "every 5 minutes",
		"7 * * * *":   "hourly at :07",
		"30 9 * * *":  "daily at 09:30",
		"0 */2 * * *": "every 2 hours at :00",
		"0 9 * * 1-5": "cron 0 9 * * 1-5",
	}
	for in, want := range cases {
		if got := Describe(in, time.Time{}, true); got != want {
			t.Errorf("Describe(%q)=%q want %q", in, got, want)
		}
	}
}

func TestStopClears(t *testing.T) {
	e := newEnv()
	s := e.svc()
	_, _ = s.Create(CreateParams{SessionID: "s1", Cron: "*/5 * * * *", Prompt: "p", Recurring: true})
	s.Start(context.Background())
	s.Stop()
	if s.Count("") != 0 {
		t.Fatal("jobs survive Stop")
	}
}
