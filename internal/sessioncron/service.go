// Package sessioncron schedules prompts inside a running Pando process, bound to
// one chat session. It is the in-process counterpart of the durable CronJobs
// feature: jobs live in memory only, belong to a session, and fire into it only
// while the session is idle. When Pando exits, or the session is deleted, the
// jobs are gone.
package sessioncron

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

// Limits and timings.
const (
	MaxJobsPerSession = 20
	MaxJobsTotal      = 100
	// RecurringExpiry is how long a recurring job lives. It fires one last time
	// on the first fire after this age and is then deleted.
	RecurringExpiry = 7 * 24 * time.Hour
	// TickInterval is how often due jobs are looked for.
	TickInterval = time.Second
	// MaxPromptChars bounds the stored prompt.
	MaxPromptChars = 8000
)

// MaxFireFailures is how many times a one-shot job whose delivery failed is
// retried (on later ticks) before it is dropped.
const MaxFireFailures = 3

// Errors returned by Create.
var (
	ErrUnknownSession = errors.New("unknown session")
	ErrSessionLimit   = fmt.Errorf("a session can hold at most %d scheduled jobs; delete one first", MaxJobsPerSession)
	ErrTotalLimit     = fmt.Errorf("Pando already holds %d scheduled jobs in total; delete one first", MaxJobsTotal)
)

// ErrBusy is returned by a FireFunc when the session turned out not to be idle.
// The job stays due and is retried on a later tick.
var ErrBusy = errors.New("sessioncron: session is busy")

// Job is one scheduled prompt.
type Job struct {
	ID        string `json:"id"`
	SessionID string `json:"sessionId"`
	// Cron is the 5-field expression (local time zone). For a one-shot created
	// from an absolute time it is empty and At holds the target.
	Cron      string `json:"cron,omitempty"`
	Prompt    string `json:"prompt"`
	Recurring bool   `json:"recurring"`
	// Reason is an optional note for schedule_wakeup.
	Reason string `json:"reason,omitempty"`
	// At is the one-shot target time (zero for recurring jobs).
	At          time.Time `json:"at,omitempty"`
	CreatedAt   time.Time `json:"createdAt"`
	LastFiredAt time.Time `json:"lastFiredAt,omitempty"`
	// NextFire is when the job becomes due, jitter included.
	NextFire time.Time `json:"nextFire"`
	// Schedule is the human-readable schedule.
	Schedule string `json:"schedule"`
	// ExpiresAt is when a recurring job stops (zero for one-shots).
	ExpiresAt time.Time `json:"expiresAt,omitempty"`
	// ChainDepth is 0 for a job created in a user turn and parent+1 for a job
	// created by a scheduled run.
	ChainDepth int `json:"chainDepth,omitempty"`
	// RootExpiresAt is when the chain this job belongs to ends: descendants
	// never outlive it.
	RootExpiresAt time.Time `json:"rootExpiresAt,omitempty"`
	// failures counts failed deliveries of a one-shot job.
	failures int
}

// FireFunc delivers a due job into its session. It is only called while IsBusy
// reported false and must return quickly (start the run, do not wait for it).
// Returning ErrBusy keeps the job due; any other error is logged and the job is
// rescheduled (recurring) or dropped (one-shot).
type FireFunc func(ctx context.Context, job Job) error

// Options configure a Service.
type Options struct {
	// Now is the clock; time.Now by default.
	Now func() time.Time
	// IsBusy reports whether the session has a run in progress. Required.
	IsBusy func(sessionID string) bool
	// Fire delivers a due job. Required.
	Fire FireFunc
	// OnError receives delivery failures (logging); optional.
	OnError func(job Job, err error)
	// SessionExists validates the session of a new job; optional (nil accepts any).
	SessionExists func(sessionID string) bool
}

// CreateParams describes a job to create.
type CreateParams struct {
	SessionID string
	// Cron is a 5-field expression in the local time zone. Required unless At
	// is set.
	Cron string
	// At schedules a one-shot at an absolute time (schedule_wakeup). When set,
	// Recurring is ignored.
	At        time.Time
	Prompt    string
	Recurring bool
	Reason    string
	// Chain is set when the job is created by a scheduled run (see
	// ChainFromContext); nil for a user turn.
	Chain *Chain
}

