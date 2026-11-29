package ipc

import (
	"path/filepath"
	"testing"

	"github.com/digiogithub/pando/pkg/product"
)

// TestLockFileFollowsProductIdentity keeps the default IPC lock where every
// Pando expects it and moves it with a registered product, so two products
// never contend for one lock.
func TestLockFileFollowsProductIdentity(t *testing.T) {
	restore := product.SetForTesting(product.Identity{})
	defer restore()
	if got, want := lockFilePath("/w"), filepath.Join("/w", ".pando", "ipc.lock"); got != want {
		t.Fatalf("default lock = %s, want %s", got, want)
	}

	product.SetForTesting(product.Identity{Name: "acme-agent"})
	if got, want := lockFilePath("/w"), filepath.Join("/w", ".acme-agent", "ipc.lock"); got != want {
		t.Fatalf("registered lock = %s, want %s", got, want)
	}
}
