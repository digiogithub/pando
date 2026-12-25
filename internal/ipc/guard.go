// Copyright 2025 The Pando Authors. All rights reserved.
// Use of this source code is governed by a MIT-style license.

package ipc

import (
	"bytes"
	"container/list"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/go-zeromq/zmq4"
	"github.com/go-zeromq/zmq4/transport"
)

// Pre-authentication hardening of the bus transport
//
// go-zeromq/zmq4 v0.17.0 (latest release; no fix upstream) has three weaknesses
// that any local process can reach before the IPC token is checked:
//
//	(a) socket.accept runs the ZMTP handshake of each connection inline, so one
//	    peer that connects and stalls blocks every later connection;
//	(b) Conn.read allocates whatever frame length the peer announces (up to
//	    2^63-1), so a single header can force a huge allocation;
//	(c) when Open fails (e.g. a NULL-mechanism greeting) the accepted net.Conn
//	    is never closed, leaking its file descriptor.
//
// Instead of patching zmq4, the bus sockets use their own transport,
// "pando-tcp", registered through zmq4's public RegisterTransport API. It is
// plain TCP plus a guard on every connection:
//
//   - Listen returns a listener that runs its own accept loop and screens each
//     connection in its own goroutine: it sends the server greeting, then reads
//     the peer greeting (must be ZMTP >= 3.0 with the PLAIN mechanism) and the
//     complete HELLO command. Only then does zmq4's Accept see the connection,
//     with those bytes replayed, and the greeting zmq4 writes is swallowed
//     because the peer already has it. zmq4's sequential handshake is left with
//     CPU-only work for peers without the token (it answers ERROR and closes);
//     only token holders reach the INITIATE read, and that is bounded by the
//     handshake timeout. This fixes (a).
//   - Every connection (accepted and dialed) parses frame headers as bytes go
//     through Read and fails the read before zmq4 sees a header announcing a
//     frame larger than the limit: guardHandshakeFrameMax during the handshake,
//     guardFrameMax afterwards. Handshake frames must be single command frames.
//     This fixes (b) for both the bus and clients dialing a fake bus.
//   - A connection that has not completed the handshake within
//     guardHandshakeTimeout is closed by the guard itself, and screening
//     failures close it at once, so no failure path can leak the descriptor;
//     the pending-handshake set is capped (oldest evicted). This fixes (c).
//     tokenSecurity also closes the connection on every failure it sees,
//     including an incompatible peer socket type (security.go).
//
// The public endpoint format stays "tcp://host:port" (lock file, payloads,
// logs); guardedEndpoint maps it to "pando-tcp://" right before Listen/Dial.

const (
	// guardTransport is the zmq4 transport name of the guarded TCP transport.
	guardTransport = "pando-tcp"

	// zmtpGreetingLen is the fixed ZMTP 3.x greeting size.
	zmtpGreetingLen = 64

	// plainHandshakeCommands is the number of commands each side receives in a
	// ZMTP PLAIN handshake: HELLO+INITIATE (server), WELCOME+READY (client).
	plainHandshakeCommands = 2
)

// Tunables; variables so tests can shorten them.
var (
	// guardHandshakeTimeout bounds the whole handshake, from accept/dial until
	// the last handshake command has been received.
	guardHandshakeTimeout = 5 * time.Second

	// guardHandshakeFrameMax is the largest frame accepted during the
	// handshake. PLAIN HELLO is at most 512 bytes; INITIATE/READY carry only
	// Socket-Type and Identity metadata.
	guardHandshakeFrameMax uint64 = 8 << 10

	// guardFrameMax is the largest frame accepted after the handshake, from
	// authenticated peers. It only stops absurd allocations; bus messages are
	// JSON envelopes far below it.
	guardFrameMax uint64 = 256 << 20

	// guardMaxPending caps connections in the screening phase per listener;
	// beyond it the oldest pending connection is closed.
	guardMaxPending = 128
)

var errGuardViolation = errors.New("ipc: guard: ZMTP protocol violation")

