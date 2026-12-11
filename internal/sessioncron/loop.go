package sessioncron

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// DefaultLoopInterval is used by /loop when no interval is given.
const DefaultLoopInterval = 10 * time.Minute

// LoopUsage is the help text of /loop.
const LoopUsage = "Usage: /loop [interval] <prompt>   (interval like 30m, 2h, 1d; default 10m; rounded to a period that divides the hour or the day)\n" +
	"       /loop list | /loop stop [id]   (also /crons, /crons cancel <id>)\n" +
	"Schedules the prompt to run again and again while this session is idle, and runs it once now. " +
	"Jobs are session-only and expire after 7 days."

var intervalToken = regexp.MustCompile(`^(\d+)\s*([smhd])$`)

// LoopAction is what a /loop invocation asks for.
type LoopAction int

const (
	LoopStart LoopAction = iota
	LoopStop
	LoopList
)

// LoopCommand is a parsed /loop or /crons invocation.
type LoopCommand struct {
	Action   LoopAction
	Interval time.Duration // LoopStart
	Prompt   string        // LoopStart
	ID       string        // LoopStop (empty: every job of the session)
}

// ParseLoop parses the arguments of /loop (or /crons).
func ParseLoop(args string) (LoopCommand, error) {
	args = strings.TrimSpace(args)
	if args == "" {
		return LoopCommand{}, fmt.Errorf("%s", LoopUsage)
	}
	first, rest, _ := strings.Cut(args, " ")
	rest = strings.TrimSpace(rest)
	switch strings.ToLower(first) {
	case "list", "ls":
		return LoopCommand{Action: LoopList}, nil
	case "stop", "cancel", "delete", "rm", "remove":
		return LoopCommand{Action: LoopStop, ID: rest}, nil
	}
	interval := DefaultLoopInterval
	prompt := args
	if m := intervalToken.FindStringSubmatch(strings.ToLower(first)); m != nil {
		n, _ := strconv.Atoi(m[1])
		unit := map[string]time.Duration{"s": time.Second, "m": time.Minute, "h": time.Hour, "d": 24 * time.Hour}[m[2]]
		if n <= 0 {
			return LoopCommand{}, fmt.Errorf("the interval must be positive\n%s", LoopUsage)
		}
		interval = time.Duration(n) * unit
		prompt = rest
	}
	if strings.TrimSpace(prompt) == "" {
		return LoopCommand{}, fmt.Errorf("a prompt is required\n%s", LoopUsage)
	}
	return LoopCommand{Action: LoopStart, Interval: interval, Prompt: strings.TrimSpace(prompt)}, nil
}

// validPeriods are the only periods a 5-field cron expression can repeat
// exactly: minute steps that divide 60, hour steps that divide 24 and one day.
// Anything else (e.g. */7 or */5 hours) restarts at the top of the hour or day
// and would fire at uneven gaps.
var validPeriods = []struct {
	d    time.Duration
	expr string
}{
	{1 * time.Minute, "* * * * *"},
	{2 * time.Minute, "*/2 * * * *"},
	{3 * time.Minute, "*/3 * * * *"},
	{4 * time.Minute, "*/4 * * * *"},
	{5 * time.Minute, "*/5 * * * *"},
	{6 * time.Minute, "*/6 * * * *"},
	{10 * time.Minute, "*/10 * * * *"},
	{12 * time.Minute, "*/12 * * * *"},
	{15 * time.Minute, "*/15 * * * *"},
	{20 * time.Minute, "*/20 * * * *"},
	{30 * time.Minute, "*/30 * * * *"},
	{1 * time.Hour, "0 * * * *"},
	{2 * time.Hour, "0 */2 * * *"},
	{3 * time.Hour, "0 */3 * * *"},
	{4 * time.Hour, "0 */4 * * *"},
	{6 * time.Hour, "0 */6 * * *"},
	{8 * time.Hour, "0 */8 * * *"},
	{12 * time.Hour, "0 */12 * * *"},
	{24 * time.Hour, "0 0 * * *"},
}

// IntervalToCron converts an interval to a 5-field cron expression and the
// interval it really means. Only exact periods are produced (see validPeriods):
// any other interval is rounded to the nearest valid one (ties go to the
// longer period) and the caller reports the adjusted interval. For arbitrary
// schedules use cron_create with an explicit expression.
func IntervalToCron(d time.Duration) (expr string, effective time.Duration) {
	best := validPeriods[0]
	bestDiff := time.Duration(-1)
	for _, p := range validPeriods {
		diff := d - p.d
		if diff < 0 {
			diff = -diff
		}
		if bestDiff < 0 || diff < bestDiff || (diff == bestDiff && p.d > best.d) {
			best, bestDiff = p, diff
		}
	}
	return best.expr, best.d
}

// LoopOutcome is the result of ExecuteLoop.
type LoopOutcome struct {
	// Message is the text to show the user.
	Message string
	// RunNow is the prompt the caller must run immediately as a normal turn
	// (/loop runs the task once right away). Empty for list/stop.
	RunNow string
}

// ExecuteLoop runs a /loop or /crons invocation against the session.
func (s *Service) ExecuteLoop(sessionID, args string) (LoopOutcome, error) {
	cmd, err := ParseLoop(args)
	if err != nil {
		return LoopOutcome{}, err
	}
	if err := s.checkSession(sessionID); err != nil {
		return LoopOutcome{}, err
	}
	switch cmd.Action {
	case LoopList:
		jobs := s.List(sessionID)
		if len(jobs) == 0 {
			return LoopOutcome{Message: "No scheduled jobs in this session."}, nil
		}
		var b strings.Builder
		fmt.Fprintf(&b, "%d scheduled job(s):\n", len(jobs))
		for _, j := range jobs {
			p := strings.Join(strings.Fields(j.Prompt), " ")
			if len(p) > 80 {
				p = p[:77] + "..."
			}
			fmt.Fprintf(&b, "- %s  %s  next %s  %s\n", j.ID, j.Schedule, j.NextFire.Local().Format("15:04:05"), p)
		}
		return LoopOutcome{Message: strings.TrimRight(b.String(), "\n")}, nil
	case LoopStop:
		if cmd.ID != "" {
			if !s.Delete(sessionID, cmd.ID) {
				return LoopOutcome{}, fmt.Errorf("no scheduled job %q in this session", cmd.ID)
			}
			return LoopOutcome{Message: "Cancelled scheduled job " + cmd.ID + "."}, nil
		}
		n := s.RemoveSession(sessionID)
		return LoopOutcome{Message: fmt.Sprintf("Cancelled %d scheduled job(s).", n)}, nil
	}
	expr, eff := IntervalToCron(cmd.Interval)
	job, err := s.Create(CreateParams{SessionID: sessionID, Cron: expr, Prompt: cmd.Prompt, Recurring: true})
	if err != nil {
		return LoopOutcome{}, err
	}
	msg := fmt.Sprintf("Scheduled job %s: %s (every %s). It runs only while this session is idle, expires %s and is lost if Pando exits. Cancel with /loop stop %s. Running it once now.",
		job.ID, job.Schedule, eff, job.ExpiresAt.Local().Format("2006-01-02 15:04"), job.ID)
	if eff != cmd.Interval {
		msg = fmt.Sprintf("(Interval %s adjusted to %s: only periods that divide the hour or the day repeat exactly; use cron_create for other schedules.) ", cmd.Interval, eff) + msg
	}
	return LoopOutcome{Message: msg, RunNow: cmd.Prompt}, nil
}