// Service holds the jobs and runs the ticker.
type Service struct {
	opts Options

	mu   sync.Mutex
	jobs map[string]*Job // by id
	seq  uint64          // creation order tiebreak
	ord  map[string]uint64

	// inflight holds the sessions with a delivery in progress.
	inflight map[string]bool
	wg       sync.WaitGroup

	cancel context.CancelFunc
	done   chan struct{}
}

// New builds a Service. Call Start to run the ticker (tests call Tick directly).
func New(opts Options) *Service {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &Service{opts: opts, jobs: map[string]*Job{}, ord: map[string]uint64{}, inflight: map[string]bool{}}
}

func newID() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%08x", time.Now().UnixNano()&0xffffffff)
	}
	return hex.EncodeToString(b[:])
}

// checkSession reports ErrUnknownSession when a validator is set and the
// session does not exist.
func (s *Service) checkSession(sessionID string) error {
	if s.opts.SessionExists != nil && !s.opts.SessionExists(sessionID) {
		return fmt.Errorf("%w %q", ErrUnknownSession, sessionID)
	}
	return nil
}

// Create validates and registers a job.
func (s *Service) Create(p CreateParams) (Job, error) {
	p.Prompt = strings.TrimSpace(p.Prompt)
	if strings.TrimSpace(p.SessionID) == "" {
		return Job{}, fmt.Errorf("a session is required")
	}
	if err := s.checkSession(p.SessionID); err != nil {
		return Job{}, err
	}
	if p.Prompt == "" {
		return Job{}, fmt.Errorf("prompt is empty")
	}
	if len(p.Prompt) > MaxPromptChars {
		return Job{}, fmt.Errorf("prompt is too long (%d chars, max %d)", len(p.Prompt), MaxPromptChars)
	}
	now := s.opts.Now()

	depth := 0
	var rootExp time.Time // zero: derived from the job below
	if c := p.Chain; c != nil {
		depth = c.Depth + 1
		if depth > MaxChainDepth {
			return Job{}, fmt.Errorf("scheduled runs have scheduled follow-ups %d times in a row (limit %d); a chain of self-scheduled jobs must be started again by the user", c.Depth, MaxChainDepth)
		}
		rootExp = c.RootExpiresAt
		if rootExp.IsZero() {
			rootExp = now.Add(RecurringExpiry)
		}
		if !rootExp.After(now) {
			return Job{}, fmt.Errorf("the chain of scheduled jobs this run belongs to has expired (7 days after it was started by the user); ask the user to schedule it again")
		}
	}

	job := Job{
		SessionID: p.SessionID,
		Prompt:    p.Prompt,
		Reason:    strings.TrimSpace(p.Reason),
		CreatedAt: now,
	}
	switch {
	case !p.At.IsZero():
		if !p.At.After(now) {
			return Job{}, fmt.Errorf("the target time is not in the future")
		}
		if p.At.Sub(now) > maxHorizon {
			return Job{}, fmt.Errorf("the target time is more than a year away")
		}
		job.At = p.At
		job.Recurring = false
		if rootExp.IsZero() {
			rootExp = p.At.Add(RecurringExpiry)
		}
	default:
		sched, err := parseCron(p.Cron)
		if err != nil {
			return Job{}, err
		}
		first, err := nextOccurrence(sched, now)
		if err != nil {
			return Job{}, err
		}
		job.Cron = strings.Join(strings.Fields(p.Cron), " ")
		job.Recurring = p.Recurring
		if p.Recurring {
			job.ExpiresAt = now.Add(RecurringExpiry)
			if !rootExp.IsZero() && rootExp.Before(job.ExpiresAt) {
				job.ExpiresAt = rootExp
			}
			if rootExp.IsZero() {
				rootExp = job.ExpiresAt
			}
		} else {
			job.At = first
			if rootExp.IsZero() {
				rootExp = first.Add(RecurringExpiry)
			}
		}
	}
	if p.Chain != nil && !job.Recurring && job.At.After(rootExp) {
		return Job{}, fmt.Errorf("the target time is past the end of the chain of scheduled jobs (%s)", rootExp.Local().Format("2006-01-02 15:04"))
	}
	job.ChainDepth = depth
	job.RootExpiresAt = rootExp

	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.jobs) >= MaxJobsTotal {
		return Job{}, ErrTotalLimit
	}
	n := 0
	for _, j := range s.jobs {
		if j.SessionID == p.SessionID {
			n++
		}
	}
	if n >= MaxJobsPerSession {
		return Job{}, ErrSessionLimit
	}
	for {
		job.ID = newID()
		if _, taken := s.jobs[job.ID]; !taken {
			break
		}
	}
	if next, err := computeNext(&job, now); err != nil {
		return Job{}, err
	} else {
		job.NextFire = next
	}
	job.Schedule = Describe(job.Cron, job.At, job.Recurring)
	s.seq++
	s.ord[job.ID] = s.seq
	stored := job
	s.jobs[job.ID] = &stored
	return job, nil
}