func init() {
	if err := zmq4.RegisterTransport(guardTransport, guardedTCP{}); err != nil {
		panic(err)
	}
}

// guardedEndpoint maps a "tcp://" endpoint to the guarded transport. Other
// endpoints are returned unchanged.
func guardedEndpoint(ep string) string {
	if rest, ok := strings.CutPrefix(ep, "tcp://"); ok {
		return guardTransport + "://" + rest
	}
	return ep
}

// guardedTCP implements zmq4's transport.Transport.
type guardedTCP struct{}

func (guardedTCP) Dial(ctx context.Context, dialer transport.Dialer, addr string) (net.Conn, error) {
	c, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	gc := newGuardConn(c)
	gc.startTimer(nil)
	return gc, nil
}

func (guardedTCP) Listen(ctx context.Context, addr string) (net.Listener, error) {
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	return newGuardListener(l), nil
}

func (guardedTCP) Addr(ep string) (string, error) {
	return transport.New("tcp").Addr(ep)
}

// guardListener screens connections concurrently and hands zmq4 only those
// that delivered a valid greeting and a complete HELLO.
type guardListener struct {
	net.Listener

	ready chan *guardConn
	done  chan struct{}
	once  sync.Once

	mu      sync.Mutex
	pending *list.List // *guardConn in accept order
}

func newGuardListener(l net.Listener) *guardListener {
	gl := &guardListener{
		Listener: l,
		ready:    make(chan *guardConn),
		done:     make(chan struct{}),
		pending:  list.New(),
	}
	go gl.acceptLoop()
	return gl
}

