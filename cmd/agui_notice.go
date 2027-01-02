package cmd

import (
	"fmt"

	"github.com/digiogithub/pando/internal/config"
)

// printAGUITokenNotice tells whoever starts a server that AG-UI is on without
// its token, which may not have been their choice.
func printAGUITokenNotice() {
	if cfg := config.Get(); cfg != nil && cfg.AGUI.Enabled && !cfg.AGUI.RequireToken {
		fmt.Println("WARNING: AG-UI accepts requests from this machine without a token. If you did not choose this, write RequireToken = true in the [AGUI] section of the config file")
	}
}
