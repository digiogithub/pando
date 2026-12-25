package agentd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"
)

// PeerHost is the Pando side of a MailPeer: whether the instance is working, and
// how a message enters a chat session.
type PeerHost interface {
	// Busy reports whether the instance is working (any run active). It
	// drives external_status and holds deliveries back.
	Busy() bool
	// Deliver injects m into the instance's session as a new turn. It returns
	// ErrDeliverLater when it cannot do so now (busy, no session yet); the
	// message stays queued and is offered again later. Any other error counts
	// as a failed delivery.
	Deliver(ctx context.Context, m Message) error
}

// ErrDeliverLater is returned by PeerHost.Deliver when the message must wait.
var ErrDeliverLater = errors.New("agentd: deliver later")

// Errors returned by MailPeer.Run when the peer cannot or must not run.
var (
	// ErrNoExternal: the daemon does not announce the "external" feature
	// (agentd < v0.27.0); Pando keeps the daemon's delivery.
	ErrNoExternal = errors.New("agentd: the daemon has no external sessions (feature \"external\"); in-process delivery is off")
	// ErrNotSessionProcess: AGENTD_TOKEN is set but this process is not the
	// agentd session itself (it was started from inside another session), so
	// it must not take that session's mail.
	ErrNotSessionProcess = errors.New("agentd: this process inherited an agentd session's environment but is not that session's process; in-process delivery is off")
	// ErrPeerRemoved: the registration was ended from outside (a human ran
	// external_unregister) or the session was switched back to daemon
	// delivery. The peer stops instead of fighting it.
	ErrPeerRemoved = errors.New("agentd: the peer session was removed or switched back to daemon delivery")
)

// MaxDeliveryFailures is how many failed deliveries of one message are
// tolerated before it is left in the agentd inbox (delivered, unread).
const MaxDeliveryFailures = 3

// PeerOptions configures a MailPeer.
type PeerOptions struct {
	// Client is the daemon client (normally Process()). Required.
	Client *Client
	// Host injects messages. Required.
	Host PeerHost
	// Launched is true when agentd started this process (AGENTD_TOKEN set):
	// the peer switches the session to delivery "self" instead of
	// registering.
	Launched bool
	// Name is the wanted session name for external_register (the daemon
	// numbers it when taken). Cwd must be absolute. Harness defaults to
	// "pando".
	Name    string
	Cwd     string
	Harness string
	// Pid is the registered process (default os.Getpid()).
	Pid int
	// OnRegistered is called after every successful registration or
	// delivery switch with the session name (the tools become available).
	OnRegistered func(name string)
	// Log receives diagnostics (level is "debug", "info" or "warn"). Tokens
	// are never passed to it.
	Log func(level, msg string, kv ...any)

	// Tick is how often the delivery loop looks at the queue and the busy
	// state (default 1s). MinBackoff/MaxBackoff bound reconnect waits
	// (default 1s / 30s). HeartbeatMS is the subscribe heartbeat (default
	// 10000). Tests shorten them.
	Tick        time.Duration
	MinBackoff  time.Duration
	MaxBackoff  time.Duration
	HeartbeatMS int
}

// MailPeer makes one Pando instance an agentd peer that takes its own mail:
//
//   - started by agentd: session_delivery {delivery: self}, so the daemon
//     stops typing or prompting messages into it;
//   - started by hand: external_register, then the token goes to the shared
//     client (SetAuth), so the native tools act as that session.
//
// It then subscribes to the session's mail, fetches the inbox on every
// connect and on mail.queued, and hands each message to the host when the
// instance is idle, marking it read once a turn started. A daemon restart
// (bye, new epoch) registers again; Run unregisters on return.
type MailPeer struct {
	o PeerOptions

	mu         sync.Mutex
	name       string
	epoch      string
	registered bool // external_register succeeded (not Launched)
	gen        int  // bumped by every setup: status is reported again
	queue      []queuedMessage
	seen       map[int64]bool
	wake       chan struct{}
}

type queuedMessage struct {
	msg      Message
	failures int
}

