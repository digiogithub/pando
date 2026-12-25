package agentd

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeDaemon is a unix-socket server speaking agentd's NDJSON protocol. It
// decodes args strictly (like the real daemon) and records every request.
type fakeDaemon struct {
	t       *testing.T
	path    string
	ln      net.Listener
	mu      sync.Mutex
	reqs    []request
	handler func(req request) response
}

func newFakeDaemon(t *testing.T, handler func(req request) response) *fakeDaemon {
	t.Helper()
	dir, err := os.MkdirTemp("", "agentd-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "agentd.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeDaemon{t: t, path: path, ln: ln, handler: handler}
	t.Cleanup(func() { _ = ln.Close() })
	go f.serve()
	return f
}

func (f *fakeDaemon) serve() {
	for {
		conn, err := f.ln.Accept()
		if err != nil {
			return
		}
		go func(conn net.Conn) {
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
				f.mu.Lock()
				f.reqs = append(f.reqs, req)
				f.mu.Unlock()
				resp := f.handler(req)
				b, _ := json.Marshal(resp)
				_, _ = conn.Write(append(b, '\n'))
			}
		}(conn)
	}
}

func (f *fakeDaemon) requests() []request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]request(nil), f.reqs...)
}

func okData(v any) response {
	b, _ := json.Marshal(v)
	return response{OK: true, Data: b}
}

