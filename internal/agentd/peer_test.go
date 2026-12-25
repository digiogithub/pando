package agentd

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Upstream arg shapes of external sessions and subscribe (agentd
// internal/proto/external.go and proto.go), decoded strictly.
type upstreamExternalRegisterArgs struct {
	Name    string            `json:"name,omitempty"`
	Exact   bool              `json:"exact,omitempty"`
	Pid     int               `json:"pid"`
	Cwd     string            `json:"cwd,omitempty"`
	Harness string            `json:"harness,omitempty"`
	Labels  map[string]string `json:"labels,omitempty"`
}

type upstreamExternalUnregisterArgs struct {
	Name string `json:"name,omitempty"`
}

type upstreamExternalStatusArgs struct {
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
}

type upstreamSessionDeliveryArgs struct {
	Name     string `json:"name,omitempty"`
	Delivery string `json:"delivery"`
}

type upstreamSubscribeArgs struct {
	Sessions    []string `json:"sessions,omitempty"`
	Kinds       []string `json:"kinds,omitempty"`
	SinceSeq    uint64   `json:"since_seq,omitempty"`
	Epoch       string   `json:"epoch,omitempty"`
	HeartbeatMS int      `json:"heartbeat_ms,omitempty"`
}

// mailDaemon is a stateful fake agentd: external sessions, delivery modes, a
// mailbox and subscribe streams.
type mailDaemon struct {
	t    *testing.T
	path string
	ln   net.Listener

	mu         sync.Mutex
	epoch      string
	features   []string
	tokens     map[string]string // token -> session name
	launchTok  string            // AGENTD_TOKEN of a launched session
	launchName string
	launchPid  int
	mail       []Message
	nextID     int64
	subs       []chan Event
	ops        []request
	registers  []upstreamExternalRegisterArgs
	deliveries []upstreamSessionDeliveryArgs
	statuses   []string
	reads      []int64
	unregs     int
	errs       []string
}

func newMailDaemon(t *testing.T) *mailDaemon {
	t.Helper()
	dir, err := os.MkdirTemp("", "agentd-peer-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "agentd.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	d := &mailDaemon{t: t, path: path, ln: ln, epoch: "e1", features: []string{FeatureExternal},
		tokens: map[string]string{}, nextID: 1}
	t.Cleanup(func() { _ = ln.Close() })
	t.Cleanup(func() { SetRegistered(false) })
	go d.serve()
	return d
}

func (d *mailDaemon) serve() {
	for {
		conn, err := d.ln.Accept()
		if err != nil {
			return
		}
		go d.handle(conn)
	}
}

func (d *mailDaemon) handle(conn net.Conn) {
	defer conn.Close()
	r := bufio.NewReader(conn)
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			return
		}
		var req request
		if err := json.Unmarshal(line, &req); err != nil {
			return
		}
		d.mu.Lock()
		d.ops = append(d.ops, req)
		d.mu.Unlock()
		if req.Op == OpSubscribe {
			d.subscribe(conn, req)
			return
		}
		resp := d.dispatch(req)
		b, _ := json.Marshal(resp)
		if _, err := conn.Write(append(b, '\n')); err != nil {
			return
		}
	}
}

func (d *mailDaemon) failLocked(req request, err error) response {
	d.errs = append(d.errs, req.Op+": "+err.Error())
	return response{OK: false, Error: "invalid " + req.Op + " args: " + err.Error(), Code: CodeInvalid}
}

// identity resolves the caller like the daemon: a registered or launched
// token is that session, anything else the human.
func (d *mailDaemon) identity(req request) (string, bool) {
	if req.Auth == nil || req.Auth.Token == "" {
		return "human:me", false
	}
	if req.Auth.Token == d.launchTok && d.launchTok != "" {
		return d.launchName, true
	}
	if n, ok := d.tokens[req.Auth.Token]; ok {
		return n, true
	}
	return "human:me", false
}

