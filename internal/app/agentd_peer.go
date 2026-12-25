package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/digiogithub/pando/internal/agentd"
	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/agent"
	"github.com/digiogithub/pando/internal/logging"
	"github.com/digiogithub/pando/internal/mesnada/depth"
	"github.com/digiogithub/pando/internal/pubsub"
	"github.com/digiogithub/pando/internal/session"
)

// agentdPeerModes are the startup modes of an interactive Pando instance: the
// ones that become an agentd peer. One-shot runs (-p, --goal), the cronjob
// runner, the MCP server and the AG-UI server never do.
var agentdPeerModes = map[string]bool{
	"tui": true, "acp": true, "serve": true, "app": true, "desktop": true, "project-child": true,
}

// agentdPeerService is this instance's agentd peer (see agentd.MailPeer): the
// process takes its own mail and injects each message into its chat session.
type agentdPeerService struct {
	cancel context.CancelFunc
	done   chan struct{}

	mu sync.Mutex
	// target is the session messages go to: the top-level session this
	// process last created or ran a turn in.
	target string
	// waitingLogged avoids logging "no session yet" on every tick.
	waitingLogged bool
}

// shouldStartAgentdPeer decides from the startup options alone whether this
// process may become an agentd peer.
func shouldStartAgentdPeer(opt AppOptions) bool {
	if !config.AgentdEnabled() || !agentdPeerModes[opt.StartupMode] || opt.NonInteractive {
		return false
	}
	// Delegated subagents (cold CLI/ACP subprocesses) are not instances of
	// their own: their parent is the peer.
	if depth.FromEnv() > 0 {
		return false
	}
	if agentd.InSession() {
		// A project child inherits the environment of a parent agentd
		// started: the parent is that session, not the child.
		return opt.ChildParentInstanceID == ""
	}
	return config.AgentdRegisterExternal()
}

// startAgentdPeer makes this instance an agentd peer when the daemon is
// reachable and serves external sessions: one peer per instance (per Pando
// process). Started by agentd, it switches its session to delivery "self";
// started by hand, it registers as pando@<project>. Without the daemon or
// without the feature nothing changes (no reception for a hand-started
// Pando, daemon delivery for an agentd session).
func (app *App) startAgentdPeer(ctx context.Context, opt AppOptions) {
	if !shouldStartAgentdPeer(opt) || app.CoderAgent == nil {
		return
	}
	runner, ok := app.CoderAgent.(agent.NoticeRunner)
	if !ok {
		return
	}
	client := agentd.Process()
	// Cheap reachability check: no daemon socket, no dial.
	if _, err := os.Stat(client.Socket); err != nil {
		logging.Debug("agentd: no daemon socket, not a peer", "socket", client.Socket)
		return
	}
	cwd, _ := os.Getwd()
	if cfg := config.Get(); cfg != nil && cfg.WorkingDir != "" {
		cwd = cfg.WorkingDir
	}
	if abs, err := filepath.Abs(cwd); err == nil {
		cwd = abs
	}

	peerCtx, cancel := context.WithCancel(ctx)
	svc := &agentdPeerService{cancel: cancel, done: make(chan struct{})}
	app.agentdPeer = svc
	svc.trackSessions(peerCtx, app)

	launched := agentd.InSession()
	host := &agentdPeerHost{
		agent:         peerAgent{Service: app.CoderAgent, NoticeRunner: runner},
		resumers:      app.ResumeHandlers,
		busyElsewhere: app.SessionBusyElsewhere,
		svc:           svc,
	}
	if app.Sessions != nil {
		sessions := app.Sessions
		host.sessionExists = func(ctx context.Context, id string) bool {
			_, err := sessions.Get(ctx, id)
			return err == nil
		}
	}
	peer := agentd.NewMailPeer(agentd.PeerOptions{
		Client:   client,
		Host:     host,
		Launched: launched,
		Name:     agentd.PeerName("pando", cwd),
		Cwd:      cwd,
		Harness:  "pando",
		OnRegistered: func(name string) {
			logging.Info("agentd: this Pando is the agentd peer "+name, "launched", launched)
			if !launched {
				// The native tools exist from now on.
				app.RefreshAgentTools()
			}
		},
		Log: func(level, msg string, kv ...any) {
			switch level {
			case "warn":
				logging.Warn(msg, kv...)
			case "info":
				logging.Info(msg, kv...)
			default:
				logging.Debug(msg, kv...)
			}
		},
	})
	go func() {
		defer close(svc.done)
		defer logging.RecoverPanic("agentd-peer", nil)
		err := peer.Run(peerCtx)
		switch {
		case err == nil:
		case errors.Is(err, agentd.ErrNoExternal), errors.Is(err, agentd.ErrNotSessionProcess):
			logging.Info(err.Error())
		case errors.Is(err, agentd.ErrPeerRemoved):
			logging.Info("agentd: in-process delivery stopped", "reason", err.Error())
		default:
			logging.Warn("agentd: peer stopped", "error", err)
		}
	}()
}

