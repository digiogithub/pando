package agentd

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"
)

// OpSubscribe turns the connection into an NDJSON event stream
// (agentd proto.OpSubscribe).
const OpSubscribe = "subscribe"

// Event kinds of the subscribe stream (agentd proto.Ev*). hello, resync,
// heartbeat and bye are control events, always delivered, with seq 0.
const (
	EvHello           = "hello"
	EvSessionCreated  = "session.created"
	EvSessionStarted  = "session.started"
	EvSessionExited   = "session.exited"
	EvSessionRemoved  = "session.removed"
	EvSessionDelivery = "session.delivery"
	EvStatusChanged   = "status.changed"
	EvMailQueued      = "mail.queued"
	EvMailDelivered   = "mail.delivered"
	EvMailRead        = "mail.read"
	EvMailClaimed     = "mail.claimed"
	EvResync          = "resync"
	EvHeartbeat       = "heartbeat"
	EvBye             = "bye"
)

// Subscribe kind filters (exact kinds or prefixes).
const (
	KindMail    = "mail"
	KindSession = "session"
	KindStatus  = "status"
)

// DefaultHeartbeat is the daemon's heartbeat period when the subscriber does
// not ask for another one (agentd DefaultHeartbeat).
const DefaultHeartbeat = 15 * time.Second

// SubscribeArgs are the args of op subscribe (agentd proto.SubscribeArgs).
type SubscribeArgs struct {
	// Sessions limits events to these session names (empty = all the caller
	// may see).
	Sessions []string `json:"sessions,omitempty"`
	// Kinds are exact kinds or prefixes ("mail", "session", ...); empty = all.
	Kinds []string `json:"kinds,omitempty"`
	// SinceSeq asks for a replay after this seq (needs Epoch). 0 = live only.
	SinceSeq uint64 `json:"since_seq,omitempty"`
	Epoch    string `json:"epoch,omitempty"`
	// HeartbeatMS overrides the heartbeat period (default 15000, min 1000).
	HeartbeatMS int `json:"heartbeat_ms,omitempty"`
}

// SubscribeResult is the OK response sent before the stream starts.
type SubscribeResult struct {
	Epoch    string        `json:"epoch"`
	Seq      uint64        `json:"seq"`
	Sessions []SessionInfo `json:"sessions"`
}

// Event is one line of the subscribe stream (agentd proto.Event).
type Event struct {
	Seq     uint64          `json:"seq"`
	Epoch   string          `json:"epoch"`
	Time    time.Time       `json:"time"`
	Kind    string          `json:"kind"`
	Session string          `json:"session,omitempty"`
	Data    json.RawMessage `json:"data,omitempty"`
}

// HelloData is the data of hello.
type HelloData struct {
	Epoch string `json:"epoch"`
	Seq   uint64 `json:"seq"`
}

// ResyncData is the data of resync.
type ResyncData struct {
	Reason string `json:"reason"`
}

// ExitedData is the data of session.exited: -1 when the process died, 0 after
// external_unregister.
type ExitedData struct {
	ExitCode int `json:"exit_code"`
}

// SessionDeliveryData is the data of session.delivery.
type SessionDeliveryData struct {
	Delivery string `json:"delivery"`
}

// MailEventData is the data of mail.* events; it never carries the body.
type MailEventData struct {
	ID    int64  `json:"id"`
	From  string `json:"from"`
	To    string `json:"to"`
	Queue string `json:"queue,omitempty"`
	By    string `json:"by,omitempty"`
	Kind  string `json:"kind,omitempty"`
}

// Decode unmarshals the event data into out. Missing data leaves out as is.
func (e Event) Decode(out any) error {
	if len(e.Data) == 0 || string(e.Data) == "null" {
		return nil
	}
	return json.Unmarshal(e.Data, out)
}

// Stream is an open subscribe connection. Next reads one event at a time; a
// stream is not safe for concurrent Next calls. Close ends it.
type Stream struct {
	// Result is the subscribe response (epoch, last seq, session snapshot).
	Result SubscribeResult

	conn        net.Conn
	r           *bufio.Reader
	readTimeout time.Duration
	stop        func() bool
	closeOnce   sync.Once
}

// ErrStreamClosed is returned by Next after the daemon said bye.
var ErrStreamClosed = errors.New("agentd: event stream ended (bye)")

// Subscribe opens an event stream. The returned stream reads with a deadline
// of three heartbeats, so a daemon that went silent surfaces as an error
// instead of a hang. Cancelling ctx closes the stream.
func (c *Client) Subscribe(ctx context.Context, a SubscribeArgs) (*Stream, error) {
	line, err := c.encodeRequest(OpSubscribe, a)
	if err != nil {
		return nil, err
	}
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	var d net.Dialer
	dialCtx, cancel := context.WithTimeout(ctx, timeout)
	conn, err := d.DialContext(dialCtx, "unix", c.Socket)
	cancel()
	if err != nil {
		return nil, fmt.Errorf("connect to the agentd daemon at %s: %w", c.Socket, err)
	}
	s := &Stream{conn: conn, r: bufio.NewReaderSize(conn, 64<<10)}
	s.stop = context.AfterFunc(ctx, func() { _ = conn.Close() })

	_ = conn.SetDeadline(time.Now().Add(timeout))
	if _, err := conn.Write(line); err != nil {
		s.Close()
		return nil, c.ioError(ctx, OpSubscribe, "send", err)
	}
	raw, err := readLine(s.r)
	if err != nil {
		s.Close()
		return nil, c.ioError(ctx, OpSubscribe, "read response", err)
	}
	var resp response
	if err := json.Unmarshal(raw, &resp); err != nil {
		s.Close()
		return nil, fmt.Errorf("agentd subscribe: invalid response: %w", err)
	}
	if !resp.OK {
		s.Close()
		msg := resp.Error
		if msg == "" {
			msg = "unknown error"
		}
		return nil, &RemoteError{Op: OpSubscribe, Msg: msg, Code: resp.Code}
	}
	if len(resp.Data) > 0 {
		if err := json.Unmarshal(resp.Data, &s.Result); err != nil {
			s.Close()
			return nil, fmt.Errorf("agentd subscribe: decode response: %w", err)
		}
	}
	hb := DefaultHeartbeat
	if a.HeartbeatMS > 0 {
		hb = time.Duration(a.HeartbeatMS) * time.Millisecond
	}
	s.readTimeout = 3*hb + 5*time.Second
	_ = conn.SetDeadline(time.Time{})
	return s, nil
}

// Next returns the next event. It returns ErrStreamClosed once after the
// daemon's bye; any other error means the connection is gone.
func (s *Stream) Next() (Event, error) {
	_ = s.conn.SetReadDeadline(time.Now().Add(s.readTimeout))
	raw, err := readLine(s.r)
	if err != nil {
		return Event{}, fmt.Errorf("agentd subscribe: %w", err)
	}
	var ev Event
	if err := json.Unmarshal(raw, &ev); err != nil {
		return Event{}, fmt.Errorf("agentd subscribe: invalid event: %w", err)
	}
	if ev.Kind == EvBye {
		return ev, ErrStreamClosed
	}
	return ev, nil
}

// Close ends the stream. It is safe to call more than once.
func (s *Stream) Close() error {
	var err error
	s.closeOnce.Do(func() {
		if s.stop != nil {
			s.stop()
		}
		err = s.conn.Close()
	})
	return err
}