func (d *mailDaemon) dispatch(req request) response {
	d.mu.Lock()
	defer d.mu.Unlock()
	who, session := d.identity(req)
	switch req.Op {
	case OpInfo:
		return okData(InfoResult{Host: "h", Version: "0.27.0", Pid: 1, Epoch: d.epoch, Features: d.features})
	case OpWhoami:
		return okData(WhoamiResult{Identity: who, Session: session, Via: "token"})
	case OpLs:
		var ss []SessionInfo
		if d.launchName != "" {
			ss = append(ss, SessionInfo{Name: d.launchName, State: "running", Pid: d.launchPid, Profile: "pando"})
		}
		return okData(map[string]any{"sessions": ss})
	case OpExternalRegister:
		var a upstreamExternalRegisterArgs
		if err := strictDecode(req.Args, &a); err != nil {
			return d.failLocked(req, err)
		}
		if session {
			return response{OK: false, Error: "only a process outside sessions may register", Code: CodeForbidden}
		}
		d.registers = append(d.registers, a)
		name := a.Name
		tok := fmt.Sprintf("tok-%s-%d", d.epoch, len(d.registers))
		d.tokens[tok] = name
		return okData(ExternalRegisterResult{Name: name, Token: tok, Epoch: d.epoch, Pid: a.Pid, Mode: RunModeExternal, Delivery: DeliverySelf})
	case OpExternalUnregister:
		var a upstreamExternalUnregisterArgs
		if err := strictDecode(req.Args, &a); err != nil {
			return d.failLocked(req, err)
		}
		d.unregs++
		return okData(map[string]string{"name": who})
	case OpExternalStatus:
		var a upstreamExternalStatusArgs
		if err := strictDecode(req.Args, &a); err != nil {
			return d.failLocked(req, err)
		}
		if !session {
			return response{OK: false, Error: "only the external session itself", Code: CodeForbidden}
		}
		d.statuses = append(d.statuses, a.Status)
		return okData(ExternalStatusResult{Status: a.Status, Revision: uint64(len(d.statuses))})
	case OpSessionDelivery:
		var a upstreamSessionDeliveryArgs
		if err := strictDecode(req.Args, &a); err != nil {
			return d.failLocked(req, err)
		}
		if !session {
			return response{OK: false, Error: "name required", Code: CodeInvalid}
		}
		d.deliveries = append(d.deliveries, a)
		return okData(SessionDeliveryResult{Name: who, Delivery: a.Delivery})
	case OpInbox:
		var a upstreamInboxArgs
		if err := strictDecode(req.Args, &a); err != nil {
			return d.failLocked(req, err)
		}
		var out []Message
		for i := range d.mail {
			m := &d.mail[i]
			if m.Recipient != who || m.State == "read" {
				continue
			}
			m.State = "delivered"
			out = append(out, *m)
		}
		return okData(InboxResult{Messages: out})
	case OpRead:
		var a upstreamReadArgs
		if err := strictDecode(req.Args, &a); err != nil {
			return d.failLocked(req, err)
		}
		for i := range d.mail {
			if d.mail[i].ID == a.ID {
				d.mail[i].State = "read"
				d.reads = append(d.reads, a.ID)
				return okData(d.mail[i])
			}
		}
		return response{OK: false, Error: "message not found", Code: CodeNotFound}
	}
	return response{OK: false, Error: "unknown op " + req.Op, Code: CodeInvalid}
}

func (d *mailDaemon) subscribe(conn net.Conn, req request) {
	var a upstreamSubscribeArgs
	if err := strictDecode(req.Args, &a); err != nil {
		d.mu.Lock()
		resp := d.failLocked(req, err)
		d.mu.Unlock()
		b, _ := json.Marshal(resp)
		_, _ = conn.Write(append(b, '\n'))
		return
	}
	ch := make(chan Event, 64)
	d.mu.Lock()
	epoch := d.epoch
	d.subs = append(d.subs, ch)
	d.mu.Unlock()
	b, _ := json.Marshal(okData(SubscribeResult{Epoch: epoch}))
	_, _ = conn.Write(append(b, '\n'))
	write := func(ev Event) bool {
		b, _ := json.Marshal(ev)
		_, err := conn.Write(append(b, '\n'))
		return err == nil
	}
	if !write(Event{Epoch: epoch, Kind: EvHello, Data: mustJSON(HelloData{Epoch: epoch})}) {
		return
	}
	for ev := range ch {
		if len(a.Sessions) > 0 && ev.Session != "" && ev.Session != a.Sessions[0] && ev.Kind != EvBye {
			continue
		}
		if !write(ev) || ev.Kind == EvBye {
			return
		}
	}
}

func mustJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

func (d *mailDaemon) publishLocked(ev Event) {
	ev.Epoch = d.epoch
	for _, ch := range d.subs {
		select {
		case ch <- ev:
		default:
		}
	}
}

// queueMail adds a message for to and publishes mail.queued.
func (d *mailDaemon) queueMail(from, to, body string) int64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	id := d.nextID
	d.nextID++
	d.mail = append(d.mail, Message{ID: id, Sender: from, Recipient: to, Body: body, State: "queued", CreatedAt: time.Now()})
	d.publishLocked(Event{Kind: EvMailQueued, Session: to, Data: mustJSON(MailEventData{ID: id, From: from, To: to})})
	return id
}

// restart simulates a daemon restart: new epoch, registrations lost, every
// stream ends with bye.
func (d *mailDaemon) restart() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.epoch = "e2"
	d.tokens = map[string]string{}
	for _, ch := range d.subs {
		ch <- Event{Kind: EvBye}
		close(ch)
	}
	d.subs = nil
}

func (d *mailDaemon) publish(ev Event) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.publishLocked(ev)
}

func (d *mailDaemon) snapshot() mailDaemon {
	d.mu.Lock()
	defer d.mu.Unlock()
	return mailDaemon{
		registers:  append([]upstreamExternalRegisterArgs(nil), d.registers...),
		deliveries: append([]upstreamSessionDeliveryArgs(nil), d.deliveries...),
		statuses:   append([]string(nil), d.statuses...),
		reads:      append([]int64(nil), d.reads...),
		unregs:     d.unregs,
		errs:       append([]string(nil), d.errs...),
		ops:        append([]request(nil), d.ops...),
		subs:       append([]chan Event(nil), d.subs...),
	}
}

// fakeHost records deliveries; busy holds them back.
type fakeHost struct {
	busy      atomic.Bool
	mu        sync.Mutex
	delivered []Message
}

func (h *fakeHost) Busy() bool { return h.busy.Load() }

func (h *fakeHost) Deliver(_ context.Context, m Message) error {
	if h.busy.Load() {
		return ErrDeliverLater
	}
	h.mu.Lock()
	h.delivered = append(h.delivered, m)
	h.mu.Unlock()
	return nil
}

func (h *fakeHost) got() []Message {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]Message(nil), h.delivered...)
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func fastPeer(d *mailDaemon, host PeerHost, launched bool, auth *Auth) (*MailPeer, *Client) {
	c := New(d.path, auth)
	p := NewMailPeer(PeerOptions{
		Client: c, Host: host, Launched: launched,
		Name: "pando@proj", Cwd: "/w/proj",
		Tick: 10 * time.Millisecond, MinBackoff: 10 * time.Millisecond, MaxBackoff: 50 * time.Millisecond,
		HeartbeatMS: 1000,
	})
	return p, c
}

func runPeer(t *testing.T, p *MailPeer) (cancel func() error) {
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- p.Run(ctx) }()
	var once sync.Once
	var res error
	cancel = func() error {
		once.Do(func() {
			stop()
			select {
			case res = <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("peer did not stop")
			}
		})
		return res
	}
	t.Cleanup(func() { _ = cancel() })
	return cancel
}

