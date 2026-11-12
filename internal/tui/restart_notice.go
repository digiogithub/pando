package tui

import (
	tea "github.com/charmbracelet/bubbletea"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/tui/util"
)

// restartNotice is the text of the CORE-21 notice. It names no setting: the
// same notice fits whichever one changed.
const restartNotice = "Settings changed. Restart Pando to apply them."

// waitForRestartRequired resolves to a persistent alert the first time a
// setting read only at start-up changes while the TUI runs, or at once when
// one already changed before the TUI started. One notice is enough: it stays
// until dismissed, and further changes need the same restart.
func waitForRestartRequired() tea.Cmd {
	return func() tea.Msg {
		ch := make(chan config.ConfigChangeEvent, 8)
		config.Bus.Subscribe(ch)
		defer config.Bus.Unsubscribe(ch)
		if keys, _ := config.RestartRequired(); len(keys) > 0 {
			return restartAlert()
		}
		for ev := range ch {
			if ev.Event == config.EventRestartRequired {
				return restartAlert()
			}
		}
		return nil
	}
}

func restartAlert() tea.Msg {
	return util.AlertMsg{Type: "Warn", Msg: restartNotice, Persist: true}
}