// strictDecode decodes args rejecting unknown fields, as agentd's
// Request.DecodeArgs does.
func strictDecode(raw json.RawMessage, v any) error {
	if len(raw) == 0 {
		return nil
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

// Upstream arg shapes (agentd internal/proto), used to prove the client sends
// nothing the daemon would reject.
type upstreamSendArgs struct {
	To      string   `json:"to"`
	Subject string   `json:"subject,omitempty"`
	Body    string   `json:"body"`
	ReplyTo *int64   `json:"reply_to,omitempty"`
	Kind    string   `json:"kind,omitempty"`
	Options []string `json:"options,omitempty"`
	Task    string   `json:"task,omitempty"`
}

type upstreamInboxArgs struct {
	As          string `json:"as,omitempty"`
	All         bool   `json:"all,omitempty"`
	SinceDigest string `json:"since_digest,omitempty"`
}

type upstreamReadArgs struct {
	As string `json:"as,omitempty"`
	ID int64  `json:"id"`
}

type upstreamReplyArgs struct {
	ID     int64  `json:"id"`
	Body   string `json:"body"`
	Notify *bool  `json:"notify,omitempty"`
}

type upstreamTask struct {
	ID        string    `json:"id,omitempty"`
	Title     string    `json:"title"`
	Status    string    `json:"status,omitempty"`
	Note      string    `json:"note,omitempty"`
	Origin    string    `json:"origin,omitempty"`
	UpdatedAt time.Time `json:"updated_at,omitzero"`
}

type upstreamTasksSetArgs struct {
	Tasks []upstreamTask `json:"tasks"`
}

type upstreamTaskUpdateArgs struct {
	ID     string  `json:"id"`
	Status *string `json:"status,omitempty"`
	Title  *string `json:"title,omitempty"`
	Note   *string `json:"note,omitempty"`
}

func sessionDaemon(t *testing.T) *fakeDaemon {
	return newFakeDaemon(t, func(req request) response {
		fail := func(err error) response {
			return response{OK: false, Error: "invalid " + req.Op + " args: " + err.Error(), Code: CodeInvalid}
		}
		switch req.Op {
		case OpWhoami:
			if req.Auth != nil && req.Auth.Token == "other" {
				return okData(WhoamiResult{Identity: "pando@x2", Session: true, Via: "token"})
			}
			return okData(WhoamiResult{Identity: "pando@proj", Session: true, Via: "token"})
		case OpInfo:
			if len(req.Args) != 0 {
				return fail(errors.New("info sent args"))
			}
			return okData(map[string]any{"host": "h", "version": "0.27.0", "pid": 1, "epoch": "e1",
				"features": []string{"upload", FeatureExternal}, "harnesses": []string{"pando"}})
		case OpLs:
			return okData(map[string]any{"sessions": []map[string]any{
				{"name": "pando@proj", "state": "running", "cwd": "/w/proj", "profile": "pando", "idle_ms": 1000, "extra": 1},
				{"name": "claude@other", "state": "running", "cwd": "/w/other", "profile": "claude", "idle_ms": 90000, "status": "idle"},
			}})
		case OpSend:
			var a upstreamSendArgs
			if err := strictDecode(req.Args, &a); err != nil {
				return fail(err)
			}
			to := a.To
			if a.Kind == KindQuestion && to == "" {
				to = "human:me"
			}
			return okData(Message{ID: 7, Sender: "pando@proj", Recipient: to, Body: a.Body, State: "queued", Kind: a.Kind})
		case OpInbox:
			var a upstreamInboxArgs
			if err := strictDecode(req.Args, &a); err != nil {
				return fail(err)
			}
			return okData(InboxResult{Messages: []Message{{ID: 3, Sender: "claude@other", Recipient: "pando@proj", Body: "hi", State: "delivered"}}, Digest: "d1"})
		case OpRead:
			var a upstreamReadArgs
			if err := strictDecode(req.Args, &a); err != nil {
				return fail(err)
			}
			if a.ID != 3 {
				return response{OK: false, Error: "message not found", Code: CodeNotFound}
			}
			return okData(Message{ID: 3, Sender: "claude@other", Body: "hi", State: "read"})
		case OpReply:
			var a upstreamReplyArgs
			if err := strictDecode(req.Args, &a); err != nil {
				return fail(err)
			}
			return okData(Message{ID: 8, Sender: "pando@proj", Recipient: "claude@other", Body: a.Body, State: "queued"})
		case OpTasksSet:
			var a upstreamTasksSetArgs
			if err := strictDecode(req.Args, &a); err != nil {
				return fail(err)
			}
			out := TasksResult{Revision: 1}
			for _, tk := range a.Tasks {
				out.Tasks = append(out.Tasks, Task{ID: tk.ID, Title: tk.Title, Status: tk.Status})
			}
			return okData(out)
		case OpTaskUpdate:
			var a upstreamTaskUpdateArgs
			if err := strictDecode(req.Args, &a); err != nil {
				return fail(err)
			}
			return okData(TasksResult{Revision: 2, Tasks: []Task{{ID: a.ID, Title: "x", Status: *a.Status}}})
		}
		return response{OK: false, Error: "unknown op " + req.Op, Code: CodeInvalid}
	})
}

func TestClientRoundTrips(t *testing.T) {
	d := sessionDaemon(t)
	c := New(d.path, &Auth{ID: "pando@proj", Token: "secret"})
	ctx := context.Background()

	self, err := c.Self(ctx)
	if err != nil || self != "pando@proj" {
		t.Fatalf("Self = %q, %v", self, err)
	}
	ss, err := c.Sessions(ctx)
	if err != nil || len(ss) != 2 || ss[1].Name != "claude@other" || ss[1].Status != "idle" {
		t.Fatalf("Sessions = %+v, %v", ss, err)
	}
	m, err := c.Send(ctx, SendArgs{To: "claude@other", Subject: "s", Body: "hello"})
	if err != nil || m.ID != 7 || m.Recipient != "claude@other" {
		t.Fatalf("Send = %+v, %v", m, err)
	}
	m, err = c.Ask(ctx, "ok?", []string{"yes", "no"}, "t1")
	if err != nil || m.Recipient != "human:me" || m.Kind != KindQuestion {
		t.Fatalf("Ask = %+v, %v", m, err)
	}
	in, err := c.Inbox(ctx, InboxArgs{All: true})
	if err != nil || len(in.Messages) != 1 || in.Digest != "d1" {
		t.Fatalf("Inbox = %+v, %v", in, err)
	}
	if m, err = c.Read(ctx, 3); err != nil || m.State != "read" {
		t.Fatalf("Read = %+v, %v", m, err)
	}
	if m, err = c.Reply(ctx, 3, "done"); err != nil || m.ID != 8 {
		t.Fatalf("Reply = %+v, %v", m, err)
	}
	tr, err := c.TasksSet(ctx, []Task{{ID: "t1", Title: "do", Status: TaskInProgress}})
	if err != nil || tr.Revision != 1 || len(tr.Tasks) != 1 {
		t.Fatalf("TasksSet = %+v, %v", tr, err)
	}
	st := TaskDone
	if tr, err = c.TaskUpdate(ctx, TaskUpdateArgs{ID: "t1", Status: &st}); err != nil || tr.Tasks[0].Status != TaskDone {
		t.Fatalf("TaskUpdate = %+v, %v", tr, err)
	}

	reqs := d.requests()
	whoamis := 0
	for _, r := range reqs {
		if r.Auth == nil || r.Auth.Token != "secret" || r.Auth.ID != "pando@proj" {
			t.Fatalf("request %s without auth: %+v", r.Op, r.Auth)
		}
		if r.Op == OpWhoami {
			whoamis++
		}
	}
	if whoamis != 1 {
		t.Fatalf("whoami calls = %d, want 1 (identity cached)", whoamis)
	}
}

func TestClientRemoteError(t *testing.T) {
	d := sessionDaemon(t)
	c := New(d.path, &Auth{Token: "secret"})
	_, err := c.Read(context.Background(), 99)
	var re *RemoteError
	if !errors.As(err, &re) || re.Code != CodeNotFound || CodeOf(err) != CodeNotFound {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(err.Error(), "message not found") {
		t.Fatalf("message lost: %v", err)
	}
}

func TestClientNotSession(t *testing.T) {
	d := newFakeDaemon(t, func(req request) response {
		if req.Op == OpWhoami {
			return okData(WhoamiResult{Identity: "human:me", Session: false, Via: "uid"})
		}
		t.Errorf("unexpected op %s after a human whoami", req.Op)
		return response{OK: false, Error: "no"}
	})
	c := New(d.path, nil)
	if _, err := c.Send(context.Background(), SendArgs{To: "x", Body: "y"}); !errors.Is(err, ErrNotSession) {
		t.Fatalf("err = %v, want ErrNotSession", err)
	}
}

func TestClientTimeoutAndCancel(t *testing.T) {
	block := make(chan struct{})
	t.Cleanup(func() { close(block) })
	d := newFakeDaemon(t, func(req request) response {
		<-block
		return okData(nil)
	})
	c := New(d.path, nil)
	c.Timeout = 100 * time.Millisecond
	start := time.Now()
	if _, err := c.Ping(context.Background()); err == nil {
		t.Fatal("want timeout error")
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("timeout not applied")
	}

	c.Timeout = time.Minute
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(50 * time.Millisecond); cancel() }()
	_, err := c.Ping(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestClientNoDaemon(t *testing.T) {
	c := New(filepath.Join(t.TempDir(), "missing.sock"), nil)
	if _, err := c.Ping(context.Background()); err == nil || !strings.Contains(err.Error(), "connect to the agentd daemon") {
		t.Fatalf("err = %v", err)
	}
}

func TestSocketPathAndSession(t *testing.T) {
	t.Setenv(EnvSocket, "/x/agentd.sock")
	if got := SocketPath(); got != "/x/agentd.sock" {
		t.Fatalf("SocketPath = %q", got)
	}
	t.Setenv(EnvSocket, "")
	t.Setenv("XDG_RUNTIME_DIR", "/run/user/1")
	if got := SocketPath(); got != "/run/user/1/agentd/agentd.sock" {
		t.Fatalf("SocketPath = %q", got)
	}
	t.Setenv("XDG_RUNTIME_DIR", "")
	if got := SocketPath(); !strings.HasSuffix(got, "/agentd.sock") || !strings.Contains(got, "agentd-") {
		t.Fatalf("SocketPath fallback = %q", got)
	}

	t.Setenv(EnvToken, "")
	t.Setenv(EnvID, "")
	if InSession() || AuthFromEnv() != nil {
		t.Fatal("no token: not a session")
	}
	t.Setenv(EnvToken, "tok")
	t.Setenv(EnvID, "pando@p")
	if !InSession() {
		t.Fatal("token set: session")
	}
	if a := AuthFromEnv(); a == nil || a.Token != "tok" || a.ID != "pando@p" {
		t.Fatalf("AuthFromEnv = %+v", a)
	}
}

func TestIsMCPServer(t *testing.T) {
	cases := []struct {
		cmd  string
		args []string
		want bool
	}{
		{"/usr/bin/agentd", []string{"mcp"}, true},
		{"agentd", []string{"mcp", "--x"}, true},
		{"/usr/bin/agentd", []string{"run"}, false},
		{"/usr/bin/agentd", nil, false},
		{"/usr/bin/other", []string{"mcp"}, false},
		{"", []string{"mcp"}, false},
	}
	for _, tc := range cases {
		if got := IsMCPServer(tc.cmd, tc.args); got != tc.want {
			t.Errorf("IsMCPServer(%q, %v) = %v", tc.cmd, tc.args, got)
		}
	}
}

func TestClientInfoAndSetAuth(t *testing.T) {
	d := sessionDaemon(t)
	c := New(d.path, &Auth{Token: "secret"})
	ctx := context.Background()

	info, err := c.Info(ctx)
	if err != nil || info.Version != "0.27.0" || !info.HasFeature(FeatureExternal) || info.HasFeature("nope") {
		t.Fatalf("Info = %+v, %v", info, err)
	}
	if self, err := c.Self(ctx); err != nil || self != "pando@proj" {
		t.Fatalf("Self = %q, %v", self, err)
	}
	// A new token (P2: external_register) drops the cached identity.
	c.SetAuth(&Auth{Token: "other"})
	if self, err := c.Self(ctx); err != nil || self != "pando@x2" {
		t.Fatalf("Self after SetAuth = %q, %v", self, err)
	}
}

func TestCoveredByNative(t *testing.T) {
	for _, name := range []string{"agentd_peers", "agentd_send", "agentd_ask", "agentd_inbox", "agentd_read",
		"agentd_reply", "agentd_tasks_set", "agentd_task_update"} {
		if !CoveredByNative(name) {
			t.Errorf("%s should be covered", name)
		}
	}
	for _, name := range []string{"agentd_claim", "agentd_queue", "agentd_view", "agentd_team_send", "send"} {
		if CoveredByNative(name) {
			t.Errorf("%s should not be covered", name)
		}
	}
}
