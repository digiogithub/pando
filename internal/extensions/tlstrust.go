package extensions

import (
	"bytes"
	"sync/atomic"

	"github.com/digiogithub/pando/internal/logging"
	"github.com/digiogithub/pando/internal/nettrust"
	"github.com/digiogithub/pando/pkg/extension"
)

// trustManager is the manager whose TLSTrustProviders are asked on every new
// outbound TLS connection (CORE-22).
var trustManager atomic.Pointer[extension.Manager]

// RegisterTLSTrust installs the extra CA certificates loaded extensions
// supply for outbound HTTPS. With no TLSTrustProvider loaded it changes
// nothing, so a host without one verifies exactly as before. It is safe to
// call after each load phase: the providers are looked up per connection, so
// one loaded later counts too.
func RegisterTLSTrust(mgr *extension.Manager) {
	if mgr == nil || len(extension.Capability[extension.TLSTrustProvider](mgr)) == 0 {
		return
	}
	trustManager.Store(mgr)
	if err := nettrust.Install(trustedCAs); err != nil {
		logging.Warn("Extension-supplied CA certificates cannot be trusted", "error", err)
		return
	}
	logging.Info("Outbound HTTPS trusts CA certificates supplied by extensions")
}

// trustedCAs joins what every TLSTrustProvider supplies. A provider that
// panics contributes nothing rather than breaking every connection.
func trustedCAs() []byte {
	mgr := trustManager.Load()
	if mgr == nil {
		return nil
	}
	var out bytes.Buffer
	for _, p := range extension.Capability[extension.TLSTrustProvider](mgr) {
		func() {
			defer func() { _ = recover() }()
			if pem := p.TrustedCAs(); len(pem) > 0 {
				out.Write(pem)
				out.WriteByte('\n')
			}
		}()
	}
	return out.Bytes()
}
