// Package agentd is a minimal client of the agentd daemon socket
// (github.com/digiogithub/agentd, a per-user daemon that runs coding agents as
// sessions and gives them a shared mailbox).
//
// agentd keeps its Go code under internal/, so Pando cannot import it. This
// package mirrors only the parts of the wire protocol Pando uses: one NDJSON
// request per line, {"op","args","auth":{"id","token"}}, answered by
// {"ok":true,"data":...} or {"ok":false,"error":"...","code":"..."}. The daemon
// rejects unknown argument fields, so the argument types below send exactly the
// fields agentd defines (internal/proto/proto.go and task.go upstream); result
// types keep only the fields Pando reads and ignore the rest.
//
// Every call dials its own connection, like agentd's own MCP server does, so
// a restarted daemon is picked up without reconnect logic.
package agentd

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

// Environment variables agentd sets for every session it starts
// (agentd internal/daemon/handlers.go: AGENTD_ID, AGENTD_SOCKET, AGENTD_TOKEN).
const (
	// EnvSocket is the daemon socket path (also a user override).
	EnvSocket = "AGENTD_SOCKET"
	// EnvToken is the session's secret token: a valid token identifies the
	// session when process ancestry does not.
	EnvToken = "AGENTD_TOKEN"
	// EnvID is the session name. Only a hint: the daemon resolves the
	// identity itself and rejects a mismatching hint.
	EnvID = "AGENTD_ID"
)

// DefaultTimeout bounds one request when the context has no earlier deadline.
const DefaultTimeout = 10 * time.Second

// maxLineSize bounds one response line (agentd proto.MaxLineSize).
const maxLineSize = 8 << 20

// Error codes the daemon puts in Response.code (agentd proto.Code*). An
// unknown or empty code means unclassified.
const (
	CodeInvalid   = "invalid"
	CodeNotFound  = "not_found"
	CodeForbidden = "forbidden"
	CodeConflict  = "conflict"
	CodeBusy      = "busy"
	CodeNotReady  = "not_ready"
)

// Op names (agentd proto.Op*).
const (
	OpPing       = "ping"
	OpInfo       = "info"
	OpWhoami     = "whoami"
	OpLs         = "ls"
	OpPeers      = "peers"
	OpSend       = "send"
	OpInbox      = "inbox"
	OpRead       = "read"
	OpReply      = "reply"
	OpTasksSet   = "tasks_set"
	OpTaskUpdate = "task_update"
)

// FeatureExternal is the info.features entry of daemons that serve
// external_register, external_unregister, external_status and
// session_delivery (agentd internal/proto/external.go). Peer feature-detects
// it to register a Pando started by hand as a peer and to take its own mail
// (delivery "self"); without it Pando keeps the daemon's delivery.
const FeatureExternal = "external"

// SocketPath resolves the daemon socket like agentd does
// (internal/config/paths.go SocketPath): $AGENTD_SOCKET, else
// $XDG_RUNTIME_DIR/agentd/agentd.sock, else /tmp/agentd-$UID/agentd.sock.
func SocketPath() string {
	if p := os.Getenv(EnvSocket); p != "" {
		return p
	}
	if d := os.Getenv("XDG_RUNTIME_DIR"); d != "" {
		return filepath.Join(d, "agentd", "agentd.sock")
	}
	return filepath.Join(os.TempDir(), "agentd-"+strconv.Itoa(os.Getuid()), "agentd.sock")
}

// InSession reports whether this process runs inside an agentd session: the
// daemon puts AGENTD_TOKEN in the environment of every session it starts.
func InSession() bool { return os.Getenv(EnvToken) != "" }

// Auth carries the caller's claimed identity (agentd proto.Auth).
type Auth struct {
	ID    string `json:"id,omitempty"`
	Token string `json:"token,omitempty"`
}

// AuthFromEnv returns the identity hint and token from the environment, or nil
// when neither is set (agentd client.AuthFromEnv).
func AuthFromEnv() *Auth {
	a := Auth{ID: os.Getenv(EnvID), Token: os.Getenv(EnvToken)}
	if a.ID == "" && a.Token == "" {
		return nil
	}
	return &a
}

type request struct {
	Op   string          `json:"op"`
	Args json.RawMessage `json:"args,omitempty"`
	Auth *Auth           `json:"auth,omitempty"`
}

type response struct {
	OK    bool            `json:"ok"`
	Data  json.RawMessage `json:"data,omitempty"`
	Error string          `json:"error,omitempty"`
	Code  string          `json:"code,omitempty"`
}

// RemoteError is a failure reported by the daemon.
type RemoteError struct {
	Op   string
	Msg  string
	Code string
}

