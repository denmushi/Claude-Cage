package workbench

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Portable guest-session peer. Hold the startup line until the test releases
// it, then echo the submitted payloads without executing any scripts.
func TestGuestSessionStartupPeer(t *testing.T) {
	if os.Getenv("TEST_GUEST_SESSION_PEER") != "1" {
		return
	}
	if err := os.WriteFile("started", nil, 0600); err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat("release"); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	fmt.Println(guestSessionReady)
	in := bufio.NewReader(os.Stdin)
	for {
		line, err := in.ReadString('\n')
		if err != nil {
			return
		}
		var id, size int
		if _, err := fmt.Sscanf(line, "R %d %d", &id, &size); err != nil {
			return
		}
		data := make([]byte, size)
		if _, err := io.ReadFull(in, data); err != nil {
			return
		}
		if string(data) == "expired" {
			// A cancelled poll reaching this process breaks the live probe.
			return
		}
		fmt.Printf("D %d 0 %d 0\n%s", id, len(data), data)
		if string(data) == "stall" {
			// Acknowledge the next frame header, then stop consuming stdin.
			if _, err := in.ReadString('\n'); err != nil {
				return
			}
			if err := os.WriteFile("blocked", nil, 0600); err != nil {
				t.Fatal(err)
			}
			time.Sleep(4 * time.Second)
			return
		}
	}
}

func startupPeer(t *testing.T) (*guestSession, func(context.Context) *exec.Cmd, <-chan *exec.Cmd, func(), *atomic.Int32) {
	t.Helper()
	dir := t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	starts := &atomic.Int32{}
	started := make(chan *exec.Cmd, 1)
	session := &guestSession{}
	release := func() {
		if err := os.WriteFile(filepath.Join(dir, "release"), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(session.close)
	t.Cleanup(release)
	command := func(ctx context.Context) *exec.Cmd {
		cmd := exec.CommandContext(ctx, self, "-test.run=^TestGuestSessionStartupPeer$")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "TEST_GUEST_SESSION_PEER=1")
		if starts.Add(1) == 1 {
			started <- cmd
		}
		return cmd
	}
	return session, command, started, release, starts
}

// #1527: the first dial and every queued poll must respect their own deadlines.
// A short-lived poll must neither cancel the shared connection nor submit an
// expired command when it finally starts answering.
func TestGuestSessionStartupHonorsCallerDeadline(t *testing.T) {
	session, command, started, release, starts := startupPeer(t)
	run := func(ctx context.Context, script string) error {
		reply, sent, err := session.run(ctx, t.Context(), command, script)
		if script == "expired" {
			if sent || !errors.Is(err, context.DeadlineExceeded) {
				return fmt.Errorf("expired poll sent=%v err=%v", sent, err)
			}
		} else if err != nil || !sent || string(reply.stdout) != script {
			return fmt.Errorf("live poll sent=%v reply=%q err=%v", sent, reply.stdout, err)
		}
		return nil
	}
	runShort := func() error {
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer cancel()
		return run(ctx, "expired")
	}
	ended := make(chan error, 2)
	go func() { ended <- runShort() }()
	<-started
	live := make(chan error, 1)
	go func() { live <- run(t.Context(), "active") }()
	go func() { ended <- runShort() }()
	deadline := time.After(1500 * time.Millisecond)
	for range 2 {
		select {
		case err := <-ended:
			if err != nil {
				t.Fatal(err)
			}
		case <-deadline:
			t.Fatal("expired poll still waiting for the shared SSH handshake")
		}
	}
	release()
	if err := <-live; err != nil {
		t.Fatal(err)
	}
	if err := run(t.Context(), "reuse"); err != nil {
		t.Fatal(err)
	}
	if starts.Load() != 1 {
		t.Fatalf("started %d SSH processes instead of reusing one", starts.Load())
	}
}

func TestGuestSessionCloseDuringStartup(t *testing.T) {
	session, command, started, _, starts := startupPeer(t)
	done := make(chan bool, 1)
	go func() {
		_, sent, err := session.run(t.Context(), t.Context(), command, "pending")
		done <- sent || !errors.Is(err, errGuestSessionEnded)
	}()
	cmd := <-started
	// Wait for a real subprocess before closing. Cancelling between command
	// construction and Start would not exercise process cleanup.
	waitPeerFile(t, cmd, "started")
	closed := make(chan struct{})
	go func() {
		var group sync.WaitGroup
		for range 4 {
			group.Go(session.close)
		}
		group.Wait()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(1500 * time.Millisecond):
		t.Fatal("close waited for an unresponsive handshake")
	}
	if <-done {
		t.Fatal("closed startup admitted a command")
	}
	if starts.Load() != 1 {
		t.Fatal("close triggered a second startup")
	}
	if cmd.ProcessState == nil {
		t.Fatal("SSH process was not reaped on close")
	}
}

func waitPeerFile(t *testing.T, cmd *exec.Cmd, name string) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(cmd.Dir, name)); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("guest session peer did not reach %s", name)
		}
	}
}

