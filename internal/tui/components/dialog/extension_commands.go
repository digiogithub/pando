package dialog

import (
	"context"
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/digiogithub/pando/internal/commands"
	"github.com/digiogithub/pando/internal/tui/util"
)

// LoadExtensionCommands turns the slash commands contributed by loaded
// extensions into palette entries.
//
// They are built here rather than in the extension system because the palette
// is a TUI concept: the extension only declares a name, a description and what
// running it produced, and each surface decides how to show that.
func LoadExtensionCommands() []Command {
	var out []Command
	for _, sc := range commands.ExtensionCommands() {
		out = append(out, Command{
			ID:          sc.Name,
			Title:       sc.Name,
			Description: sc.Description,
			Category:    CommandCategoryExtensions,
			Handler:     extensionCommandHandler(sc.Name),
		})
	}
	return out
}

// CommandRunExtensionMsg asks the chat page to run an extension command in the
// session it has open. The palette sends it instead of running the command
// itself because only the chat page knows that session, and a command that
// changes per-session state must act on the session the user is in.
type CommandRunExtensionMsg struct {
	Name string
	Args string
}

// extensionCommandHandler hands one extension command to the chat page.
//
// The palette cannot collect arguments, so commands invoked from it always run
// with an empty argument string; typing "/name args" in the editor is the way
// to pass them.
func extensionCommandHandler(name string) func(Command) tea.Cmd {
	return func(Command) tea.Cmd {
		return func() tea.Msg { return CommandRunExtensionMsg{Name: name} }
	}
}

// RunExtensionCommand runs one extension command typed in sessionID and maps
// its result onto the TUI: Output becomes an info report, Prompt is sent to the
// agent as if the user had typed it, and neither means the command only changed
// hidden state.
func RunExtensionCommand(sessionID, name, args string) tea.Cmd {
	return func() tea.Msg {
		res, handled, err := commands.RunExtension(context.Background(), sessionID, name, args)
		if err != nil {
			return util.ReportError(fmt.Errorf("/%s: %w", name, err))()
		}
		if !handled {
			return util.ReportError(fmt.Errorf("/%s is no longer available", name))()
		}
		if strings.TrimSpace(res.Prompt) != "" {
			return CommandRunCustomMsg{Content: res.Prompt, Metadata: res.Metadata}
		}
		if res.Output != "" {
			return util.ReportInfo(res.Output)()
		}
		return nil
	}
}
