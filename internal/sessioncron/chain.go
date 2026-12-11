package sessioncron

import (
	"context"
	"time"
)

// MaxChainDepth bounds how many scheduled runs may schedule further jobs in a
// row. A job created in a user turn has depth 0; one created by the run that job
// triggered has depth 1, and so on.
const MaxChainDepth = 50

// Chain is the provenance of a scheduled run: how deep in a chain of
// self-scheduled jobs it is and when the root job (created in a user turn)
// expires. Jobs created by that run inherit it, so a chain can neither grow
// without bound nor refresh its lifetime past 7 days from the root.
type Chain struct {
	Depth         int
	RootExpiresAt time.Time
}

type chainKey struct{}

// WithChain marks ctx as belonging to the run a scheduled job started.
func WithChain(ctx context.Context, c Chain) context.Context {
	return context.WithValue(ctx, chainKey{}, c)
}

// ChainFromContext returns the chain of the scheduled run ctx belongs to, or
// nil in a normal (user) turn.
func ChainFromContext(ctx context.Context) *Chain {
	c, ok := ctx.Value(chainKey{}).(Chain)
	if !ok {
		return nil
	}
	return &c
}
