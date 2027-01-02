package app

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/db"
)

// TestEmptyMesnadaHostListensOnLoopbackOnly builds a whole app with the empty
// host that saved configuration files carry. The listener has no token, so it
// must not answer on the machine's network addresses.
func TestEmptyMesnadaHostListensOnLoopbackOnly(t *testing.T) {
	root := t.TempDir()
	home, proj := filepath.Join(root, "home"), filepath.Join(root, "proj")
	for _, d := range []string{home, proj} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv(config.EnvTrustProject, "1")
	for _, v := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME"} {
		t.Setenv(v, filepath.Join(home, v))
	}
	raw := fmt.Sprintf(`{"data":{"directory":%q},"mesnada":{"enabled":true,"server":{"host":"","port":39873}}}`, filepath.Join(root, "data"))
	if err := os.WriteFile(filepath.Join(proj, ".pando.json"), []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(proj)
	config.ResetForTests()
	t.Cleanup(config.ResetForTests)
	if _, err := config.Load(proj, false, ""); err != nil {
		t.Fatal(err)
	}
	conn, err := db.Connect()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a, err := New(ctx, conn, AppOptions{DBQuerier: db.New(conn), SkipStartupIndexing: true, SkipLSP: true, StartupMode: "test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Shutdown)

	port := fmt.Sprint(config.Get().Mesnada.Server.Port)
	answers := func(ip string) bool {
		c, err := net.DialTimeout("tcp", net.JoinHostPort(ip, port), time.Second)
		if err == nil {
			c.Close()
		}
		return err == nil
	}
	for deadline := time.Now().Add(10 * time.Second); !answers("127.0.0.1"); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the embedded server did not start")
		}
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	for _, addr := range addrs {
		if ip, ok := addr.(*net.IPNet); ok && ip.IP.IsGlobalUnicast() && ip.IP.To4() != nil && answers(ip.IP.String()) {
			t.Errorf("the embedded server answers on %s", ip.IP)
		}
	}
}