func (gl *guardListener) acceptLoop() {
	for {
		c, err := gl.Listener.Accept()
		if err != nil {
			select {
			case <-gl.done:
				return
			default:
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			if errors.Is(err, net.ErrClosed) {
				return
			}
			// Transient errors (e.g. EMFILE): back off instead of spinning.
			time.Sleep(10 * time.Millisecond)
			continue
		}
		gc := newGuardConn(c)
		gl.track(gc)
		go gl.screen(gc)
	}
}

// track adds gc to the pending set, evicting the oldest entries over the cap.
func (gl *guardListener) track(gc *guardConn) {
	var evict []*guardConn
	gl.mu.Lock()
	gc.elem = gl.pending.PushBack(gc)
	for gl.pending.Len() > guardMaxPending {
		old := gl.pending.Front()
		gl.pending.Remove(old)
		o := old.Value.(*guardConn)
		o.elem = nil
		evict = append(evict, o)
	}
	gl.mu.Unlock()
	gc.startTimer(gl.untrack)
	for _, o := range evict {
		_ = o.Close()
	}
}

func (gl *guardListener) untrack(gc *guardConn) {
	gl.mu.Lock()
	if gc.elem != nil {
		gl.pending.Remove(gc.elem)
		gc.elem = nil
	}
	gl.mu.Unlock()
}

// screen sends the server greeting and reads the peer greeting and HELLO,
// then queues the connection for zmq4's Accept.
func (gl *guardListener) screen(gc *guardConn) {
	greet := plainGreeting()
	if _, err := gc.Conn.Write(greet); err != nil {
		_ = gc.Close()
		return
	}
	gc.swallow = greet

	buf := make([]byte, 0, zmtpGreetingLen+64)
	tmp := make([]byte, 512)
	for gc.parser.commands < 1 {
		n, err := gc.Conn.Read(tmp)
		if n > 0 {
			if perr := gc.parser.feed(tmp[:n]); perr != nil {
				_ = gc.Close()
				return
			}
			buf = append(buf, tmp[:n]...)
		}
		if err != nil {
			_ = gc.Close()
			return
		}
	}
	gc.replay = buf

	select {
	case gl.ready <- gc:
	case <-gl.done:
		_ = gc.Close()
	}
}

// Accept returns the next screened connection.
func (gl *guardListener) Accept() (net.Conn, error) {
	select {
	case gc := <-gl.ready:
		return gc, nil
	case <-gl.done:
		return nil, net.ErrClosed
	}
}

// Close stops accepting and closes every connection still being screened.
func (gl *guardListener) Close() error {
	var err error
	gl.once.Do(func() {
		close(gl.done)
		err = gl.Listener.Close()
		gl.mu.Lock()
		var open []*guardConn
		for e := gl.pending.Front(); e != nil; e = e.Next() {
			open = append(open, e.Value.(*guardConn))
		}
		gl.mu.Unlock()
		for _, gc := range open {
			_ = gc.Close()
		}
	})
	return err
}

// guardConn is a net.Conn that enforces the ZMTP limits on its read side.
type guardConn struct {
	net.Conn

	parser frameParser

	readMu sync.Mutex
	replay []byte // bytes read during screening, served first

	writeMu sync.Mutex
	swallow []byte // server greeting already sent; drop zmq4's copy

	timerMu   sync.Mutex
	timer     *time.Timer
	onDone    func(*guardConn)
	doneOnce  sync.Once
	closeOnce sync.Once
	elem      *list.Element // guarded by guardListener.mu
}

func newGuardConn(c net.Conn) *guardConn {
	gc := &guardConn{Conn: c}
	gc.parser = frameParser{onHandshake: gc.handshakeDone}
	return gc
}

// startTimer arms the handshake timeout. onDone runs once when the handshake
// completes or the connection closes.
func (gc *guardConn) startTimer(onDone func(*guardConn)) {
	gc.onDone = onDone
	gc.timerMu.Lock()
	gc.timer = time.AfterFunc(guardHandshakeTimeout, func() { _ = gc.Close() })
	gc.timerMu.Unlock()
}

func (gc *guardConn) handshakeDone() {
	gc.doneOnce.Do(func() {
		gc.timerMu.Lock()
		if gc.timer != nil {
			gc.timer.Stop()
		}
		gc.timerMu.Unlock()
		if gc.onDone != nil {
			gc.onDone(gc)
		}
	})
}

func (gc *guardConn) Read(p []byte) (int, error) {
	gc.readMu.Lock()
	if len(gc.replay) > 0 {
		n := copy(p, gc.replay)
		gc.replay = gc.replay[n:]
		gc.readMu.Unlock()
		return n, nil
	}
	gc.readMu.Unlock()

	n, err := gc.Conn.Read(p)
	if n > 0 {
		gc.readMu.Lock()
		perr := gc.parser.feed(p[:n])
		gc.readMu.Unlock()
		if perr != nil {
			_ = gc.Close()
			return 0, perr
		}
	}
	return n, err
}

func (gc *guardConn) Write(p []byte) (int, error) {
	gc.writeMu.Lock()
	if len(gc.swallow) > 0 {
		k := min(len(gc.swallow), len(p))
		if !sameGreetingPrefix(gc.swallow[:k], p[:k], zmtpGreetingLen-len(gc.swallow)) {
			gc.writeMu.Unlock()
			_ = gc.Close()
			return 0, fmt.Errorf("%w: unexpected local greeting", errGuardViolation)
		}
		gc.swallow = gc.swallow[k:]
		gc.writeMu.Unlock()
		if k == len(p) {
			return k, nil
		}
		n, err := gc.Conn.Write(p[k:])
		return k + n, err
	}
	gc.writeMu.Unlock()
	return gc.Conn.Write(p)
}

func (gc *guardConn) Close() error {
	var err error
	gc.closeOnce.Do(func() {
		gc.handshakeDone()
		err = gc.Conn.Close()
	})
	return err
}

// plainGreeting returns the greeting zmq4 v0.17.0 sends for PLAIN: signature,
// version 3.0, mechanism, as-server 0 (zmq4 never sets it).
func plainGreeting() []byte {
	g := make([]byte, zmtpGreetingLen)
	g[0] = 0xFF
	g[9] = 0x7F
	g[10] = 3
	g[11] = 0
	copy(g[12:32], zmq4.PlainSecurity)
	return g
}

// sameGreetingPrefix compares the greeting zmq4 writes with the one already
// sent. off is the offset of want within the greeting. Only the fields the
// peer acts on (signature, major version, mechanism) must match.
func sameGreetingPrefix(want, got []byte, off int) bool {
	for i := range want {
		switch pos := off + i; {
		case pos == 0, pos == 9, pos == 10, pos >= 12 && pos < 32:
			if want[i] != got[i] {
				return false
			}
		}
	}
	return true
}

// frameParser follows the inbound ZMTP byte stream (greeting, then frames)
// and rejects it as soon as a header breaks the limits, i.e. before the
// header's last byte is handed to zmq4, which would then allocate the body.
type frameParser struct {
	onHandshake func()

	greet    [zmtpGreetingLen]byte
	greetN   int
	hdr      [9]byte
	hdrN     int
	bodyLeft uint64
	flags    byte
	commands int
	done     bool
}

func (fp *frameParser) feed(p []byte) error {
	for len(p) > 0 {
		switch {
		case fp.greetN < zmtpGreetingLen:
			n := copy(fp.greet[fp.greetN:], p)
			fp.greetN += n
			p = p[n:]
			if fp.greetN == zmtpGreetingLen {
				if err := checkPeerGreeting(fp.greet[:]); err != nil {
					return err
				}
			}

		case fp.bodyLeft > 0:
			n := uint64(len(p))
			if n > fp.bodyLeft {
				n = fp.bodyLeft
			}
			fp.bodyLeft -= n
			p = p[n:]
			if fp.bodyLeft == 0 {
				fp.frameDone()
			}

		default:
			fp.hdr[fp.hdrN] = p[0]
			fp.hdrN++
			p = p[1:]
			if fp.hdrN == 1 {
				fl := fp.hdr[0]
				if fl&^0x07 != 0 {
					return fmt.Errorf("%w: reserved flag bits set", errGuardViolation)
				}
				if !fp.done && (fl&0x04 == 0 || fl&0x01 != 0) {
					return fmt.Errorf("%w: handshake frame is not a single command", errGuardViolation)
				}
				fp.flags = fl
			}
			need := 2
			if fp.flags&0x02 != 0 {
				need = 9
			}
			if fp.hdrN < need {
				continue
			}
			var size uint64
			if need == 2 {
				size = uint64(fp.hdr[1])
			} else {
				size = binary.BigEndian.Uint64(fp.hdr[1:9])
			}
			limit := guardFrameMax
			if !fp.done {
				limit = guardHandshakeFrameMax
			}
			if size > limit {
				return fmt.Errorf("%w: frame of %d bytes exceeds the %d-byte limit", errGuardViolation, size, limit)
			}
			fp.hdrN = 0
			fp.bodyLeft = size
			if size == 0 {
				fp.frameDone()
			}
		}
	}
	return nil
}

func (fp *frameParser) frameDone() {
	if fp.done {
		return
	}
	fp.commands++
	if fp.commands >= plainHandshakeCommands {
		fp.done = true
		if fp.onHandshake != nil {
			fp.onHandshake()
		}
	}
}

// checkPeerGreeting accepts what zmq4 accepts (signature, version >= 3.0) and
// additionally requires the PLAIN mechanism, so a NULL peer (an old Pando) is
// dropped at once instead of after a full zmq4 round-trip.
func checkPeerGreeting(g []byte) error {
	if g[0] != 0xFF || g[9] != 0x7F {
		return fmt.Errorf("%w: bad greeting signature", errGuardViolation)
	}
	if g[10] < 3 {
		return fmt.Errorf("%w: ZMTP version %d.%d not supported", errGuardViolation, g[10], g[11])
	}
	mech := g[12:32]
	if i := bytes.IndexByte(mech, 0); i >= 0 {
		mech = mech[:i]
	}
	if string(mech) != string(zmq4.PlainSecurity) {
		return fmt.Errorf("%w: mechanism %q, want PLAIN", errGuardViolation, mech)
	}
	return nil
}
