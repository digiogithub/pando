package agui

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestNoTokenOnlyOnThisMachine: with RequireToken off in the config file, the
// network still needs the token. `agui-serve --no-token` does not set
// NetworkToken and stays open.
func TestNoTokenOnlyOnThisMachine(t *testing.T) {
	for _, c := range []struct {
		name         string
		networkToken bool
		localAddr    string
		token        string
		want         bool
	}{
		{"this machine", true, "127.0.0.1", "", true},
		{"this machine, IPv6", true, "::1", "", true},
		{"network", true, "192.168.1.5", "", false},
		{"network with the token", true, "192.168.1.5", "tok", true},
		{"unknown address", true, "", "", false},
		{"explicit --no-token", false, "192.168.1.5", "", true},
	} {
		r := &Runtime{cfg: Config{NetworkToken: c.networkToken}, deps: Deps{Token: "tok"}}
		req := httptest.NewRequest(http.MethodGet, "/api/v1/agui/info", nil)
		if c.localAddr != "" {
			req = req.WithContext(context.WithValue(req.Context(), http.LocalAddrContextKey,
				net.Addr(&net.TCPAddr{IP: net.ParseIP(c.localAddr), Port: 1})))
		}
		if c.token != "" {
			req.Header.Set("Authorization", "Bearer "+c.token)
		}
		if got := r.authorize(httptest.NewRecorder(), req); got != c.want {
			t.Errorf("%s: authorized = %v, want %v", c.name, got, c.want)
		}
	}
}