// stopAgentdPeer ends the peer: the registration is removed (external) and
// queued messages stay in the agentd inbox.
func (app *App) stopAgentdPeer() {
	svc := app.agentdPeer
	if svc == nil {
		return
	}
	app.agentdPeer = nil
	svc.cancel()
	select {
	case <-svc.done:
	case <-time.After(3 * time.Second):
		logging.Warn("agentd: peer did not stop in time")
	}
}

// trackSessions follows which session this process works in: sessions it
// creates and sessions the coder agent runs. Child sessions (subagent tasks,
// titles) never become the target.
func (s *agentdPeerService) trackSessions(ctx context.Context, app *App) {
	if app.Sessions != nil {
		events := app.Sessions.Subscribe(ctx)
		go func() {
			for ev := range events {
				s.onSessionEvent(ev)
			}
		}()
	}
	if app.CoderAgent != nil {
		events := app.CoderAgent.Subscribe(ctx)
		go func() {
			for ev := range events {
				if id := ev.Payload.SessionID; id != "" {
					s.setTarget(id)
				}
			}
		}()
	}
}

func (s *agentdPeerService) onSessionEvent(ev pubsub.Event[session.Session]) {
	switch ev.Type {
	case pubsub.CreatedEvent:
		if ev.Payload.ParentSessionID == "" && ev.Payload.ID != "" {
			s.setTarget(ev.Payload.ID)
		}
	case pubsub.DeletedEvent:
		s.mu.Lock()
		if s.target == ev.Payload.ID {
			s.target = ""
		}
		s.mu.Unlock()
	}
}

func (s *agentdPeerService) setTarget(id string) {
	s.mu.Lock()
	s.target = id
	s.mu.Unlock()
}

func (s *agentdPeerService) currentTarget() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.target
}

// peerAgentRunner is the part of the coder agent the peer host uses.
type peerAgentRunner interface {
	IsBusy() bool
	IsSessionBusy(sessionID string) bool
	agent.NoticeRunner
}

// peerAgent joins the coder agent and its NoticeRunner side.
type peerAgent struct {
	agent.Service
	agent.NoticeRunner
}

// agentdPeerHost delivers agentd messages into the instance's session.
type agentdPeerHost struct {
	agent         peerAgentRunner
	resumers      *agent.ResumeRegistry
	busyElsewhere func(sessionID string) bool
	sessionExists func(ctx context.Context, sessionID string) bool // nil = always
	svc           *agentdPeerService
}

// Busy implements agentd.PeerHost: any run of the coder agent.
func (h *agentdPeerHost) Busy() bool { return h.agent.IsBusy() }

// Deliver implements agentd.PeerHost. The message starts a new turn in the
// target session through the same path as a session cron fire: the surface
// that owns the session (ACP client, WebUI) takes the run through the resume
// registry and streams it live; with no owner (TUI) it is started here and
// its events reach the UI through the agent's broker. With no session yet
// the message waits (it stays in the agentd inbox as delivered).
func (h *agentdPeerHost) Deliver(ctx context.Context, m agentd.Message) error {
	target := h.svc.currentTarget()
	if target == "" {
		h.svc.mu.Lock()
		if !h.svc.waitingLogged {
			h.svc.waitingLogged = true
			logging.Info("agentd: a message waits until this Pando has a chat session", "id", m.ID)
		}
		h.svc.mu.Unlock()
		return agentd.ErrDeliverLater
	}
	if h.agent.IsSessionOccupied(target) || h.agent.IsSessionBusy(target) || (h.busyElsewhere != nil && h.busyElsewhere(target)) {
		return agentd.ErrDeliverLater
	}
	if h.sessionExists != nil {
		if !h.sessionExists(ctx, target) {
			h.svc.mu.Lock()
			if h.svc.target == target {
				h.svc.target = ""
			}
			h.svc.mu.Unlock()
			return agentd.ErrDeliverLater
		}
	}
	notice := agent.FormatAgentdNotice(m)
	label := fmt.Sprintf("✉ agentd message #%d from %s", m.ID, m.Sender)
	start := func(runCtx context.Context) (<-chan agent.AgentEvent, error) {
		return h.agent.RunNotice(runCtx, target, label, notice)
	}
	var err error
	if taken, offerErr := h.resumers.Offer(target, start); taken {
		err = offerErr
	} else {
		var events <-chan agent.AgentEvent
		if events, err = start(context.WithoutCancel(ctx)); err == nil {
			go func() {
				for range events {
				}
			}()
		}
	}
	if errors.Is(err, agent.ErrSessionBusy) || errors.Is(err, agent.ErrSessionBusyElsewhere) {
		return agentd.ErrDeliverLater
	}
	if err != nil {
		return fmt.Errorf("start agentd message run: %w", err)
	}
	h.svc.mu.Lock()
	h.svc.waitingLogged = false
	h.svc.mu.Unlock()
	return nil
}
