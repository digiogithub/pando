package tui

import (
	"testing"
	"time"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/tui/util"
)

func TestRestartNoticeFiresForAPendingRestart(t *testing.T) {
	config.ResetForTests()
	t.Cleanup(config.ResetForTests)
	config.MarkStartupComplete()

	done := make(chan any, 1)
	go func() { done <- waitForRestartRequired()() }()
	// Give the command time to subscribe before the change arrives.
	time.Sleep(20 * time.Millisecond)
	config.NoteStartupChangesForTests([]string{"Remembrances.MemoryEnabled"})

	select {
	case msg := <-done:
		alert, ok := msg.(util.AlertMsg)
		if !ok || !alert.Persist || alert.Msg != restartNotice {
			t.Fatalf("msg = %#v, want the persistent restart alert", msg)
		}
	case <-time.After(time.Second):
		t.Fatal("no restart alert")
	}

	// A TUI started after the change shows it at once.
	if msg, ok := waitForRestartRequired()().(util.AlertMsg); !ok || msg.Msg != restartNotice {
		t.Fatalf("late start = %#v, want the restart alert immediately", msg)
	}
}