// computeNext returns the jittered fire time of job strictly after from.
func computeNext(job *Job, from time.Time) (time.Time, error) {
	if !job.Recurring {
		at := job.At
		if early := oneShotEarly(job.ID, at); early > 0 {
			at = at.Add(-early)
		}
		if at.Before(from) {
			at = from
		}
		return at, nil
	}
	sched, err := parseCron(job.Cron)
	if err != nil {
		return time.Time{}, err
	}
	occ, err := nextOccurrence(sched, from)
	if err != nil {
		return time.Time{}, err
	}
	following := sched.Next(occ)
	period := time.Hour
	if !following.IsZero() {
		period = following.Sub(occ)
	}
	return occ.Add(recurringJitter(job.ID, period)), nil
}

// Delete removes a job of the session. It reports whether one was removed.
func (s *Service) Delete(sessionID, id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	j, ok := s.jobs[id]
	if !ok || j.SessionID != sessionID {
		return false
	}
	delete(s.jobs, id)
	delete(s.ord, id)
	return true
}

// List returns the session's jobs ordered by next fire time.
func (s *Service) List(sessionID string) []Job {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Job
	for _, j := range s.jobs {
		if j.SessionID == sessionID {
			out = append(out, *j)
		}
	}
	sort.Slice(out, func(a, b int) bool {
		if !out[a].NextFire.Equal(out[b].NextFire) {
			return out[a].NextFire.Before(out[b].NextFire)
		}
		return s.ord[out[a].ID] < s.ord[out[b].ID]
	})
	return out
}

// Count returns the number of jobs of a session (all sessions when empty).
func (s *Service) Count(sessionID string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sessionID == "" {
		return len(s.jobs)
	}
	n := 0
	for _, j := range s.jobs {
		if j.SessionID == sessionID {
			n++
		}
	}
	return n
}

// RemoveSession drops every job of a session (session deleted).
func (s *Service) RemoveSession(sessionID string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for id, j := range s.jobs {
		if j.SessionID == sessionID {
			delete(s.jobs, id)
			delete(s.ord, id)
			n++
		}
	}
	return n
}

// Clear drops every job (shutdown).
func (s *Service) Clear() {
	s.mu.Lock()
	s.jobs = map[string]*Job{}
	s.ord = map[string]uint64{}
	s.mu.Unlock()
}

// Tick dispatches the due jobs once and waits for their deliveries to finish.
// The ticker uses dispatch directly so a slow delivery never delays the next
// tick or another session; tests call Tick for determinism.
func (s *Service) Tick(ctx context.Context) {
	s.dispatch(ctx)
	s.wg.Wait()
}

