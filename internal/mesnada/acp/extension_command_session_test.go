package acp

import (
	"context"
	"testing"

	"github.com/digiogithub/pando/internal/commands"
	"github.com/digiogithub/pando/pkg/extension"
)

// sessionRecorder is an extension whose one command records the session it was
// told it was typed in.
type sessionRecorder struct{ got []string }

func (e *sessionRecorder) ExtensionInfo() extension.Info {
	return extension.Info{ID: "tools.recorder", Version: "1.0.0", New: func() extension.Extension { return e }}
}

func (e *sessionRecorder) SlashCommands() []extension.SlashCommand {
	return []extension.SlashCommand{{Name: "mark-session"}}
}

func (e *sessionRecorder) RunSlashCommand(ctx context.Context, _, _ string) (extension.SlashResult, error) {
	e.got = append(e.got, extension.CommandSession(ctx))
	return extension.SlashResult{}, nil
}

func wireSessionRecorder(t *testing.T) *sessionRecorder {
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

// TestACPExtensionCommandNamesThePandoSession pins that a command typed in an
// ACP session reaches the extension naming the Pando session behind it.
func TestACPExtensionCommandNamesThePandoSession(t *testing.T) {
	rec := wireSessionRecorder(t)
	a := &PandoACPAgent{}
	acpSession := &ACPServerSession{pandoSessionID: "pando-session-1"}
	if _, err := a.processExtensionCommand(context.Background(), acpSession, slashCommand{Name: "mark-session"}); err != nil {
		t.Fatalf("processExtensionCommand: %v", err)
	}
	if len(rec.got) != 1 || rec.got[0] != "pando-session-1" {
		t.Fatalf("extension saw sessions %q, want [pando-session-1]", rec.got)
	}
}
