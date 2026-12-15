package api

import (
	"context"
	"github.com/digiogithub/pando/internal/commands"
	"github.com/digiogithub/pando/pkg/extension"
	"net/http/httptest"
	"testing"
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

// TestStreamedSlashCommandNamesItsSession pins that a command typed through the
// chat stream reaches the extension naming the session of that request.
func TestStreamedSlashCommandNamesItsSession(t *testing.T) {
	rec := wireSessionRecorder(t)
	s := &Server{}
	for _, sid := range []string{"session-a", "session-b"} {
		w := httptest.NewRecorder()
		s.handleSlashCommandStream(w, w, context.Background(), sid, "mark-session", "")
	}
	if len(rec.got) != 2 || rec.got[0] != "session-a" || rec.got[1] != "session-b" {
		t.Fatalf("extension saw sessions %q, want [session-a session-b]", rec.got)
	}
}
