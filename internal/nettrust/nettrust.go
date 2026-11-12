// Package nettrust lets the host trust extra certificate authorities on its
// outbound HTTPS connections, chosen at run time (CORE-22).
//
// The standard library takes its trust anchors from tls.Config.RootCAs, and the
// default transport's config is built once. To honour a CA that arrives later
// (a policy update delivers or rotates it), Install gives the default transport
// a TLS dial function that builds each connection's config with the roots
// current at that moment: the system roots plus whatever the source returns.
// The handshake and its verification are the standard library's own, so host
// names, IP addresses, intermediates and HTTP/2 negotiation behave exactly as
// without this package; only the set of roots differs.
//
// One path is not covered: a connection made through an HTTPS proxy is
// upgraded to TLS by the transport itself, with its static config, so it keeps
// the system roots only, exactly as without this package.
package nettrust

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"sync"
)

// Source returns the extra CA certificates to trust, PEM-encoded. It is called
// on every new connection and must be fast.
type Source func() []byte

var (
	installMu sync.Mutex
	installed bool
	pools     poolCache
)

// ErrNotInstallable is returned when the default transport is not the
// standard library's own, or already has a TLS dial function: something else
// owns its connections, and replacing that silently would be worse than not
// trusting the extra CAs.
var ErrNotInstallable = errors.New("nettrust: http.DefaultTransport cannot take a TLS dial function")

// Install makes the default transport trust the certificates source returns,
// in addition to the system roots. It acts once per process; later calls
// replace the source. It should run before the host's first outbound call:
// connections already pooled keep the trust they were made with.
func Install(source Source) error {
	installMu.Lock()
	defer installMu.Unlock()
	pools.setSource(source)
	if installed {
		return nil
	}
	t, ok := http.DefaultTransport.(*http.Transport)
	if !ok || t.DialTLSContext != nil || t.DialTLS != nil { //nolint:staticcheck // DialTLS is checked, not used
		return ErrNotInstallable
	}
	t.DialTLSContext = dialer(t)
	installed = true
	return nil
}

// dialer returns the TLS dial function for t: t's own TCP dialer, then a
// standard handshake with the current roots.
func dialer(t *http.Transport) func(ctx context.Context, network, addr string) (net.Conn, error) {
	dial := t.DialContext
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		cfg, err := connectionConfig(t.TLSClientConfig, addr)
		if err != nil {
			return nil, err
		}
		raw, err := dial(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		if t.TLSHandshakeTimeout > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, t.TLSHandshakeTimeout)
			defer cancel()
		}
		conn := tls.Client(raw, cfg)
		if err := conn.HandshakeContext(ctx); err != nil {
			_ = raw.Close()
			return nil, err
		}
		return conn, nil
	}
}

// connectionConfig is base with the current roots and the dialled host as the
// name to verify, which is what the transport itself would have set.
func connectionConfig(base *tls.Config, addr string) (*tls.Config, error) {
	var cfg *tls.Config
	if base == nil {
		cfg = &tls.Config{}
	} else {
		cfg = base.Clone()
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	if cfg.ServerName == "" {
		cfg.ServerName = host
	}
	if len(cfg.NextProtos) == 0 {
		// The transport negotiates HTTP/2 when the connection it gets says
		// so; offering it here keeps that working.
		cfg.NextProtos = []string{"h2", "http/1.1"}
	}
	cfg.RootCAs = pools.current()
	return cfg, nil
}

// RootPool is the system roots plus every certificate in extra. Text without a
// certificate adds nothing: a broken extra CA must not stop verification
// against the system roots.
func RootPool(extra []byte) *x509.CertPool {
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	if len(bytes.TrimSpace(extra)) > 0 {
		pool.AppendCertsFromPEM(extra)
	}
	return pool
}

// poolCache rebuilds the root pool only when the source's answer changes.
type poolCache struct {
	mu     sync.Mutex
	source Source
	digest [sha256.Size]byte
	pool   *x509.CertPool
}

func (p *poolCache) setSource(s Source) {
	p.mu.Lock()
	p.source = s
	p.pool = nil
	p.mu.Unlock()
}

func (p *poolCache) current() *x509.CertPool {
	p.mu.Lock()
	defer p.mu.Unlock()
	var extra []byte
	if p.source != nil {
		extra = p.source()
	}
	digest := sha256.Sum256(extra)
	if p.pool != nil && digest == p.digest {
		return p.pool
	}
	p.pool, p.digest = RootPool(extra), digest
	return p.pool
}