func (e *RemoteError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("agentd %s: %s (%s)", e.Op, e.Msg, e.Code)
	}
	return fmt.Sprintf("agentd %s: %s", e.Op, e.Msg)
}

// CodeOf returns the daemon error code of err, or "".
func CodeOf(err error) string {
	var re *RemoteError
	if errors.As(err, &re) {
		return re.Code
	}
	return ""
}

// ErrNotSession is returned by the mailbox and task helpers when the daemon
// does not see this process as an agentd session.
var ErrNotSession = errors.New("not inside an agentd session: the daemon sees this Pando as a human process. " +
	"Native agentd messaging only works when Pando was started by agentd (agentd run ... --harness pando)")

// Client talks to one agentd daemon. It is safe for concurrent use.
type Client struct {
	// Socket is the daemon socket path.
	Socket string
	// Auth is sent with every request (nil = none). Set it before the first
	// call or replace it with SetAuth.
	Auth *Auth
	// Timeout bounds one request when ctx has no earlier deadline
	// (0 = DefaultTimeout).
	Timeout time.Duration

	mu       sync.Mutex
	identity string // cached session name once whoami confirmed it
}

// New returns a client for socket with auth.
func New(socket string, auth *Auth) *Client {
	return &Client{Socket: socket, Auth: auth}
}

// FromEnv returns a client for the session this process runs in: the socket
// from SocketPath and the identity from AuthFromEnv.
func FromEnv() *Client { return New(SocketPath(), AuthFromEnv()) }

// Call sends op with args (nil = none) and decodes the response data into out
// (nil = discard). Daemon-side failures are returned as *RemoteError.
func (c *Client) Call(ctx context.Context, op string, args, out any) error {
	line, err := c.encodeRequest(op, args)
	if err != nil {
		return err
	}

	timeout := c.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	deadline := time.Now().Add(timeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	dialCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()

	var d net.Dialer
	conn, err := d.DialContext(dialCtx, "unix", c.Socket)
	if err != nil {
		return fmt.Errorf("connect to the agentd daemon at %s: %w", c.Socket, err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(deadline)
	// Cancelling ctx aborts a pending read or write.
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Unix(1, 0)) })
	defer stop()

	if _, err := conn.Write(line); err != nil {
		return c.ioError(ctx, op, "send", err)
	}
	raw, err := readLine(bufio.NewReaderSize(conn, 64<<10))
	if err != nil {
		return c.ioError(ctx, op, "read response", err)
	}
	var resp response
	if err := json.Unmarshal(raw, &resp); err != nil {
		return fmt.Errorf("agentd %s: invalid response: %w", op, err)
	}
	if !resp.OK {
		msg := resp.Error
		if msg == "" {
			msg = "unknown error"
		}
		return &RemoteError{Op: op, Msg: msg, Code: resp.Code}
	}
	if out == nil || len(resp.Data) == 0 {
		return nil
	}
	if err := json.Unmarshal(resp.Data, out); err != nil {
		return fmt.Errorf("agentd %s: decode response: %w", op, err)
	}
	return nil
}

// encodeRequest builds one request line (newline included) with the current
// auth.
func (c *Client) encodeRequest(op string, args any) ([]byte, error) {
	c.mu.Lock()
	req := request{Op: op, Auth: c.Auth}
	c.mu.Unlock()
	if args != nil {
		b, err := json.Marshal(args)
		if err != nil {
			return nil, fmt.Errorf("agentd %s: marshal args: %w", op, err)
		}
		req.Args = b
	}
	line, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("agentd %s: marshal request: %w", op, err)
	}
	return append(line, '\n'), nil
}

func (c *Client) ioError(ctx context.Context, op, what string, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return fmt.Errorf("agentd %s: %w", op, ctxErr)
	}
	return fmt.Errorf("agentd %s: %s: %w", op, what, err)
}

func readLine(r *bufio.Reader) ([]byte, error) {
	var buf []byte
	for {
		chunk, err := r.ReadSlice('\n')
		if len(buf)+len(chunk) > maxLineSize {
			return nil, errors.New("response line too long")
		}
		buf = append(buf, chunk...)
		switch {
		case err == nil:
			return bytes.TrimRight(buf, "\r\n"), nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		default:
			return nil, err
		}
	}
}

// ---- typed results and args ----

// PingResult answers ping.
type PingResult struct {
	Version string `json:"version"`
	Pid     int    `json:"pid"`
	Epoch   string `json:"epoch,omitempty"`
}

// WhoamiResult answers whoami: Identity is the session name (Session true) or
// "human:<user>"; Via is process, token, uid or relay.
type WhoamiResult struct {
	Identity string `json:"identity"`
	Session  bool   `json:"session"`
	Via      string `json:"via"`
}