// NewMailPeer builds a peer; Run starts it.
func NewMailPeer(o PeerOptions) *MailPeer {
	if o.Harness == "" {
		o.Harness = "pando"
	}
	if o.Pid == 0 {
		o.Pid = os.Getpid()
	}
	if o.Tick <= 0 {
		o.Tick = time.Second
	}
	if o.MinBackoff <= 0 {
		o.MinBackoff = time.Second
	}
	if o.MaxBackoff <= 0 {
		o.MaxBackoff = 30 * time.Second
	}
	if o.HeartbeatMS <= 0 {
		o.HeartbeatMS = 10000
	}
	if o.Log == nil {
		o.Log = func(string, string, ...any) {}
	}
	return &MailPeer{o: o, seen: map[int64]bool{}, wake: make(chan struct{}, 1)}
}

// Name returns the session name, or "" before the first registration.
func (p *MailPeer) Name() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.name
}

// Pending returns how many messages wait for delivery.
func (p *MailPeer) Pending() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.queue)
}

// Run serves the peer until ctx ends. It returns at once with ErrNoExternal
// when the daemon lacks the feature, with ErrNotSessionProcess when an
// inherited session environment does not belong to this process, or with
// the dial error when the daemon is not reachable; it never dials again in
// those cases. Once set up it reconnects with backoff until ctx ends.
func (p *MailPeer) Run(ctx context.Context) error {
	c := p.o.Client
	info, err := c.Info(ctx)
	if err != nil {
		return err
	}
	if !info.HasFeature(FeatureExternal) {
		return ErrNoExternal
	}
	if err := p.setup(ctx, info.Epoch); err != nil {
		return err
	}

	loopCtx, stopLoop := context.WithCancel(ctx)
	loopDone := make(chan struct{})
	go func() {
		defer close(loopDone)
		p.deliveryLoop(loopCtx)
	}()
	defer func() {
		stopLoop()
		<-loopDone
		p.unregister()
	}()

	backoff := p.o.MinBackoff
	for ctx.Err() == nil {
		connected, err := p.stream(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if errors.Is(err, ErrPeerRemoved) {
			p.o.Log("info", "agentd: peer stopped", "reason", err.Error())
			return err
		}
		if connected {
			backoff = p.o.MinBackoff
		}
		p.o.Log("debug", "agentd: event stream ended, reconnecting", "error", errString(err), "in", backoff.String())
		if !sleepCtx(ctx, backoff) {
			return nil
		}
		backoff = min(backoff*2, p.o.MaxBackoff)

		// A new epoch is a restarted daemon: externals are gone and must
		// register again (new token); a launched session re-asserts "self".
		info, err := c.Info(ctx)
		if err != nil {
			continue
		}
		p.mu.Lock()
		same := info.Epoch == p.epoch
		p.mu.Unlock()
		if !same {
			if err := p.setup(ctx, info.Epoch); err != nil {
				if fatalSetup(err) {
					return err
				}
				p.o.Log("warn", "agentd: re-registration failed", "error", err.Error())
			}
		}
	}
	return nil
}

// fatalSetup reports whether a setup error must stop the peer rather than be
// retried after a backoff (rate limit, daemon restarting).
func fatalSetup(err error) bool {
	switch CodeOf(err) {
	case CodeForbidden, CodeInvalid, CodeExists:
		return true
	}
	return errors.Is(err, ErrNotSessionProcess)
}

// setup registers the instance (external) or switches its session to
// delivery "self" (launched), and records name and epoch.
func (p *MailPeer) setup(ctx context.Context, epoch string) error {
	c := p.o.Client
	var name string
	if p.o.Launched {
		self, err := c.Self(ctx)
		if err != nil {
			return err
		}
		if err := p.checkOwnSession(ctx, self); err != nil {
			return err
		}
		res, err := c.SessionDelivery(ctx, SessionDeliveryArgs{Delivery: DeliverySelf})
		if err != nil {
			return err
		}
		name = res.Name
		if name == "" {
			name = self
		}
	} else {
		res, err := c.ExternalRegister(ctx, ExternalRegisterArgs{
			Name: p.o.Name, Pid: p.o.Pid, Cwd: p.o.Cwd, Harness: p.o.Harness,
		})
		if err != nil {
			return err
		}
		c.SetAuth(&Auth{ID: res.Name, Token: res.Token})
		SetRegistered(true)
		name = res.Name
		if res.Epoch != "" {
			epoch = res.Epoch
		}
	}
	p.mu.Lock()
	p.name, p.epoch = name, epoch
	p.registered = !p.o.Launched
	p.gen++
	// Ids already handed over stay seen and the queue is kept: the inbox
	// fetched on the next connect only adds what is new.
	p.mu.Unlock()
	p.o.Log("info", "agentd: peer ready", "name", name, "launched", p.o.Launched)
	if p.o.OnRegistered != nil {
		p.o.OnRegistered(name)
	}
	return nil
}

// checkOwnSession refuses to take the mail of a session whose process is not
// this one: a Pando started from inside another agent's session (a bash tool,
// a project child of a Pando that agentd started) inherits AGENTD_TOKEN but is
// not that session. agentd execs the harness command directly, so the
// session's pid is Pando's own; a wrapper that does not exec Pando keeps the
// daemon's delivery (safe fallback).
func (p *MailPeer) checkOwnSession(ctx context.Context, self string) error {
	sessions, err := p.o.Client.Sessions(ctx)
	if err != nil {
		return err
	}
	for _, s := range sessions {
		if s.Name != self {
			continue
		}
		if s.Pid == p.o.Pid {
			return nil
		}
		return ErrNotSessionProcess
	}
	return ErrNotSessionProcess
}

// stream subscribes to the session's mail and session events and serves them
// until the stream ends. connected reports whether the subscription was
// accepted (resets the backoff).
func (p *MailPeer) stream(ctx context.Context) (connected bool, err error) {
	p.mu.Lock()
	name, epoch := p.name, p.epoch
	p.mu.Unlock()
	s, err := p.o.Client.Subscribe(ctx, SubscribeArgs{
		Sessions:    []string{name},
		Kinds:       []string{KindMail, KindSession},
		HeartbeatMS: p.o.HeartbeatMS,
	})
	if err != nil {
		return false, err
	}
	defer s.Close()
	if s.Result.Epoch != "" && epoch != "" && s.Result.Epoch != epoch {
		// The daemon restarted between setup and subscribe.
		return true, fmt.Errorf("agentd: epoch changed (%s -> %s)", epoch, s.Result.Epoch)
	}
	// Mail queued while nobody listened.
	p.fetchInbox(ctx)
	for {
		ev, err := s.Next()
		if err != nil {
			return true, err
		}
		switch ev.Kind {
		case EvHello:
			var h HelloData
			if ev.Decode(&h) == nil && h.Epoch != "" && epoch != "" && h.Epoch != epoch {
				return true, fmt.Errorf("agentd: epoch changed (%s -> %s)", epoch, h.Epoch)
			}
		case EvResync:
			p.fetchInbox(ctx)
		case EvMailQueued:
			var m MailEventData
			_ = ev.Decode(&m)
			if ev.Session == name || m.To == name {
				p.fetchInbox(ctx)
			}
		case EvSessionExited, EvSessionRemoved:
			if ev.Session != name {
				continue
			}
			if p.o.Launched {
				// The session ended: this process is going away too.
				return true, ErrPeerRemoved
			}
			var x ExitedData
			if ev.Kind == EvSessionExited && ev.Decode(&x) == nil && x.ExitCode == 0 {
				// external_unregister from outside: do not register again.
				p.mu.Lock()
				p.registered = false
				p.mu.Unlock()
				SetRegistered(false)
				return true, ErrPeerRemoved
			}
		case EvSessionDelivery:
			if ev.Session != name {
				continue
			}
			var d SessionDeliveryData
			if ev.Decode(&d) == nil && d.Delivery == DeliveryDaemon {
				// A human switched the daemon's delivery back on: two
				// deliveries would duplicate every message.
				return true, ErrPeerRemoved
			}
		}
	}
}

// fetchInbox lists the unread messages and queues the new ones.
func (p *MailPeer) fetchInbox(ctx context.Context) {
	res, err := p.o.Client.Inbox(ctx, InboxArgs{})
	if err != nil {
		p.o.Log("warn", "agentd: inbox failed", "error", err.Error())
		return
	}
	p.mu.Lock()
	name := p.name
	added := 0
	for _, m := range res.Messages {
		if p.seen[m.ID] || (m.Recipient != "" && name != "" && m.Recipient != name) {
			continue
		}
		p.seen[m.ID] = true
		p.queue = append(p.queue, queuedMessage{msg: m})
		added++
	}
	p.mu.Unlock()
	if added > 0 {
		p.o.Log("info", "agentd: messages queued for delivery", "count", added)
		select {
		case p.wake <- struct{}{}:
		default:
		}
	}
}

// statusRetryAfter spaces out retries of a failed status report.
const statusRetryAfter = 10 * time.Second

// deliveryLoop reports the busy state (external sessions) and hands queued
// messages to the host one at a time while the instance is idle.
func (p *MailPeer) deliveryLoop(ctx context.Context) {
	t := time.NewTicker(p.o.Tick)
	defer t.Stop()
	reported, reportedGen := "", -1
	var failedAt time.Time
	for {
		status := StatusIdle
		if p.o.Host.Busy() {
			status = StatusWorking
		}
		p.mu.Lock()
		external, gen := p.registered, p.gen
		p.mu.Unlock()
		if external && (status != reported || gen != reportedGen) && time.Since(failedAt) >= statusRetryAfter {
			if _, err := p.o.Client.ExternalStatus(ctx, status, ""); err == nil {
				reported, reportedGen, failedAt = status, gen, time.Time{}
			} else if ctx.Err() == nil {
				failedAt = time.Now()
				p.o.Log("debug", "agentd: external_status failed", "error", err.Error())
			}
		}
		if status == StatusIdle {
			p.deliverOne(ctx)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-p.wake:
		}
	}
}

// deliverOne offers the oldest queued message to the host.
func (p *MailPeer) deliverOne(ctx context.Context) {
	p.mu.Lock()
	if len(p.queue) == 0 {
		p.mu.Unlock()
		return
	}
	q := p.queue[0]
	p.mu.Unlock()

	err := p.o.Host.Deliver(ctx, q.msg)
	switch {
	case errors.Is(err, ErrDeliverLater):
		return
	case err != nil:
		q.failures++
		p.o.Log("warn", "agentd: delivery failed", "id", q.msg.ID, "attempt", q.failures, "error", err.Error())
		p.mu.Lock()
		if len(p.queue) > 0 && p.queue[0].msg.ID == q.msg.ID {
			if q.failures >= MaxDeliveryFailures {
				p.queue = p.queue[1:]
			} else {
				p.queue[0].failures = q.failures
			}
		}
		p.mu.Unlock()
		return
	}
	p.mu.Lock()
	if len(p.queue) > 0 && p.queue[0].msg.ID == q.msg.ID {
		p.queue = p.queue[1:]
	}
	p.mu.Unlock()
	if _, err := p.o.Client.Read(ctx, q.msg.ID); err != nil && ctx.Err() == nil {
		p.o.Log("warn", "agentd: marking a delivered message read failed", "id", q.msg.ID, "error", err.Error())
	}
	p.o.Log("info", "agentd: message delivered", "id", q.msg.ID, "from", q.msg.Sender)
}

// unregister ends an external registration on shutdown (best effort, short
// timeout: the daemon also drops it when the process exits).
func (p *MailPeer) unregister() {
	p.mu.Lock()
	registered := p.registered
	p.registered = false
	p.mu.Unlock()
	if !registered {
		return
	}
	SetRegistered(false)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := p.o.Client.ExternalUnregister(ctx); err != nil {
		p.o.Log("debug", "agentd: external_unregister failed", "error", err.Error())
	}
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
