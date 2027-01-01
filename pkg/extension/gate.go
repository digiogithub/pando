package extension

import (
	"errors"
	"fmt"
)

// Start-up gate capability: how an extension keeps the host closed until it
// says the installation may be used.
//
// Some installations are usable only after something outside the host has
// happened: a person has signed in to an identity service, a licence has been
// verified, an administrator has approved the device. An extension that owns
// that step can declare the host closed until it is done. While the gate is
// closed the host refuses to start a model run, to call a model provider or an
// embedder, to serve the API routes that open sessions, run tools or reach
// files, to run a tool for an MCP client, to start a delegated or scheduled
// task and to serve the model routes of the LLM proxy. It answers with a
// machine-readable reason a frontend can show.
//
// A gate that closes again ends what is in flight within about a second: runs,
// tasks, tool calls, API requests and streams, terminals and proxy requests.
// Tasks still waiting for their turn stay pending and start when it opens.
//
// Out of its scope are the surfaces that only show what is already on this
// machine: loading an old session over ACP, and the session and message lists of
// the inter-process socket.
//
// What the gate is: a policy for this process. It stops the surfaces of this
// host (the HTTP API, the agent loop, the model providers) from doing work
// while the installation is not entitled to. It is not a security boundary
// against someone who runs the binary with their own tools; protecting a
// resource from such a person belongs to the service that owns the resource.
//
// What the gate is not: a place for sign-in itself. The extension's own HTTP
// routes (under /api/ext/), its commands and the status route stay available
// while the gate is closed, so the step that opens the gate can run.

// GateState is the answer of a [StartupGateProvider].
type GateState struct {
	// Ready is true when the extension has no objection to the host being used.
	Ready bool `json:"ready"`
	// Reason is a stable, machine-readable code for why the gate is closed, for
	// example "signin_required". Frontends branch on it; it is never shown
	// as is. Empty when Ready.
	Reason string `json:"reason,omitempty"`
	// Title and Message say what is wanted, in the user's language when the
	// extension knows it. They are shown to a person.
	Title   string `json:"title,omitempty"`
	Message string `json:"message,omitempty"`
	// Link is where the person can complete the step, when there is one (a
	// verification URL). Optional.
	Link string `json:"link,omitempty"`
	// Action is a button the frontend shows to start the step, when the step has
	// to be started (request a sign-in code, for example). Optional.
	Action *GateAction `json:"action,omitempty"`
}

// GateAction is a step the extension lets the frontend start while the gate is
// closed. The frontend sends a POST to Route and then asks the gate again; what
// the step returns reaches the person through the gate's next Message and Link.
type GateAction struct {
	// Label is the button text, in the user's language when the extension
	// knows it.
	Label string `json:"label"`
	// Route is the API path to POST to. It must be one of the extension's own
	// routes (under /api/ext/): the host drops an action that points anywhere
	// else, because those are the only routes that stay open while the gate is
	// closed.
	Route string `json:"route"`
}

// StartupGateProvider declares that the host must stay closed until the
// extension reports Ready.
//
// StartupGate is asked on every guarded request, run and provider call, so it
// must answer from memory, never do I/O and never block. A call that panics or
// does not return within a short deadline counts as closed with the reason
// "gate_unavailable": a gate that opens when it fails would defeat its purpose.
// That is the opposite of the optional capabilities, where a failing extension
// is ignored, and it is why a gate is declared by implementing this interface
// rather than by configuration.
//
// Load the extension in PhaseConfig. One that loads later is asked only from
// then on, after the host has started its background work.
//
// With several providers the host is open only when every one is Ready; the
// first closed one, in load order, supplies the reason shown. A host with no
// provider is always open, so a build without such an extension behaves exactly
// as before.
type StartupGateProvider interface {
	Extension
	StartupGate() GateState
}

// ErrGateClosed is matched with [errors.Is] against the error a guarded call
// returns while the gate is closed.
var ErrGateClosed = errors.New("start-up gate is closed")

// GateClosedError is returned by guarded calls while the gate is closed. It
// carries the state so a surface can show the title and message instead of a
// generic refusal.
type GateClosedError struct {
	State GateState
}

// Error implements error. The message is meant for a person: it names what is
// wanted when the extension said, and falls back to the reason code.
func (e *GateClosedError) Error() string {
	switch {
	case e.State.Message != "":
		return e.State.Message
	case e.State.Title != "":
		return e.State.Title
	case e.State.Reason != "":
		return fmt.Sprintf("%s: %s", ErrGateClosed, e.State.Reason)
	}
	return ErrGateClosed.Error()
}

// Is reports a match with [ErrGateClosed].
func (e *GateClosedError) Is(target error) bool { return target == ErrGateClosed }
