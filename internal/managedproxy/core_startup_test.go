package managedproxy

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestWaitForCoreReadyFailsFastWhenProcessExits(t *testing.T) {
	exited := make(chan struct{})
	close(exited)
	checks := 0
	start := time.Now()
	err := waitForCoreReady(context.Background(), exited, 15*time.Second, func() error {
		checks++
		return errors.New("not ready")
	})
	if !errors.Is(err, errCoreExitedDuringStart) || checks != 0 || time.Since(start) > time.Second {
		t.Fatalf("err=%v checks=%d elapsed=%s", err, checks, time.Since(start))
	}
}

func TestWaitForCoreReadyDoesNotPublishExitedProcess(t *testing.T) {
	exited := make(chan struct{})
	err := waitForCoreReady(context.Background(), exited, time.Second, func() error {
		close(exited)
		return nil
	})
	if !errors.Is(err, errCoreExitedDuringStart) {
		t.Fatalf("got %v after core exited during readiness check", err)
	}
}

func TestWaitForCoreReadyTimesOutWithLastError(t *testing.T) {
	exited := make(chan struct{})
	start := time.Now()
	err := waitForCoreReady(context.Background(), exited, 200*time.Millisecond, func() error {
		return errors.New("socket missing")
	})
	elapsed := time.Since(start)
	if err == nil || errors.Is(err, errCoreExitedDuringStart) || !strings.Contains(err.Error(), "启动超时") {
		t.Fatal(err)
	}
	if elapsed < 150*time.Millisecond {
		t.Fatalf("timeout returned too early: %s", elapsed)
	}
}

func TestWaitForCoreReadyReturnsWhenReady(t *testing.T) {
	exited := make(chan struct{})
	if err := waitForCoreReady(context.Background(), exited, time.Second, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	select {
	case <-exited:
		t.Fatal("a ready core closed the process exit channel")
	default:
	}
}

func TestWaitForCoreReadyHonorsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := waitForCoreReady(ctx, make(chan struct{}), time.Minute, func() error { return errors.New("not ready") })
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestStopDarwinServiceWaitsOnlyForItsOwnProcess(t *testing.T) {
	profile := t.TempDir()
	held, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	port := held.Addr().(*net.TCPAddr).Port
	if err := os.MkdirAll(Dir(profile), 0700); err != nil {
		t.Fatal(err)
	}
	config := []byte(fmt.Sprintf("mixed-port: %d\n", port))
	if err := os.WriteFile(filepath.Join(Dir(profile), "config.yaml"), config, 0600); err != nil {
		t.Fatal(err)
	}

	err = stopDarwinService(profile, func() error { return errors.New("bootout failed") }, func() bool { return true })
	if err == nil || err.Error() != "未能停止 Cage 专属代理进程" {
		t.Fatalf("bootout failure: %v", err)
	}

	start := time.Now()
	if err := stopDarwinService(profile, func() error { return nil }, func() bool { return false }); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 150*time.Millisecond {
		t.Fatal("a foreign listener was treated as our core still exiting")
	}

	var alive atomic.Bool
	alive.Store(true)
	done := make(chan error, 1)
	go func() {
		done <- stopDarwinService(profile, func() error { return nil }, alive.Load)
	}()
	select {
	case err := <-done:
		t.Fatalf("returned while our process still held the port: %v", err)
	case <-time.After(120 * time.Millisecond):
	}
	alive.Store(false)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("did not return after our process exited")
	}

	waitWhileOwnProcessHoldsPort(port, 80*time.Millisecond, func() bool { return true })
}

func TestLaunchdJobPID(t *testing.T) {
	sample := "gui/501/local.example = {\n\tpid = 4242\n\tstate = running\n}\n"
	if launchdJobPID(sample) != 4242 {
		t.Fatalf("pid = %d", launchdJobPID(sample))
	}
	if launchdJobPID("pid = 1\n") != 0 || launchdJobPID("state = running\n") != 0 {
		t.Fatal("accepted a missing or implausible pid")
	}
	if runtime.GOOS == "darwin" && (!launchdProcessAlive(os.Getpid()) || launchdProcessAlive(0)) {
		t.Fatal("process liveness check mismatched this process")
	}
}
