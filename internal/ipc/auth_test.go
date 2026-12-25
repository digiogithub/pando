// Copyright 2025 The Pando Authors. All rights reserved.
// Use of this source code is governed by a MIT-style license.

package ipc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/go-zeromq/zmq4"
)

// startAuthBus starts a bus protected by token with an "echo" method.
func startAuthBus(t *testing.T, token string) (pubAddr, rpcAddr string, bus *Bus) {
	t.Helper()
	pub, rpc, err := FindFreePorts()
	if err != nil {
		t.Skipf("no free ports: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	bus = NewBus("auth-test", token)
	bus.RegisterMethod("echo", func(_ context.Context, _ string, p json.RawMessage) (json.RawMessage, error) {
		return p, nil
	})
	if err := bus.Start(ctx, pub, rpc); err != nil {
		cancel()
		t.Fatalf("bus.Start: %v", err)
	}
	t.Cleanup(func() { _ = bus.Shutdown(); cancel() })
	return bus.PubAddr, bus.RPCAddr, bus
}

func TestBusRejectsWrongToken(t *testing.T) {
	_, rpcAddr, _ := startAuthBus(t, "right-token")

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client, err := NewClient(ctx, "wrong-token")
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	_, err = client.CallWithTimeout(ctx, rpcAddr, "echo", "hi", 2*time.Second)
	if !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("RPC with a wrong token: %v, want ErrUnauthorized", err)
	}
}

func TestBusRejectsTokenlessNullPeer(t *testing.T) {
	pubAddr, rpcAddr, bus := startAuthBus(t, "right-token")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// An old (token-less) client speaks the NULL mechanism.
	dealer := zmq4.NewDealer(ctx, zmq4.WithDialerMaxRetries(0), zmq4.WithDialerTimeout(2*time.Second))
	defer dealer.Close()
	if err := dealer.Dial(rpcAddr); err == nil {
		t.Fatal("a NULL-security DEALER must not complete the handshake with the ROUTER")
	}

	sub := zmq4.NewSub(ctx, zmq4.WithDialerMaxRetries(0), zmq4.WithDialerTimeout(2*time.Second))
	defer sub.Close()
	if err := sub.Dial(pubAddr); err == nil {
		t.Fatal("a NULL-security SUB must not complete the handshake with the PUB")
	}
	_ = bus
}

func TestBusAcceptsRightToken(t *testing.T) {
	pubAddr, rpcAddr, bus := startAuthBus(t, "right-token")

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client, err := NewClient(ctx, "right-token")
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	raw, err := client.CallWithTimeout(ctx, rpcAddr, "echo", "hi", 3*time.Second)
	if err != nil {
		t.Fatalf("RPC with the right token: %v", err)
	}
	if string(raw) != `"hi"` {
		t.Fatalf("echo = %s", raw)
	}

	ch, err := client.SubscribeTo(pubAddr, "auth.")
	if err != nil {
		t.Fatalf("subscribe with the right token: %v", err)
	}
	// PUB/SUB has no delivery guarantee before the subscription propagates:
	// publish until one event arrives.
	deadline := time.After(5 * time.Second)
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case env := <-ch:
			if env.Topic != "auth.test" {
				t.Fatalf("topic = %q", env.Topic)
			}
			return
		case <-tick.C:
			_ = bus.Publish("auth.test", map[string]string{"k": "v"})
		case <-deadline:
			t.Fatal("no event received with the right token")
		}
	}
}

func TestBusWrongTokenSubscriberGetsNoEvents(t *testing.T) {
	pubAddr, _, bus := startAuthBus(t, "right-token")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client, err := NewClient(ctx, "wrong-token")
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	ch, err := client.SubscribeTo(pubAddr)
	if err == nil {
		// Must never deliver anything.
		for i := 0; i < 10; i++ {
			_ = bus.Publish("auth.test", "secret")
			select {
			case env, ok := <-ch:
				if ok {
					t.Fatalf("unauthenticated subscriber received %q", env.Topic)
				}
			case <-time.After(50 * time.Millisecond):
			}
		}
	}
}

func TestBusAndClientRequireToken(t *testing.T) {
	if _, err := NewClient(context.Background(), ""); !errors.Is(err, ErrNoToken) {
		t.Fatalf("NewClient without token: %v, want ErrNoToken", err)
	}
	pub, rpc, err := FindFreePorts()
	if err != nil {
		t.Skip(err)
	}
	bus := NewBus("no-token", "")
	if err := bus.Start(context.Background(), pub, rpc); !errors.Is(err, ErrNoToken) {
		_ = bus.Shutdown()
		t.Fatalf("Bus.Start without token: %v, want ErrNoToken", err)
	}
	if err := StartBusWithRetry(context.Background(), NewBus("no-token", ""), pub, rpc); !errors.Is(err, ErrNoToken) {
		t.Fatalf("StartBusWithRetry without token: %v, want ErrNoToken", err)
	}
}

