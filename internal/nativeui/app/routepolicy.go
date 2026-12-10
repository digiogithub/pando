package app

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/digiogithub/pando/internal/nativeui/client"
)

// Hidden routes of the UI policy (CORE-14).
//
// The sidebar asks on every frame whether an area's route is hidden, so the
// answer comes from a per-context cache that is refreshed in the background at
// most every routePolicyTTL. The policy can change while the app runs (an
// enrolment completing), which is why it is re-read rather than fetched once.

// routePolicyTTL bounds how stale the cached route list may be.
const routePolicyTTL = 5 * time.Second

// routePolicy is one context's cached hidden-route list.
type routePolicy struct {
	mu        sync.Mutex
	routes    []string
	fetchedAt time.Time
	fetching  bool
}

// routePolicies holds the cache per context: a project workspace's child
// context talks to another server and has its own policy.
var routePolicies sync.Map // *Context -> *routePolicy

// RouteHidden reports whether the UI policy hides a route ("/logs"). It never
// blocks: a stale cache schedules a refresh and answers from what it has, and
// a context with no client (tests, start-up) hides nothing.
func (a *Context) RouteHidden(route string) bool {
	v, _ := routePolicies.LoadOrStore(a, &routePolicy{})
	st := v.(*routePolicy)

	st.mu.Lock()
	routes := st.routes
	refresh := a.Client != nil && !st.fetching && time.Since(st.fetchedAt) > routePolicyTTL
	if refresh {
		st.fetching = true
	}
	st.mu.Unlock()

	if refresh {
		a.Go(func(ctx context.Context) {
			pol, err := a.Client.UIPolicy(ctx)
			st.mu.Lock()
			st.fetching = false
			st.fetchedAt = time.Now()
			changed := err == nil && !slices.Equal(st.routes, pol.HiddenRoutes)
			if err == nil {
				st.routes = pol.HiddenRoutes
			}
			st.mu.Unlock()
			if changed {
				a.Invalidate()
			}
		})
	}
	return client.RouteHidden(routes, route)
}