// SessionInfo is one element of ls (only the fields Pando shows).
type SessionInfo struct {
	Name      string `json:"name"`
	State     string `json:"state"`
	Cwd       string `json:"cwd"`
	Profile   string `json:"profile"`
	IdleMS    int64  `json:"idle_ms"`
	Unread    int    `json:"unread"`
	Title     string `json:"title,omitempty"`
	Status    string `json:"status,omitempty"`
	Attention bool   `json:"attention,omitempty"`
	Mode      string `json:"mode,omitempty"`
	// Pid is the session's process (for an external session the registered
	// pid) and Delivery is DeliverySelf when the daemon does not deliver mail
	// to the session.
	Pid      int    `json:"pid,omitempty"`
	Delivery string `json:"delivery,omitempty"`
}

type lsResult struct {
	Sessions []SessionInfo `json:"sessions"`
}

// Peer is one element of peers.
type Peer struct {
	Name    string `json:"name"`
	State   string `json:"state"`
	Profile string `json:"profile"`
	Cwd     string `json:"cwd"`
}

type peersResult struct {
	Peers []Peer `json:"peers"`
}

// SendArgs are the args of op send (agentd proto.SendArgs). To is a session
// name, "human:<user>" or "queue:<name>". Kind "question" asks a human (To
// empty = the daemon's own user); Options (<= 8, 1..80 runes each) and Task
// are only valid with it.
type SendArgs struct {
	To      string   `json:"to"`
	Subject string   `json:"subject,omitempty"`
	Body    string   `json:"body"`
	ReplyTo *int64   `json:"reply_to,omitempty"`
	Kind    string   `json:"kind,omitempty"`
	Options []string `json:"options,omitempty"`
	Task    string   `json:"task,omitempty"`
}

// KindQuestion is SendArgs.Kind for a question to a human.
const KindQuestion = "question"

// InboxArgs are the args of op inbox (agentd proto.InboxArgs, without the
// humans-only "as").
type InboxArgs struct {
	All         bool   `json:"all,omitempty"`
	SinceDigest string `json:"since_digest,omitempty"`
}

// InboxResult answers inbox.
type InboxResult struct {
	Messages    []Message `json:"messages"`
	Digest      string    `json:"digest,omitempty"`
	NotModified bool      `json:"not_modified,omitempty"`
}

type readArgs struct {
	ID int64 `json:"id"`
}

type replyArgs struct {
	ID   int64  `json:"id"`
	Body string `json:"body"`
}

// Message is a mailbox message (agentd proto.Message, fields Pando reads).
type Message struct {
	ID        int64     `json:"id"`
	Sender    string    `json:"sender"`
	Recipient string    `json:"recipient"`
	Subject   string    `json:"subject"`
	Body      string    `json:"body"`
	ReplyTo   *int64    `json:"reply_to,omitempty"`
	State     string    `json:"state"`
	CreatedAt time.Time `json:"created_at"`
	Queue     string    `json:"queue,omitempty"`
	Kind      string    `json:"kind,omitempty"`
	Options   []string  `json:"options,omitempty"`
	Task      string    `json:"task,omitempty"`
	Origin    string    `json:"origin,omitempty"`
	Channel   string    `json:"channel,omitempty"`
	TeamState string    `json:"team_state,omitempty"`
	Warning   string    `json:"warning,omitempty"`
}

// Task statuses (agentd proto.Task*).
const (
	TaskPending    = "pending"
	TaskInProgress = "in_progress"
	TaskBlocked    = "blocked"
	TaskDone       = "done"
	TaskCancelled  = "cancelled"
)

// Task limits (agentd proto.MaxTask*).
const (
	MaxTasks     = 50
	MaxTaskTitle = 200
	MaxTaskNote  = 500
)

// Task is one item of a session's plan. UpdatedAt is set by the daemon and
// never sent.
type Task struct {
	ID     string `json:"id,omitempty"`
	Title  string `json:"title"`
	Status string `json:"status,omitempty"`
	Note   string `json:"note,omitempty"`
}

type tasksSetArgs struct {
	Tasks []Task `json:"tasks"`
}

// TaskUpdateArgs are the args of op task_update: nil fields are unchanged (an
// empty Note clears it).
type TaskUpdateArgs struct {
	ID     string  `json:"id"`
	Status *string `json:"status,omitempty"`
	Title  *string `json:"title,omitempty"`
	Note   *string `json:"note,omitempty"`
}

// TasksResult answers tasks_set and task_update.
type TasksResult struct {
	Tasks    []Task `json:"tasks"`
	Revision uint64 `json:"revision"`
}

// ---- typed helpers ----

// SetAuth replaces the identity sent with every request and forgets the cached
// session name. P2 uses it after external_register hands out a token (and
// again after a daemon restart, which issues a new one).
func (c *Client) SetAuth(a *Auth) {
	c.mu.Lock()
	c.Auth = a
	c.identity = ""
	c.mu.Unlock()
}