func TestPeerRegistersFetchesAndDelivers(t *testing.T) {
	d := newMailDaemon(t)
	// Mail queued before Pando started waits in the inbox.
	early := d.queueMail("claude@a", "pando@proj", "early")
	host := &fakeHost{}
	var registeredName atomic.Value
	p, c := fastPeer(d, host, false, nil)
	p.o.OnRegistered = func(n string) { registeredName.Store(n) }
	cancel := runPeer(t, p)

	waitFor(t, "early message delivered", func() bool { return len(host.got()) == 1 })
	if got := host.got()[0]; got.ID != early || got.Body != "early" {
		t.Fatalf("delivered %+v", got)
	}
	late := d.queueMail("claude@a", "pando@proj", "late")
	waitFor(t, "late message delivered", func() bool { return len(host.got()) == 2 })
	waitFor(t, "both marked read", func() bool { return len(d.snapshot().reads) == 2 })

	snap := d.snapshot()
	if len(snap.errs) > 0 {
		t.Fatalf("daemon rejected args: %v", snap.errs)
	}
	if len(snap.registers) != 1 {
		t.Fatalf("registers = %d", len(snap.registers))
	}
	r := snap.registers[0]
	if r.Name != "pando@proj" || r.Pid != os.Getpid() || r.Cwd != "/w/proj" || r.Harness != "pando" {
		t.Fatalf("register args %+v", r)
	}
	if snap.reads[0] != early || snap.reads[1] != late {
		t.Fatalf("reads %v", snap.reads)
	}
	if n, _ := registeredName.Load().(string); n != "pando@proj" || p.Name() != "pando@proj" {
		t.Fatalf("registered name %q / %q", n, p.Name())
	}
	if !Registered() {
		t.Fatal("process not marked registered")
	}
	if c.Auth == nil || c.Auth.ID != "pando@proj" || c.Auth.Token == "" {
		t.Fatalf("client auth not installed: %+v", c.Auth)
	}
	waitFor(t, "idle reported", func() bool { s := d.snapshot().statuses; return len(s) > 0 && s[0] == StatusIdle })

	if err := cancel(); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if d.snapshot().unregs != 1 {
		t.Fatal("no external_unregister on shutdown")
	}
	if Registered() {
		t.Fatal("still marked registered after shutdown")
	}
}

func TestPeerQueuesWhileBusy(t *testing.T) {
	d := newMailDaemon(t)
	host := &fakeHost{}
	host.busy.Store(true)
	p, _ := fastPeer(d, host, false, nil)
	runPeer(t, p)

	waitFor(t, "subscribed", func() bool { return len(d.snapshot().subs) == 1 })
	id := d.queueMail("claude@a", "pando@proj", "while busy")
	waitFor(t, "message fetched", func() bool { return p.Pending() == 1 })
	waitFor(t, "working reported", func() bool {
		s := d.snapshot().statuses
		return len(s) > 0 && s[len(s)-1] == StatusWorking
	})
	time.Sleep(100 * time.Millisecond)
	if len(host.got()) != 0 || len(d.snapshot().reads) != 0 {
		t.Fatal("delivered while busy")
	}
	host.busy.Store(false)
	waitFor(t, "delivered once idle", func() bool { return len(host.got()) == 1 })
	waitFor(t, "read", func() bool { r := d.snapshot().reads; return len(r) == 1 && r[0] == id })
	waitFor(t, "idle reported", func() bool {
		s := d.snapshot().statuses
		return s[len(s)-1] == StatusIdle
	})
}

func TestPeerLaunchedSwitchesToSelfDelivery(t *testing.T) {
	d := newMailDaemon(t)
	d.launchTok, d.launchName, d.launchPid = "launch-tok", "pando@proj", os.Getpid()
	host := &fakeHost{}
	p, _ := fastPeer(d, host, true, &Auth{ID: "pando@proj", Token: "launch-tok"})
	runPeer(t, p)

	waitFor(t, "self delivery", func() bool { return len(d.snapshot().deliveries) == 1 })
	id := d.queueMail("claude@a", "pando@proj", "hello")
	waitFor(t, "delivered", func() bool { return len(host.got()) == 1 })
	waitFor(t, "read", func() bool { r := d.snapshot().reads; return len(r) == 1 && r[0] == id })

	snap := d.snapshot()
	if snap.deliveries[0].Delivery != DeliverySelf || snap.deliveries[0].Name != "" {
		t.Fatalf("session_delivery args %+v", snap.deliveries[0])
	}
	if len(snap.registers) != 0 || len(snap.statuses) != 0 {
		t.Fatalf("launched session registered (%d) or reported status (%d)", len(snap.registers), len(snap.statuses))
	}
	if Registered() {
		t.Fatal("launched session marked registered")
	}
}

func TestPeerLaunchedRefusesForeignSession(t *testing.T) {
	d := newMailDaemon(t)
	// The session's process is someone else: this Pando inherited its env.
	d.launchTok, d.launchName, d.launchPid = "launch-tok", "claude@x", 999999
	p, _ := fastPeer(d, &fakeHost{}, true, &Auth{Token: "launch-tok"})
	err := p.Run(context.Background())
	if !errors.Is(err, ErrNotSessionProcess) {
		t.Fatalf("Run = %v, want ErrNotSessionProcess", err)
	}
	if len(d.snapshot().deliveries) != 0 {
		t.Fatal("switched another session's delivery")
	}
}

