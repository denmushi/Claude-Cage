package workbench

import (
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func installMockBrowserTransport(s *Server, fn roundTripFunc) {
	c := newBrowserClient(s.lifetimeContext())
	c.http.Transport = fn
	s.mu.Lock()
	s.browserControl = c
	s.mu.Unlock()
}

func okHealthResponse() *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(`{"ok":true}`)),
	}
}

func TestCheckEnvironmentHealthRetriesOnceAfterTransientFailure(t *testing.T) {
	s := testServer(t)
	var calls atomic.Int32
	installMockBrowserTransport(s, func(r *http.Request) (*http.Response, error) {
		if calls.Add(1) == 1 {
			return nil, errors.New("stale ssh pipe closed")
		}
		return okHealthResponse(), nil
	})
	if err := s.checkEnvironmentHealth("token"); err != nil {
		t.Fatalf("expected second health attempt to succeed, got: %v", err)
	}
	if calls.Load() != 2 {
		t.Fatalf("calls = %d, want 2", calls.Load())
	}
}

func TestMonitorHealthTickRequiresConsecutiveFailuresWhileVMRunning(t *testing.T) {
	s := testServer(t)
	s.clientOnly = true
	s.mu.Lock()
	s.ready = true
	s.mu.Unlock()

	marker := filepath.Join(s.instanceDir(), "cage-running.json")
	if err := writePrivate(marker, map[string]int{"pid": os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	if !s.vmRunning() {
		t.Fatal("test fixture expected vmRunning() to be true")
	}

	var fail atomic.Bool
	fail.Store(true)
	installMockBrowserTransport(s, func(r *http.Request) (*http.Response, error) {
		if fail.Load() {
			return nil, errors.New("transient ssh timeout")
		}
		return okHealthResponse(), nil
	})

	failures := 0
	// First failed tick while VM is running must keep s.ready true.
	s.monitorHealthTick("token", &failures)
	if !s.ready || failures != 1 {
		t.Fatalf("after 1 transient tick: ready=%t failures=%d, want ready=true failures=1", s.ready, failures)
	}
	// A healthy tick resets the failure counter.
	fail.Store(false)
	s.monitorHealthTick("token", &failures)
	if !s.ready || failures != 0 {
		t.Fatalf("after recovery tick: ready=%t failures=%d, want ready=true failures=0", s.ready, failures)
	}
	// Two consecutive failed ticks mark the environment unready.
	fail.Store(true)
	s.monitorHealthTick("token", &failures)
	if !s.ready {
		t.Fatal("should still be ready after first tick of second streak")
	}
	s.monitorHealthTick("token", &failures)
	if s.ready || failures != 0 {
		t.Fatalf("after 2 consecutive failed ticks: ready=%t failures=%d, want ready=false failures=0", s.ready, failures)
	}

	// When the VM is actually stopped, even the first failed tick drops s.ready immediately.
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.ready = true
	s.mu.Unlock()
	s.monitorHealthTick("token", &failures)
	if s.ready {
		t.Fatal("stopped VM must drop s.ready on the first failed health tick")
	}

	// Verify attachContext provides a wider deadline than the 5s controlContext.
	ctx, cancel := s.attachContext()
	defer cancel()
	deadline, ok := ctx.Deadline()
	if !ok || time.Until(deadline) < 10*time.Second {
		t.Fatalf("attachContext deadline too short: ok=%t remaining=%v", ok, time.Until(deadline))
	}
}
