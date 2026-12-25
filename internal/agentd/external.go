package agentd

import (
	"context"
	"path/filepath"
	"strings"
	"sync/atomic"
)

// External sessions (agentd internal/proto/external.go, feature "external",
// agentd >= v0.27.0). A process of the user that agentd did not start
// registers as a peer session with external_register: it gets a name and a
// token like a session started with run, has no terminal, and takes its mail
// itself (subscribe to mail.queued, then inbox). session_delivery switches the
// daemon's own delivery off ("self") for a session agentd did start, so a
// harness that reads its own mailbox does not get every message twice.

// Op names of external sessions (agentd proto.OpExternal*, OpSessionDelivery).
const (
	OpExternalRegister   = "external_register"
	OpExternalUnregister = "external_unregister"
	OpExternalStatus     = "external_status"
	OpSessionDelivery    = "session_delivery"
)

// Delivery modes (agentd proto.Delivery*).
const (
	// DeliveryDaemon: the daemon types queued messages into the session (or
	// sends them as an ACP prompt). The default.
	DeliveryDaemon = "daemon"
	// DeliverySelf: the daemon leaves queued messages queued; the session
	// takes them with inbox. Always the mode of an external session.
	DeliverySelf = "self"
)

// RunModeExternal is SessionInfo.Mode of an external session.
const RunModeExternal = "external"

// External session statuses accepted by external_status.
const (
	StatusIdle    = "idle"
	StatusWorking = "working"
	StatusWaiting = "waiting"
)

// MaxExternalReasonLen caps external_status reason (runes).
const MaxExternalReasonLen = 200

// CodeExists is returned by external_register with Exact when the name is
// taken (agentd proto.CodeExists).
const CodeExists = "exists"

// ExternalRegisterArgs are the args of external_register
// (agentd proto.ExternalRegisterArgs). Pid must be the caller or one of its
// ancestors; Cwd must be absolute.
type ExternalRegisterArgs struct {
	Name    string            `json:"name,omitempty"`
	Exact   bool              `json:"exact,omitempty"`
	Pid     int               `json:"pid"`
	Cwd     string            `json:"cwd,omitempty"`
	Harness string            `json:"harness,omitempty"`
	Labels  map[string]string `json:"labels,omitempty"`
}

// ExternalRegisterResult is the registration. Token works like a session's
// AGENTD_TOKEN. It lives in the daemon's memory only: never write it to disk
// or to a log.
type ExternalRegisterResult struct {
	Name     string `json:"name"`
	Token    string `json:"token"`
	Epoch    string `json:"epoch"`
	Pid      int    `json:"pid"`
	Mode     string `json:"mode"`
	Delivery string `json:"delivery"`
}

type externalUnregisterArgs struct {
	Name string `json:"name,omitempty"`
}

type externalUnregisterResult struct {
	Name string `json:"name"`
}

type externalStatusArgs struct {
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
}

// ExternalStatusResult answers external_status.
type ExternalStatusResult struct {
	Status   string `json:"status"`
	Revision uint64 `json:"revision"`
}

// SessionDeliveryArgs are the args of session_delivery. A session sets its
// own mode with Name empty.
type SessionDeliveryArgs struct {
	Name     string `json:"name,omitempty"`
	Delivery string `json:"delivery"`
}

// SessionDeliveryResult is the mode now in force.
type SessionDeliveryResult struct {
	Name     string `json:"name"`
	Delivery string `json:"delivery"`
}

// ExternalRegister registers a process (a.Pid) as an external session. Only a
// process outside agentd sessions may call it. The caller installs the
// returned token with SetAuth.
func (c *Client) ExternalRegister(ctx context.Context, a ExternalRegisterArgs) (ExternalRegisterResult, error) {
	var r ExternalRegisterResult
	err := c.Call(ctx, OpExternalRegister, a, &r)
	return r, err
}

// ExternalUnregister ends this process's external session (the daemon also
// removes it about a second after the process exits).
func (c *Client) ExternalUnregister(ctx context.Context) (string, error) {
	var r externalUnregisterResult
	err := c.Call(ctx, OpExternalUnregister, externalUnregisterArgs{}, &r)
	return r.Name, err
}

// ExternalStatus reports this external session's status (idle, working or
// waiting) with an optional reason (<= MaxExternalReasonLen runes).
func (c *Client) ExternalStatus(ctx context.Context, status, reason string) (ExternalStatusResult, error) {
	var r ExternalStatusResult
	if rs := []rune(reason); len(rs) > MaxExternalReasonLen {
		reason = string(rs[:MaxExternalReasonLen])
	}
	err := c.Call(ctx, OpExternalStatus, externalStatusArgs{Status: status, Reason: reason}, &r)
	return r, err
}

// SessionDelivery sets the delivery mode of the calling session (a.Name
// empty) or, for a human caller, of the named session.
func (c *Client) SessionDelivery(ctx context.Context, a SessionDeliveryArgs) (SessionDeliveryResult, error) {
	var r SessionDeliveryResult
	err := c.Call(ctx, OpSessionDelivery, a, &r)
	return r, err
}

// ---- process-wide client ----

var (
	processClient     atomic.Pointer[Client]
	processRegistered atomic.Bool
)

// Process returns the process-wide agentd client: one agentd peer per Pando
// instance. It is built from the environment (FromEnv) on first use. The
// messaging tools and the peer service (MailPeer) share it, so the token
// external_register hands out reaches the tools through SetAuth.
func Process() *Client {
	if c := processClient.Load(); c != nil {
		return c
	}
	processClient.CompareAndSwap(nil, FromEnv())
	return processClient.Load()
}

// SetProcess replaces the process-wide client (tests, or a host that builds
// its own). Nil goes back to building it from the environment.
func SetProcess(c *Client) { processClient.Store(c) }

// SetRegistered records whether this process is registered as an external
// agentd session (MailPeer sets it). Registered processes get the native
// messaging tools like processes agentd started.
func SetRegistered(v bool) { processRegistered.Store(v) }

// Registered reports whether this process registered itself as an external
// agentd session.
func Registered() bool { return processRegistered.Load() }

// IsPeer reports whether this process is an agentd peer: started by agentd
// (InSession) or registered as an external session.
func IsPeer() bool { return InSession() || Registered() }

// PeerName is the session name a hand-started instance asks for:
// <harness>@<base of cwd>, reduced to the characters agentd accepts in a name
// ([a-zA-Z0-9._@-]).
func PeerName(harness, cwd string) string {
	if harness == "" {
		harness = "pando"
	}
	base := filepath.Base(filepath.Clean(cwd))
	var b strings.Builder
	for _, r := range base {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	label := strings.Trim(b.String(), "-.")
	if cwd == "" || label == "" {
		label = "instance"
	}
	return harness + "@" + label
}
