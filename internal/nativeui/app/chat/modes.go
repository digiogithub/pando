package chat

import (
	"github.com/digiogithub/pando/internal/nativeui/app"
	"github.com/digiogithub/pando/internal/nativeui/kit"
	"github.com/egoist/mygo/ui"
)

// modeChip is the composer chip when an extension offers operating modes: the
// name of the mode in force, never the model behind it (MD-3).
func (ch *Chat) modeChip(c *ui.Context, t *kit.Tokens, cv *Conversation, pk app.PickerState) {
	tip := ch.app.T("common.clickToSwitchMode")
	chip := ui.Row(c.Key("modechip")).Gap(4).Padding(3, 8).Radius(t.RadiusSM).Border(1, t.Border).AlignItems(ui.Center).
		Cursor(ui.CursorPointer).Focusable().Label(pk.Label).Tooltip(tip)
	if chip.Hovered() {
		chip.Background(t.BgHover)
	}
	if chip.Clicked() {
		ch.model.modeOpen = true
	}
	chip.Children(func() {
		ui.Text(c, pk.Label).FontSize(t.TextXS).SingleLine().Ellipsis("…").MaxWidth(200)
		kit.Icon(c, kit.IconChevronDown).FontSize(12).TextColor(t.FgFaint)
	})
}

// modeDialog lists the modes by name and one-line description and switches
// the mode of the open session. Without a session the choice becomes the
// user's default, which new sessions start in.
func (ch *Chat) modeDialog(c *ui.Context, t *kit.Tokens, cv *Conversation) {
	ms := &ch.model
	if !ms.modeOpen {
		return
	}
	pk := ch.app.Picker(cv.ID)
	kit.Dialog(c, &ms.modeOpen, kit.DialogOpts{
		Title: ch.app.T("modes.title"), Width: 480,
		Body: func() {
			if len(pk.Modes) == 0 {
				ui.Text(c, ch.app.T("modes.empty")).FontSize(t.TextSM).TextColor(t.FgMuted)
				return
			}
			ui.Scroll(c).MaxHeight(380).Children(func() {
				for _, m := range pk.Modes {
					m := m
					active := m.ID == pk.Selected
					row := ui.Row(c.Key("mode:"+m.ID)).Gap(10).Padding(6, 8).Radius(t.RadiusSM).AlignItems(ui.Start).
						Cursor(ui.CursorPointer).Focusable().Label(m.Label)
					if active {
						row.Background(t.AccentSoft)
					} else if row.Hovered() {
						row.Background(t.BgHover)
					}
					if row.Clicked() {
						ch.selectMode(cv, m.ID, m.Label)
					}
					row.Children(func() {
						icon, col := icoCircle, t.FgFaint
						if active {
							icon, col = kit.IconSuccess, t.Accent
						}
						kit.Icon(c, icon).FontSize(14).TextColor(col).Margin(2, 0, 0, 0)
						ui.Column(c).Grow(1).Shrink(1).Children(func() {
							x := ui.Text(c, m.Label).FontSize(t.TextSM).FontWeight(500)
							if active {
								x.TextColor(t.Accent)
							}
							if m.Description != "" {
								ui.Text(c, m.Description).FontSize(t.TextXS).TextColor(t.FgMuted)
							}
						})
					})
				}
			})
		},
		Footer: func() {
			if kit.SecondaryButton(c, ch.app.T("projects.view.common.cancel")).Clicked() {
				ms.modeOpen = false
			}
		},
	})
}

// selectMode switches the mode of the open session.
func (ch *Chat) selectMode(cv *Conversation, id, label string) {
	ch.app.SelectMode(cv.ID, id, func(err error) {
		if err != nil {
			ch.app.Toasts.Error(ch.app.T("modes.switchFailed"), err.Error())
			return
		}
		ch.model.modeOpen = false
		ch.app.Toasts.Success(ch.app.T("modes.switched", "mode", label), "")
	})
}
