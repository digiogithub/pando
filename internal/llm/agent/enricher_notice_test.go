package agent

import (
	"context"
	"testing"
	"time"

	"github.com/digiogithub/pando/internal/config"
)

// Turns started by a harness notice (session cron fire, agentd mail delivery)
// must not run the context enricher; a normal user prompt still does.
func TestContextEnricherSkippedForHarnessNoticeRuns(t *testing.T) {
	env := newAutoEnv(t, withAutoConfig(func(m *config.ModelAutoModeConfig) { m.Enabled = false }))
	enricher := installFakeEnricher(t, droppedResult())
	sid := env.session("enrich-notice", autoCoder)

	ch, err := env.a.RunScheduled(context.Background(), sid, "id1",
		FormatScheduledNotice("id1", "once", time.Time{}, "check the build"))
	if err != nil {
		t.Fatal(err)
	}
	drainAutoEvents(t, ch)
	if enricher.calls != 0 {
		t.Fatalf("scheduled run enriched: calls=%d", enricher.calls)
	}

	ch, err = env.a.RunNotice(context.Background(), sid, "Mail from peer",
		FormatSystemUpdate([]string{"agentd message from peer: hello"}))
	if err != nil {
		t.Fatal(err)
	}
	drainAutoEvents(t, ch)
	if enricher.calls != 0 {
		t.Fatalf("notice run enriched: calls=%d", enricher.calls)
	}

	env.run(sid, "fix the bug")
	if enricher.calls != 1 {
		t.Fatalf("user turn must enrich: calls=%d", enricher.calls)
	}
}