// dispatch looks for due jobs once. For every idle session with at least one due
// job and no delivery already in flight it fires the earliest one in its own
// goroutine; the rest wait for a later idle period. A job that was due for a
// long time still fires only once and a recurring job is rescheduled from now,
// so a busy session never gets a catch-up storm. Recurring jobs past their
// expiry are dropped (unless a fire is still owed from inside the window).
func (s *Service) dispatch(ctx context.Context) {
	now := s.opts.Now()

	s.mu.Lock()
	for id, j := range s.jobs {
		if j.Recurring && !j.ExpiresAt.IsZero() && !j.ExpiresAt.After(now) && j.NextFire.After(j.ExpiresAt) {
			delete(s.jobs, id)
			delete(s.ord, id)
		}
	}
	picked := map[string]*Job{}
	for _, j := range s.jobs {
		if j.NextFire.After(now) || s.inflight[j.SessionID] {
			continue
		}
		cur := picked[j.SessionID]
		if cur == nil || j.NextFire.Before(cur.NextFire) ||
			(j.NextFire.Equal(cur.NextFire) && s.ord[j.ID] < s.ord[cur.ID]) {
			picked[j.SessionID] = j
		}
	}
	var due []Job
	for sid, j := range picked {
		due = append(due, *j)
		s.inflight[sid] = true
		s.wg.Add(1)
	}
	s.mu.Unlock()

	sort.Slice(due, func(a, b int) bool { return due[a].NextFire.Before(due[b].NextFire) })
	for _, j := range due {
		go s.deliver(ctx, j, now)
	}
}

// deliver fires one job and reschedules it. It owns the session's in-flight
// slot until it returns.
func (s *Service) deliver(ctx context.Context, j Job, now time.Time) {
	defer s.wg.Done()
	defer func() {
		s.mu.Lock()
		delete(s.inflight, j.SessionID)
		s.mu.Unlock()
	}()
	if ctx.Err() != nil {
		return
	}
	if s.opts.IsBusy != nil && s.opts.IsBusy(j.SessionID) {
		return
	}
	// The job may have been deleted since it was picked.
	s.mu.Lock()
	_, still := s.jobs[j.ID]
	s.mu.Unlock()
	if !still {
		return
	}
	fired := j
	fired.LastFiredAt = now
	err := s.opts.Fire(ctx, fired)
	if errors.Is(err, ErrBusy) {
		return
	}
	if err != nil && s.opts.OnError != nil {
		s.opts.OnError(fired, err)
	}
	dropped := s.afterFire(j.ID, now, err)
	if dropped && err != nil && s.opts.OnError != nil {
		s.opts.OnError(fired, fmt.Errorf("dropped after %d failed delivery attempts: %w", MaxFireFailures, err))
	}
}

// afterFire reschedules or removes a job that was just delivered (or failed).
// A one-shot whose delivery failed stays due for the next idle tick, up to
// MaxFireFailures attempts; a recurring job simply waits for its next period.
// It reports whether a failing one-shot was dropped.
func (s *Service) afterFire(id string, now time.Time, fireErr error) (droppedAfterFailures bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	j, ok := s.jobs[id]
	if !ok {
		return false
	}
	j.LastFiredAt = now
	if !j.Recurring {
		if fireErr != nil {
			j.failures++
			if j.failures < MaxFireFailures {
				j.NextFire = now
				return false
			}
			droppedAfterFailures = true
		}
		delete(s.jobs, id)
		delete(s.ord, id)
		return droppedAfterFailures
	}
	if !j.ExpiresAt.After(now) {
		delete(s.jobs, id)
		delete(s.ord, id)
		return false
	}
	next, err := computeNext(j, now)
	// Past the expiry window nothing more is due: drop instead of firing later.
	if err != nil || next.After(j.ExpiresAt) {
		delete(s.jobs, id)
		delete(s.ord, id)
		return false
	}
	j.NextFire = next
	return false
}

// Start runs the ticker until Stop or ctx ends.
func (s *Service) Start(ctx context.Context) {
	s.mu.Lock()
	if s.cancel != nil {
		s.mu.Unlock()
		return
	}
	ctx, s.cancel = context.WithCancel(ctx)
	s.done = make(chan struct{})
	done := s.done
	s.mu.Unlock()

	go func() {
		defer close(done)
		t := time.NewTicker(TickInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				s.dispatch(ctx)
			}
		}
	}()
}

// Stop ends the ticker and drops every job.
func (s *Service) Stop() {
	s.mu.Lock()
	cancel, done := s.cancel, s.done
	s.cancel, s.done = nil, nil
	s.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
	s.wg.Wait()
	s.Clear()
}
