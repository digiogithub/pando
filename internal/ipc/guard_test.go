// Copyright 2025 The Pando Authors. All rights reserved.
// Use of this source code is governed by a MIT-style license.

package ipc

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"
)

// rawGreeting builds a ZMTP 3.0 greeting for mechanism.
func rawGreeting(mech string) []byte {
	g := make([]byte, zmtpGreetingLen)
	g[0], g[9], g[10] = 0xFF, 0x7F, 3
	copy(g[12:32], mech)
	return g
}

// longCmdHeader is the header of a command frame announcing size bytes.
func longCmdHeader(size uint64) []byte {
	h := make([]byte, 9)
	h[0] = 0x06 // command | long
	binary.BigEndian.PutUint64(h[1:], size)
	return h
}

// setGuardVar overrides a tunable for the duration of the test.
func setGuardVar[T any](t *testing.T, v *T, val T) {
	t.Helper()
	old := *v
	*v = val
	t.Cleanup(func() { *v = old })
}

func rawDial(t *testing.T, endpoint string) net.Conn {
	t.Helper()
	c, err := net.DialTimeout("tcp", strings.TrimPrefix(endpoint, "tcp://"), 2*time.Second)
	if err != nil {
		t.Fatalf("dial %s: %v", endpoint, err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// waitClosedByPeer reads until EOF/reset and fails when the peer keeps the
// connection open for longer than within.
func waitClosedByPeer(t *testing.T, c net.Conn, within time.Duration) {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(within))
	_, err := io.Copy(io.Discard, c)
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		t.Fatalf("connection still open after %v", within)
	}
}

func callEcho(t *testing.T, token, rpcAddr string, within time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), within)
	defer cancel()
	client, err := NewClient(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	start := time.Now()
	if _, err := client.CallWithTimeout(ctx, rpcAddr, "echo", "hi", within); err != nil {
		t.Fatalf("legit RPC failed after %v: %v", time.Since(start), err)
	}
}

// (a) Peers that connect and stall at any pre-auth step must not delay a
// legitimate client. The handshake timeout is raised so that only concurrent
// screening, not the timeout, can make the call succeed in time.
func TestGuardStalledPeersDoNotBlockLegitClient(t *testing.T) {
	setGuardVar(t, &guardHandshakeTimeout, time.Minute)
	pubAddr, rpcAddr, _ := startAuthBus(t, "right-token")

	for _, addr := range []string{rpcAddr, pubAddr} {
		_ = rawDial(t, addr) // silent

		c := rawDial(t, addr) // greeting, then silence
		if _, err := c.Write(rawGreeting("PLAIN")); err != nil {
			t.Fatal(err)
		}

		c = rawDial(t, addr) // greeting and half a HELLO header
		if _, err := c.Write(append(rawGreeting("PLAIN"), 0x04)); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(100 * time.Millisecond) // let the bus accept the stalled peers first

	// zmq4's Dial does not honour the context, so bound the whole check here.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	client, err := NewClient(ctx, "right-token")
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	errc := make(chan error, 2)
	go func() {
		_, err := client.CallWithTimeout(ctx, rpcAddr, "echo", "hi", 2*time.Second)
		errc <- err
	}()
	go func() {
		_, err := client.SubscribeTo(pubAddr, "x.")
		errc <- err
	}()
	timeout := time.After(2 * time.Second)
	for i := 0; i < 2; i++ {
		select {
		case err := <-errc:
			if err != nil {
				t.Fatalf("legit client failed next to stalled peers: %v", err)
			}
		case <-timeout:
			t.Fatal("legit client blocked by stalled peers for more than 2s")
		}
	}
}

// A peer that never finishes the handshake is closed after the timeout.
func TestGuardHandshakeTimeoutClosesStalledPeer(t *testing.T) {
	setGuardVar(t, &guardHandshakeTimeout, 200*time.Millisecond)
	_, rpcAddr, _ := startAuthBus(t, "right-token")
	c := rawDial(t, rpcAddr)
	if _, err := c.Write(rawGreeting("PLAIN")); err != nil {
		t.Fatal(err)
	}
	waitClosedByPeer(t, c, 3*time.Second)
}

// (b) A pre-auth frame announcing a huge length is refused before zmq4
// allocates it.
func TestGuardRejectsOversizedHandshakeFrame(t *testing.T) {
	_, rpcAddr, _ := startAuthBus(t, "right-token")

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)

	c := rawDial(t, rpcAddr)
	msg := append(rawGreeting("PLAIN"), longCmdHeader(16<<30)...) // 16 GiB HELLO
	if _, err := c.Write(msg); err != nil {
		t.Fatal(err)
	}
	waitClosedByPeer(t, c, 2*time.Second)

	runtime.ReadMemStats(&after)
	if grew := after.TotalAlloc - before.TotalAlloc; grew > 256<<20 {
		t.Fatalf("bus allocated %d bytes for an oversized pre-auth frame", grew)
	}
	// The bus keeps serving.
	callEcho(t, "right-token", rpcAddr, 3*time.Second)
}

