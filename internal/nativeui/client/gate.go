package client

import (
	"context"
	"fmt"
	"net/url"
	"strings"
)

// The start-up gate (CORE-27): an extension can keep the host closed until it
// says the installation may be used, for example until a person has signed in.
// While it is closed the host refuses everything but a short allowlist, and the
// desktop shows a screen instead of the application.

// PathGateStatus is GET /api/v1/gate/status, which stays open while the gate is
// closed.
const PathGateStatus = "/api/v1/gate/status"

// extRoutePrefix is the only prefix of routes that stay open while the gate is
// closed, and so the only one a gate action may point at.
const extRoutePrefix = "/api/ext/"

// GateAction is a step the extension lets the desktop start while the gate is
// closed: a POST to one of the extension's own routes.
type GateAction struct {
	Label string `json:"label"`
	Route string `json:"route"`
}

// GateState is the answer of GET /api/v1/gate/status. A host with no gate
// answers ready.
type GateState struct {
	Ready bool `json:"ready"`
	// Reason is a stable, machine-readable code for why the gate is closed.
	Reason  string `json:"reason"`
	Title   string `json:"title"`
	Message string `json:"message"`
	// Link is where the person completes the step, when there is one.
	Link   string      `json:"link"`
	Action *GateAction `json:"action"`
}

// GateStatus reads the gate state.
func (c *Client) GateStatus(ctx context.Context) (GateState, error) {
	var s GateState
	err := c.Get(ctx, PathGateStatus, &s)
	return s, err
}

// RunGateAction starts the step a closed gate offers. Only the extension's own
// routes are open while the gate is closed, so anything else is refused here.
func (c *Client) RunGateAction(ctx context.Context, a GateAction) error {
	if !strings.HasPrefix(a.Route, extRoutePrefix) {
		return fmt.Errorf("pando: gate action %q is not an extension route", a.Route)
	}
	return c.Post(ctx, a.Route, struct{}{}, nil)
}

// SafeGateLink returns link when it is an http or https address and "" for
// anything else. The link comes from an extension and is handed to the
// operating system.
func SafeGateLink(link string) string {
	u, err := url.Parse(link)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return ""
	}
	return u.String()
}
