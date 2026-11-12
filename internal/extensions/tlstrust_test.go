package extensions

import (
	"context"
	"net/http"
	"testing"

	"github.com/digiogithub/pando/pkg/extension"
)

type trustExtension struct {
	info   extension.Info
	pem    []byte
	panics bool
}

func (e *trustExtension) ExtensionInfo() extension.Info { return e.info }
func (e *trustExtension) TrustedCAs() []byte {
	if e.panics {
		panic("broken provider")
	}
	return e.pem
}

func newTrustExtension(id extension.ID, pem string, panics bool) *trustExtension {
	e := &trustExtension{info: extension.Info{ID: id, Name: string(id), Version: "1"}, pem: []byte(pem), panics: panics}
	e.info.New = func() extension.Extension { return e }
	return e
}

// TestTLSTrustIsInstalledOnlyWithAProvider covers CORE-22: a host with no
// TLSTrustProvider keeps the default transport exactly as it was, and one
// with providers joins what they supply, ignoring a provider that panics.
func TestTLSTrustIsInstalledOnlyWithAProvider(t *testing.T) {
	ctx := context.Background()
	plain := quietManagerWith(t, newOverlayExtension("policy.test", extension.ConfigOverlay{}))
	if err := plain.Load(ctx); err != nil {
		t.Fatal(err)
	}
	RegisterTLSTrust(plain)
	if http.DefaultTransport.(*http.Transport).DialTLSContext != nil {
		t.Fatal("the default transport was changed with no TLS trust provider loaded")
	}

	mgr := quietManagerWith(t,
		newTrustExtension("trust.a", "PEM-A", false),
		newTrustExtension("trust.broken", "", true),
		newTrustExtension("trust.b", "PEM-B", false),
	)
	if err := mgr.Load(ctx); err != nil {
		t.Fatal(err)
	}
	RegisterTLSTrust(mgr)
	if http.DefaultTransport.(*http.Transport).DialTLSContext == nil {
		t.Fatal("the trust was not installed with providers loaded")
	}
	got := string(trustedCAs())
	if got != "PEM-A\nPEM-B\n" {
		t.Errorf("trustedCAs = %q, want both providers joined and the broken one skipped", got)
	}
}
