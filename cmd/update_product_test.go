package cmd

import (
	"testing"

	"github.com/digiogithub/pando/pkg/product"
)

func TestUpdateRefusesForAnotherProduct(t *testing.T) {
	t.Cleanup(product.SetForTesting(product.Identity{Name: "acme", UpdateMessage: "Ask Acme IT."}))
	for _, args := range [][]string{nil, {"v1.2.3"}} {
		if err := updateCmd.RunE(updateCmd, args); err == nil || err.Error() != "Ask Acme IT." {
			t.Errorf("update %v: %v", args, err)
		}
	}
}
