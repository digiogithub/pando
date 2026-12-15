package page

import (
	"context"
	"testing"

	"github.com/digiogithub/pando/internal/commands"
	"github.com/digiogithub/pando/internal/session"
	"github.com/digiogithub/pando/internal/tui/components/dialog"
	"github.com/digiogithub/pando/pkg/extension"
)

// sessionRecorder is an extension whose one command records the session it was
// told it was typed in.
type sessionRecorder struct{ got []string }

func (e *sessionRecorder) ExtensionInfo() extension.Info {
	return extension.Info{ID: "tools.recorder", Version: "1.0.0", New: func() extension.Extension { return e }}
}

func (e *sessionRecorder) SlashCommands() []extension.SlashCommand {
	return []extension.SlashCommand{{Name: "mark-session", AcceptsArgs: true}}
}

func (e *sessionRecorder) RunSlashCommand(ctx context.Context, _, _ string) (extension.SlashResult, error) {
	e.got = append(e.got, extension.CommandSession(ctx))
	return extension.SlashResult{}, nil
}

func wireRecorder(t *testing.T) *sessionRecorder {
	t.Helper()
	rec := &sessionRecorder{}
	reg := extension.NewRegistry()
	reg.Register(rec)
	mgr := extension.NewManager(extension.Options{Registry: reg})
	if err := mgr.Load(context.Background()); err != nil {
		t.Fatalf("load: %v", err)
	}
	commands.SetExtensionManager(mgr)
	t.Cleanup(func() {
		commands.SetExtensionManager(nil)
		mgr.Cleanup()
	})
	return rec
}

// TestTypedExtensionCommandRunsInThePageSession pins that a command an
// extension owns, typed in the editor, runs the extension (it is not sent to
// the model as text) and names the session this page has open.
func TestTypedExtensionCommandRunsInThePageSession(t *testing.T) {
	rec := wireRecorder(t)
	p := &ChatPageModel{session: session.Session{ID: "session-a"}}

	cmd := p.sendMessage("/mark-session on", nil)
	if cmd == nil {
		t.Fatal("typed extension command produced no command")
	}
	cmd()
	if len(rec.got) != 1 || rec.got[0] != "session-a" {
		t.Fatalf("extension saw sessions %q, want [session-a]", rec.got)
	}
}

// TestPaletteExtensionCommandRunsInThePageSession pins the palette route: the
// palette hands the command to the chat page, which runs it in its session.
func TestPaletteExtensionCommandRunsInThePageSession(t *testing.T) {
	rec := wireRecorder(t)
	p := &ChatPageModel{session: session.Session{ID: "session-b"}}

	_, cmd := p.Update(dialog.CommandRunExtensionMsg{Name: "mark-session"})
	if cmd == nil {
		t.Fatal("palette extension command produced no command")
	}
	cmd()
	if len(rec.got) != 1 || rec.got[0] != "session-b" {
		t.Fatalf("extension saw sessions %q, want [session-b]", rec.got)
	}
}
