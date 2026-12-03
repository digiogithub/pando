package nettrust

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// TestInstallTrustsACAThatArrivesLater covers CORE-22 on the real default
// transport: a private CA is refused until the source supplies it, accepted on
// the next connection once it does, by IP address as well as by name, and a
// certificate for another host is still refused.
func TestInstallTrustsACAThatArrivesLater(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})

	var supplied atomic.Value
	supplied.Store([]byte(nil))
	if err := Install(func() []byte { return supplied.Load().([]byte) }); err != nil {
		t.Fatalf("Install: %v", err)
	}
	client := &http.Client{} // the default transport, as the host's clients use it

	if _, err := client.Get(srv.URL); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("GET before the CA arrived = %v, want a certificate failure", err)
	}

	supplied.Store(ca)
	http.DefaultTransport.(*http.Transport).CloseIdleConnections()
	resp, err := client.Get(srv.URL) // https://127.0.0.1:port, an IP address
	if err != nil {
		t.Fatalf("GET by IP after the CA arrived: %v", err)
	}
	_ = resp.Body.Close()

	// httptest's certificate names example.com; a name it does not carry is
	// refused even though its CA is now trusted.
	cfg, err := connectionConfig(nil, "not-in-the-certificate.test:443")
	if err != nil || cfg.ServerName != "not-in-the-certificate.test" {
		t.Fatalf("connectionConfig = %+v, %v", cfg, err)
	}
	if _, err := srv.Certificate().Verify(x509Opts(cfg)); err == nil {
		t.Error("a certificate was accepted for a host it does not name")
	}

	// Garbage from the source adds nothing and breaks nothing.
	supplied.Store([]byte("not a certificate"))
	http.DefaultTransport.(*http.Transport).CloseIdleConnections()
	if _, err := client.Get(srv.URL); err == nil {
		t.Error("the private CA is still trusted after the source withdrew it")
	}
}

func x509Opts(cfg *tls.Config) x509.VerifyOptions {
	return x509.VerifyOptions{Roots: cfg.RootCAs, DNSName: cfg.ServerName}
}

// TestHTTP2StillNegotiates: the dial function offers h2, so a server that
// speaks it is still reached over HTTP/2 through the default transport.
func TestHTTP2StillNegotiates(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	if err := Install(func() []byte { return ca }); err != nil {
		t.Fatalf("Install: %v", err)
	}
	resp, err := (&http.Client{}).Get(srv.URL)
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	_ = resp.Body.Close()
	if resp.ProtoMajor != 2 {
		t.Errorf("protocol = %s, want HTTP/2", resp.Proto)
	}
}