// InfoResult answers info (only the fields Pando reads).
type InfoResult struct {
	Host     string   `json:"host"`
	Version  string   `json:"version"`
	Pid      int      `json:"pid"`
	Epoch    string   `json:"epoch"`
	Features []string `json:"features,omitempty"`
}

// HasFeature reports whether the daemon announced feature f in info.features.
func (r InfoResult) HasFeature(f string) bool {
	for _, x := range r.Features {
		if x == f {
			return true
		}
	}
	return false
}

// Info returns the daemon's version and optional features.
func (c *Client) Info(ctx context.Context) (InfoResult, error) {
	var r InfoResult
	err := c.Call(ctx, OpInfo, nil, &r)
	return r, err
}

// Ping checks the daemon.
func (c *Client) Ping(ctx context.Context) (PingResult, error) {
	var r PingResult
	err := c.Call(ctx, OpPing, nil, &r)
	return r, err
}

// Whoami returns the caller's identity as the daemon resolves it.
func (c *Client) Whoami(ctx context.Context) (WhoamiResult, error) {
	var r WhoamiResult
	err := c.Call(ctx, OpWhoami, nil, &r)
	return r, err
}

// Self returns this process's session name, failing with ErrNotSession when
// the daemon sees it as a human. A confirmed identity is cached: a session
// never changes name while the process lives.
func (c *Client) Self(ctx context.Context) (string, error) {
	c.mu.Lock()
	id := c.identity
	c.mu.Unlock()
	if id != "" {
		return id, nil
	}
	who, err := c.Whoami(ctx)
	if err != nil {
		return "", err
	}
	if !who.Session || who.Identity == "" {
		return "", ErrNotSession
	}
	c.mu.Lock()
	c.identity = who.Identity
	c.mu.Unlock()
	return who.Identity, nil
}

// Sessions lists every agentd session (op ls).
func (c *Client) Sessions(ctx context.Context) ([]SessionInfo, error) {
	var r lsResult
	err := c.Call(ctx, OpLs, nil, &r)
	return r.Sessions, err
}

// Peers lists the addressable sessions (op peers).
func (c *Client) Peers(ctx context.Context) ([]Peer, error) {
	var r peersResult
	err := c.Call(ctx, OpPeers, nil, &r)
	return r.Peers, err
}

// Send queues a message as this session.
func (c *Client) Send(ctx context.Context, a SendArgs) (Message, error) {
	var m Message
	if _, err := c.Self(ctx); err != nil {
		return m, err
	}
	err := c.Call(ctx, OpSend, a, &m)
	return m, err
}

// Ask sends a question to the daemon's human user (kind question).
func (c *Client) Ask(ctx context.Context, question string, options []string, task string) (Message, error) {
	return c.Send(ctx, SendArgs{Body: question, Kind: KindQuestion, Options: options, Task: task})
}

// Inbox lists this session's messages (unread only unless a.All). Listing
// marks queued messages delivered.
func (c *Client) Inbox(ctx context.Context, a InboxArgs) (InboxResult, error) {
	var r InboxResult
	if _, err := c.Self(ctx); err != nil {
		return r, err
	}
	err := c.Call(ctx, OpInbox, a, &r)
	return r, err
}

// Read returns message id (addressed to this session) and marks it read.
func (c *Client) Read(ctx context.Context, id int64) (Message, error) {
	var m Message
	if _, err := c.Self(ctx); err != nil {
		return m, err
	}
	err := c.Call(ctx, OpRead, readArgs{ID: id}, &m)
	return m, err
}

// Reply answers message id; the original is marked replied.
func (c *Client) Reply(ctx context.Context, id int64, body string) (Message, error) {
	var m Message
	if _, err := c.Self(ctx); err != nil {
		return m, err
	}
	err := c.Call(ctx, OpReply, replyArgs{ID: id, Body: body}, &m)
	return m, err
}

// TasksSet replaces this session's reported plan.
func (c *Client) TasksSet(ctx context.Context, tasks []Task) (TasksResult, error) {
	var r TasksResult
	if _, err := c.Self(ctx); err != nil {
		return r, err
	}
	if tasks == nil {
		tasks = []Task{}
	}
	err := c.Call(ctx, OpTasksSet, tasksSetArgs{Tasks: tasks}, &r)
	return r, err
}

// TaskUpdate changes one task of this session's plan.
func (c *Client) TaskUpdate(ctx context.Context, a TaskUpdateArgs) (TasksResult, error) {
	var r TasksResult
	if _, err := c.Self(ctx); err != nil {
		return r, err
	}
	err := c.Call(ctx, OpTaskUpdate, a, &r)
	return r, err
}
