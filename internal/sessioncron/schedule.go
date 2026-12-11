package sessioncron

import (
	"fmt"
	"hash/fnv"
	"strconv"
	"strings"
	"time"

	robfig "github.com/robfig/cron/v3"
)

// cronParser accepts the standard 5-field expression (minute hour day-of-month
// month day-of-week) and evaluates it in the location of the time it is given,
// which is always the local time zone here.
var cronParser = robfig.NewParser(
	robfig.Minute | robfig.Hour | robfig.Dom | robfig.Month | robfig.Dow,
)

// maxHorizon is how far in the future a cron expression must match.
const maxHorizon = 366 * 24 * time.Hour

// parseCron parses expr and returns its schedule.
func parseCron(expr string) (robfig.Schedule, error) {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return nil, fmt.Errorf("cron expression is empty")
	}
	if strings.HasPrefix(expr, "@") || len(strings.Fields(expr)) != 5 {
		return nil, fmt.Errorf("cron must have exactly 5 fields (minute hour day-of-month month day-of-week), got %q", expr)
	}
	sched, err := cronParser.Parse(expr)
	if err != nil {
		return nil, fmt.Errorf("invalid cron expression %q: %w", expr, err)
	}
	return sched, nil
}

// nextOccurrence returns the first match strictly after from, or an error when
// the expression has none within a year.
func nextOccurrence(sched robfig.Schedule, from time.Time) (time.Time, error) {
	n := sched.Next(from)
	if n.IsZero() || n.Sub(from) > maxHorizon {
		return time.Time{}, fmt.Errorf("cron expression does not match any time within the next year")
	}
	return n, nil
}

// jitterFraction maps a job id to a stable value in [0, 1).
func jitterFraction(id string) float64 {
	h := fnv.New32a()
	_, _ = h.Write([]byte(id))
	return float64(h.Sum32()) / float64(1<<32)
}

const (
	recurringJitterMaxFrac = 0.10
	recurringJitterMax     = 15 * time.Minute
	oneShotEarlyMax        = 90 * time.Second
)

// recurringJitter is the deterministic delay added to a recurring fire: up to
// 10% of the period between this occurrence and the following one, capped at 15
// minutes, so many sessions do not hit the provider on the same minute.
func recurringJitter(id string, period time.Duration) time.Duration {
	d := time.Duration(jitterFraction(id) * recurringJitterMaxFrac * float64(period))
	if d > recurringJitterMax {
		d = recurringJitterMax
	}
	return d
}

// oneShotEarly is how much earlier than at a one-shot job fires: up to 90 s when
// at lands on :00 or :30 (where everybody else asks for it), nothing otherwise.
func oneShotEarly(id string, at time.Time) time.Duration {
	if m := at.Minute(); m != 0 && m != 30 {
		return 0
	}
	return time.Duration(jitterFraction(id) * float64(oneShotEarlyMax))
}

// Describe renders a schedule for people and for the model.
func Describe(cronExpr string, at time.Time, recurring bool) string {
	if !recurring {
		if !at.IsZero() {
			return "once at " + at.Format("2006-01-02 15:04 MST")
		}
		return "once (" + cronExpr + ")"
	}
	f := strings.Fields(cronExpr)
	if len(f) != 5 {
		return "cron " + cronExpr
	}
	min, hour, dom, mon, dow := f[0], f[1], f[2], f[3], f[4]
	rest := dom == "*" && mon == "*" && dow == "*"
	if rest && hour == "*" && strings.HasPrefix(min, "*/") {
		if n, err := strconv.Atoi(strings.TrimPrefix(min, "*/")); err == nil && n > 0 {
			if n == 1 {
				return "every minute"
			}
			return fmt.Sprintf("every %d minutes", n)
		}
	}
	if rest && min == "*" && hour == "*" {
		return "every minute"
	}
	if rest && hour == "*" {
		if m, err := strconv.Atoi(min); err == nil {
			return fmt.Sprintf("hourly at :%02d", m)
		}
	}
	if rest && strings.HasPrefix(hour, "*/") && min != "*" {
		if n, err := strconv.Atoi(strings.TrimPrefix(hour, "*/")); err == nil && n > 0 {
			if m, err := strconv.Atoi(min); err == nil {
				return fmt.Sprintf("every %d hours at :%02d", n, m)
			}
		}
	}
	if rest {
		h, errH := strconv.Atoi(hour)
		m, errM := strconv.Atoi(min)
		if errH == nil && errM == nil {
			return fmt.Sprintf("daily at %02d:%02d", h, m)
		}
	}
	return "cron " + cronExpr
}
