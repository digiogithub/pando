package updatecheck

import (
	"context"
	"strings"
	"testing"

	"github.com/digiogithub/pando/internal/version"
	"github.com/digiogithub/pando/pkg/product"
)

// TestAnotherProductIsNotOfferedPandoReleases: every way to a Pando release
// refuses, without asking GitHub, and plain Pando is not affected.
func TestAnotherProductIsNotOfferedPandoReleases(t *testing.T) {
	prev := version.Version
	version.Version = "v1.0.0"
	t.Cleanup(func() { version.Version = prev })
	// An already cached answer must not leak into another product.
	cacheMu.Lock()
	store(Status{Version: "v1.0.0", Latest: "v9.0.0", UpdateAvailable: true, Checkable: true}, successTTL)
	cacheMu.Unlock()
	t.Cleanup(func() { cacheMu.Lock(); cached = nil; cacheMu.Unlock() })

	if err := Disabled(); err != nil {
		t.Fatalf("plain Pando cannot update: %v", err)
	}
	if !CurrentStatus(context.Background()).UpdateAvailable {
		t.Fatal("plain Pando lost its update notice")
	}

	for want, id := range map[string]product.Identity{
		"Ask Acme IT.":               {Name: "acme", UpdateMessage: "Ask Acme IT."},
		"Acme Code is not updated":   {Name: "acme", DisplayName: "Acme Code"},
		"acme is not updated from P": {Name: "acme"},
	} {
		restore := product.SetForTesting(id)
		_, latest := DetectLatest(context.Background())
		_, exact := DetectVersion(context.Background(), "v1.2.3")
		status := CurrentStatus(context.Background())
		restore()
		for _, err := range []error{latest, exact} {
			if err == nil || !strings.HasPrefix(err.Error(), want) {
				t.Errorf("%+v: %v, want %q", id, err, want)
			}
		}
		if status.Checkable || status.UpdateAvailable || status.Latest != "" {
			t.Errorf("%+v is offered an update: %+v", id, status)
		}
	}
}