func TestEnsureTokenCreatesPrivateStableToken(t *testing.T) {
	dir := t.TempDir()
	tok, err := EnsureToken(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(tok) != 2*tokenBytes {
		t.Fatalf("token length %d", len(tok))
	}
	if runtime.GOOS != "windows" {
		st, err := os.Stat(TokenFilePath(dir))
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != 0o600 {
			t.Fatalf("token file mode %o, want 600", st.Mode().Perm())
		}
		dst, err := os.Stat(filepath.Dir(TokenFilePath(dir)))
		if err != nil {
			t.Fatal(err)
		}
		if dst.Mode().Perm() != 0o700 {
			t.Fatalf("token dir mode %o, want 700", dst.Mode().Perm())
		}
	}

	// Stable: a second EnsureToken (a restart, or a promoted follower) and a
	// LoadToken (a client) see the same token.
	again, err := EnsureToken(dir)
	if err != nil || again != tok {
		t.Fatalf("EnsureToken again = %q, %v; want %q", again, err, tok)
	}
	loaded, err := LoadToken(dir)
	if err != nil || loaded != tok {
		t.Fatalf("LoadToken = %q, %v; want %q", loaded, err, tok)
	}
}

func TestEnsureTokenConcurrentAgree(t *testing.T) {
	dir := t.TempDir()
	const n = 16
	var wg sync.WaitGroup
	toks := make([]string, n)
	errs := make([]error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			toks[i], errs[i] = EnsureToken(dir)
		}(i)
	}
	wg.Wait()
	for i := 0; i < n; i++ {
		if errs[i] != nil {
			t.Fatalf("EnsureToken[%d]: %v", i, errs[i])
		}
		if toks[i] != toks[0] {
			t.Fatalf("concurrent EnsureToken disagree: %q vs %q", toks[i], toks[0])
		}
	}
}

func TestLoadTokenMissing(t *testing.T) {
	if _, err := LoadToken(t.TempDir()); !os.IsNotExist(err) {
		t.Fatalf("LoadToken on a fresh dir: %v, want not-exist", err)
	}
	if _, err := NewClientForWorkdir(context.Background(), t.TempDir()); err == nil {
		t.Fatal("NewClientForWorkdir without a token file must fail")
	}
}

func TestTokenFilePermissiveIsRejectedAndRotated(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix permission bits")
	}
	dir := t.TempDir()
	tok, err := EnsureToken(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(TokenFilePath(dir), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadToken(dir); !errors.Is(err, ErrTokenInsecure) {
		t.Fatalf("LoadToken on a 0644 file: %v, want ErrTokenInsecure", err)
	}
	fresh, err := EnsureToken(dir)
	if err != nil {
		t.Fatal(err)
	}
	if fresh == tok {
		t.Fatal("a leaked (world-readable) token must be rotated")
	}
	st, _ := os.Stat(TokenFilePath(dir))
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("rotated token mode %o", st.Mode().Perm())
	}
}

// TestTokenReusedAcrossPromotion simulates a failover: the leader's bus goes
// away and a follower binds a new bus with EnsureToken on the same workdir.
// A client created before the promotion (holding the old token) still works.
func TestTokenReusedAcrossPromotion(t *testing.T) {
	dir := t.TempDir()
	leaderTok, err := EnsureToken(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	followerClient, err := NewClientForWorkdir(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer followerClient.Close()

	pub, rpc, err := FindFreePorts()
	if err != nil {
		t.Skip(err)
	}
	leader := NewBus("leader", leaderTok)
	leader.RegisterMethod("echo", func(_ context.Context, _ string, p json.RawMessage) (json.RawMessage, error) { return p, nil })
	if err := leader.Start(ctx, pub, rpc); err != nil {
		t.Fatal(err)
	}
	endpoint := fmt.Sprintf("tcp://127.0.0.1:%d", rpc)
	if _, err := followerClient.CallWithTimeout(ctx, endpoint, "echo", 1, 3*time.Second); err != nil {
		t.Fatalf("call leader: %v", err)
	}
	_ = leader.Shutdown()
	followerClient.evictDealer(endpoint)

	// Promotion: the new leader reads the token again (as PromoteToPrimary does).
	promotedTok, err := EnsureToken(dir)
	if err != nil {
		t.Fatal(err)
	}
	if promotedTok != leaderTok {
		t.Fatal("the promoted leader must reuse the workdir token")
	}
	promoted := NewBus("promoted", promotedTok)
	promoted.RegisterMethod("echo", func(_ context.Context, _ string, p json.RawMessage) (json.RawMessage, error) { return p, nil })
	if err := StartBusWithRetry(ctx, promoted, pub, rpc); err != nil {
		t.Fatal(err)
	}
	defer promoted.Shutdown()
	if _, err := followerClient.CallWithTimeout(ctx, endpoint, "echo", 2, 3*time.Second); err != nil {
		t.Fatalf("call promoted leader with the pre-promotion client: %v", err)
	}
}