func TestFrameParserLimits(t *testing.T) {
	fp := frameParser{}
	if err := fp.feed(rawGreeting("PLAIN")); err != nil {
		t.Fatalf("greeting: %v", err)
	}
	if err := fp.feed(longCmdHeader(guardHandshakeFrameMax + 1)); !errors.Is(err, errGuardViolation) {
		t.Fatalf("oversized handshake frame: err = %v", err)
	}

	fp = frameParser{}
	_ = fp.feed(rawGreeting("PLAIN"))
	if err := fp.feed([]byte{0x00, 0x01, 'x'}); !errors.Is(err, errGuardViolation) {
		t.Fatalf("message frame during handshake: err = %v", err)
	}

	fp = frameParser{}
	if err := fp.feed(rawGreeting("NULL")); !errors.Is(err, errGuardViolation) {
		t.Fatalf("NULL greeting: err = %v", err)
	}

	// After the two handshake commands, the large limit applies, byte by byte.
	done := false
	fp = frameParser{onHandshake: func() { done = true }}
	stream := append(rawGreeting("PLAIN"), 0x04, 0x01, 'a', 0x04, 0x01, 'b')
	stream = append(stream, 0x02, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x01, 'z') // 1-byte long frame
	for _, b := range stream {
		if err := fp.feed([]byte{b}); err != nil {
			t.Fatalf("valid stream: %v", err)
		}
	}
	if !done {
		t.Fatal("handshake completion not detected")
	}
	if err := fp.feed(longCmdHeader(guardFrameMax + 1)); !errors.Is(err, errGuardViolation) {
		t.Fatalf("oversized post-handshake frame: err = %v", err)
	}
}

// (b) client side: a fake bus announcing a huge frame does not make the
// client allocate it.
func TestGuardClientRejectsOversizedServerFrame(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_, _ = c.Write(append(rawGreeting("PLAIN"), longCmdHeader(16<<30)...))
			go func() { _, _ = io.Copy(io.Discard, c); _ = c.Close() }()
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, err := NewClient(ctx, "tok")
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if _, err := client.CallWithTimeout(ctx, "tcp://"+l.Addr().String(), "echo", 1, 2*time.Second); err == nil {
		t.Fatal("call to a fake bus sending an oversized frame succeeded")
	}
}

func openFDs(t *testing.T) int {
	t.Helper()
	ents, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Skipf("cannot list fds: %v", err)
	}
	return len(ents)
}

// (c) Failed greetings (e.g. old NULL-mechanism peers) must not leak the
// bus-side descriptor.
func TestGuardFailedGreetingsDoNotLeakFDs(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("fd counting uses /proc/self/fd")
	}
	setGuardVar(t, &guardHandshakeTimeout, time.Minute) // closing must not rely on the timeout
	_, rpcAddr, _ := startAuthBus(t, "right-token")
	callEcho(t, "right-token", rpcAddr, 3*time.Second) // warm up lazily opened fds

	before := openFDs(t)
	const n = 40
	for i := 0; i < n; i++ {
		c, err := net.DialTimeout("tcp", strings.TrimPrefix(rpcAddr, "tcp://"), 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Write(rawGreeting("NULL")); err != nil {
			t.Fatal(err)
		}
		waitClosedByPeer(t, c, 2*time.Second)
		_ = c.Close()
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		after := openFDs(t)
		if after-before < 5 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("open fds grew from %d to %d after %d failed greetings", before, after, n)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// The pending-handshake set is capped; the oldest stalled peer is evicted.
func TestGuardEvictsOldestPendingPeer(t *testing.T) {
	setGuardVar(t, &guardHandshakeTimeout, time.Minute)
	setGuardVar(t, &guardMaxPending, 2)
	_, rpcAddr, _ := startAuthBus(t, "right-token")

	first := rawDial(t, rpcAddr)
	time.Sleep(50 * time.Millisecond)
	_ = rawDial(t, rpcAddr)
	_ = rawDial(t, rpcAddr)
	waitClosedByPeer(t, first, 2*time.Second)
}