func TestPeerReregistersAfterDaemonRestart(t *testing.T) {
	d := newMailDaemon(t)
	host := &fakeHost{}
	var regs atomic.Int32
	p, c := fastPeer(d, host, false, nil)
	p.o.OnRegistered = func(string) { regs.Add(1) }
	runPeer(t, p)

	waitFor(t, "subscribed", func() bool { return len(d.snapshot().subs) == 1 })
	c.mu.Lock()
	tok1 := c.Auth.Token
	c.mu.Unlock()
	d.restart()
	waitFor(t, "registered again", func() bool { return len(d.snapshot().registers) == 2 })
	waitFor(t, "resubscribed", func() bool { return len(d.snapshot().subs) == 1 })
	c.mu.Lock()
	tok2 := c.Auth.Token
	c.mu.Unlock()
	if tok1 == tok2 {
		t.Fatalf("token not replaced after restart: %s", tok2)
	}
	if regs.Load() != 2 {
		t.Fatalf("OnRegistered called %d times", regs.Load())
	}
	d.queueMail("claude@a", "pando@proj", "after restart")
	waitFor(t, "delivered after restart", func() bool { return len(host.got()) == 1 })
}

func TestPeerStopsWhenUnregisteredFromOutside(t *testing.T) {
	d := newMailDaemon(t)
	p, _ := fastPeer(d, &fakeHost{}, false, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- p.Run(ctx) }()
	waitFor(t, "subscribed", func() bool { return len(d.snapshot().subs) == 1 })
	d.publish(Event{Kind: EvSessionExited, Session: "pando@proj", Data: mustJSON(ExitedData{ExitCode: 0})})
	select {
	case err := <-done:
		if !errors.Is(err, ErrPeerRemoved) {
			t.Fatalf("Run = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("peer kept running after being unregistered")
	}
	if len(d.snapshot().registers) != 1 {
		t.Fatal("registered again after an outside unregister")
	}
}

func TestPeerNoExternalFeatureIsNoop(t *testing.T) {
	d := newMailDaemon(t)
	d.features = []string{"upload"}
	p, _ := fastPeer(d, &fakeHost{}, false, nil)
	if err := p.Run(context.Background()); !errors.Is(err, ErrNoExternal) {
		t.Fatalf("Run = %v, want ErrNoExternal", err)
	}
	ops := d.snapshot().ops
	if len(ops) != 1 || ops[0].Op != OpInfo {
		t.Fatalf("ops = %+v, want only info", ops)
	}
}

func TestPeerUnreachableDaemon(t *testing.T) {
	c := New(filepath.Join(t.TempDir(), "missing.sock"), nil)
	p := NewMailPeer(PeerOptions{Client: c, Host: &fakeHost{}, Cwd: "/w"})
	if err := p.Run(context.Background()); err == nil {
		t.Fatal("Run succeeded without a daemon")
	}
}

func TestSubscribeStreamEndsOnBye(t *testing.T) {
	d := newMailDaemon(t)
	c := New(d.path, nil)
	s, err := c.Subscribe(context.Background(), SubscribeArgs{Kinds: []string{KindMail}, HeartbeatMS: 1000})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if s.Result.Epoch != "e1" {
		t.Fatalf("epoch %q", s.Result.Epoch)
	}
	ev, err := s.Next()
	if err != nil || ev.Kind != EvHello {
		t.Fatalf("first event %+v, %v", ev, err)
	}
	d.queueMail("a", "b", "x")
	ev, err = s.Next()
	var m MailEventData
	if err != nil || ev.Kind != EvMailQueued || ev.Decode(&m) != nil || m.To != "b" {
		t.Fatalf("mail event %+v, %v", ev, err)
	}
	d.restart()
	if _, err := s.Next(); !errors.Is(err, ErrStreamClosed) {
		t.Fatalf("after bye: %v", err)
	}
	if errs := d.snapshot().errs; len(errs) > 0 {
		t.Fatalf("daemon rejected args: %v", errs)
	}
}