// #1743: even after a successful handshake an SSH process can stop reading.
// Neither a writer nor a poll queued behind it may outlive its deadline.
// A possibly submitted frame must never be replayed on another connection.
func TestGuestSessionStalledWriterHonorsDeadlines(t *testing.T) {
	session, command, started, release, starts := startupPeer(t)
	release()
	if _, sent, err := session.run(t.Context(), t.Context(), command, "stall"); err != nil || !sent {
		t.Fatal(err)
	}
	cmd := <-started
	type outcome struct {
		sent bool
		err  error
	}
	large := make(chan outcome, 1)
	go func() {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		_, sent, err := session.runInput(ctx, t.Context(), command, "rpc", make([]byte, 1<<20), 64<<10)
		large <- outcome{sent, err}
	}()
	waitPeerFile(t, cmd, "blocked")
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	begin := time.Now()
	_, sent, err := session.run(ctx, t.Context(), command, "poll")
	if sent || !errors.Is(err, context.DeadlineExceeded) || time.Since(begin) > 750*time.Millisecond {
		t.Errorf("queued poll sent=%v err=%v elapsed=%v", sent, err, time.Since(begin))
	}
	select {
	case result := <-large:
		if !result.sent || !errors.Is(result.err, context.DeadlineExceeded) {
			t.Fatalf("in-flight request could be replayed: %+v", result)
		}
	case <-time.After(1500 * time.Millisecond):
		t.Fatal("writer stayed blocked after its deadline")
	}
	if _, sent, err := session.run(t.Context(), t.Context(), command, "next"); sent || !errors.Is(err, errGuestSessionEnded) || starts.Load() != 1 {
		t.Fatalf("new poll did not fall back after stalled pipe: sent=%v err=%v starts=%d", sent, err, starts.Load())
	}
}

// Closing the environment must also interrupt a pipe write when the caller
// has no deadline. Wait for the real child to read the request header first.
func TestGuestSessionCloseDuringWrite(t *testing.T) {
	session, command, started, release, _ := startupPeer(t)
	release()
	if _, sent, err := session.run(t.Context(), t.Context(), command, "stall"); err != nil || !sent {
		t.Fatal(err)
	}
	cmd := <-started
	done := make(chan error, 1)
	go func() {
		_, _, err := session.runInput(t.Context(), t.Context(), command, "rpc", make([]byte, 1<<20), 64<<10)
		done <- err
	}()
	waitPeerFile(t, cmd, "blocked")
	closed := make(chan struct{})
	go func() { session.close(); close(closed) }()
	deadline := time.After(1500 * time.Millisecond)
	select {
	case <-closed:
		if cmd.ProcessState == nil {
			t.Fatal("close did not reap the non-reading process")
		}
	case <-deadline:
		t.Fatal("close blocked on the stalled writer")
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a write to a stopped process succeeded")
		}
	case <-deadline:
		t.Fatal("pending write survived close")
	}
}
