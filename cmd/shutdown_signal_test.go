//go:build !windows

package cmd

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

// exitRecorder stands in for os.Exit and reports the exit code it was called
// with on a channel.
func exitRecorder() (func(int), <-chan int) {
	codes := make(chan int, 1)
	return func(code int) { codes <- code }, codes
}

// A signal delivered while the command starts up must end the shutdown
// context instead of taking the default action (killing the process), and arm
// the watchdog.
func TestWatchShutdownSignalEndsContextAndArmsWatchdog(t *testing.T) {
	exit, codes := exitRecorder()
	ctx, _, release := watchShutdown("Test", 50*time.Millisecond, exit, syscall.SIGUSR1)
	defer release()

	if err := syscall.Kill(syscall.Getpid(), syscall.SIGUSR1); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown context not done after the signal")
	}
	select {
	case code := <-codes:
		if code != 1 {
			t.Fatalf("watchdog exit code = %d, want 1", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("watchdog did not fire after a signal")
	}
}

// request (a parent-gone shutdown, for example) behaves like a signal.
func TestWatchShutdownRequestArmsWatchdog(t *testing.T) {
	exit, codes := exitRecorder()
	ctx, request, release := watchShutdown("Test", 10*time.Millisecond, exit, syscall.SIGUSR1)
	defer release()

	request()
	<-ctx.Done()
	select {
	case <-codes:
	case <-time.After(5 * time.Second):
		t.Fatal("watchdog did not fire after a shutdown request")
	}
}

// A command that returns without any shutdown request (the desktop window was
// closed) must not be force-exited by the watchdog afterwards.
func TestWatchShutdownReleaseDisarmsWatchdog(t *testing.T) {
	exit, codes := exitRecorder()
	ctx, _, release := watchShutdown("Test", 10*time.Millisecond, exit, syscall.SIGUSR1)

	release()
	release() // idempotent
	<-ctx.Done()
	select {
	case code := <-codes:
		t.Fatalf("watchdog fired with code %d after a normal release", code)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestServeUntilShutdownWaitsForTheStop(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	closing := make(chan struct{})
	finished := false
	err := serveUntilShutdown(ctx,
		func() error { cancel(); <-closing; return http.ErrServerClosed },
		func(context.Context) error {
			close(closing) // Start returns here, as in net/http
			time.Sleep(50 * time.Millisecond)
			finished = true
			return nil
		})
	if err != nil || !finished {
		t.Errorf("err = %v, finished = %v", err, finished)
	}
}

func TestServeUntilShutdownReturnsAFailedStart(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	want := errors.New("port in use")
	err := serveUntilShutdown(ctx, func() error { return want }, func(context.Context) error { return nil })
	if !errors.Is(err, want) {
		t.Errorf("err = %v", err)
	}
}

// The test runs itself as the process to stop.
func TestTheSecondSignalEndsTheProcess(t *testing.T) {
	if os.Getenv("TEST_SHUTDOWN_CHILD") == "1" {
		ctx, _, release := watchShutdown("Test", time.Minute, os.Exit, syscall.SIGTERM)
		defer release()
		_, _ = os.Stdout.WriteString("r")
		<-ctx.Done()
		_, _ = os.Stdout.WriteString("s")
		time.Sleep(30 * time.Second) // a slow shutdown
		return
	}
	child := exec.Command(os.Args[0], "-test.run=^TestTheSecondSignalEndsTheProcess$")
	child.Env = append(os.Environ(), "TEST_SHUTDOWN_CHILD=1")
	out, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = child.Process.Kill() }()
	mark := make([]byte, 1)
	for range 2 { // ready, then shutting down
		if _, err := out.Read(mark); err != nil {
			t.Fatal(err)
		}
		_ = child.Process.Signal(syscall.SIGTERM)
	}
	ended := make(chan error, 1)
	go func() { ended <- child.Wait() }()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case <-ended:
			return
		case <-deadline:
			t.Fatal("more signals did not end the process")
		case <-time.After(100 * time.Millisecond):
			_ = child.Process.Signal(syscall.SIGTERM)
		}
	}
}
