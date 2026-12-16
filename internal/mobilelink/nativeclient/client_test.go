package nativeclient

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/mobilelink"
)

func TestResumeRebindsReclaimedLoopbackListener(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "mobile.html"), []byte("<!doctype html><html>ok</html>"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := &Client{}
	launchURL, err := c.StartUI(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	base := strings.SplitN(launchURL, "/link-bootstrap", 2)[0]
	resp, err := http.Get(base + "/link-bootstrap")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 before reclaim, got %d", resp.StatusCode)
	}

	// Simulate iOS reclaiming the listening socket while the app is suspended.
	c.mu.Lock()
	oldListener := c.listener
	c.mu.Unlock()
	if err := oldListener.Close(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		cleared := c.listener == nil
		c.mu.Unlock()
		if cleared {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	if !c.Resume() {
		t.Fatal("Resume failed to rebind reclaimed loopback listener")
	}

	resp, err = http.Get(base + "/link-bootstrap")
	if err != nil {
		t.Fatalf("loopback request failed after Resume: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 after Resume, got %d", resp.StatusCode)
	}
}

func TestNativeUIRecoversLostCookieWithOneUseEntry(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "mobile.html"), []byte("workspace"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := &Client{recoverLink: func(context.Context) (*mobilelink.Client, error) {
		return nil, net.ErrClosed // The remote computer is offline, the local UI must still work.
	}}
	defer c.Close()
	initial, err := c.StartUI(dir)
	if err != nil {
		t.Fatal(err)
	}
	origin, _, _ := strings.Cut(initial, "/link-bootstrap#")
	request := func(req *http.Request, want int) []*http.Cookie {
		t.Helper()
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != want {
			t.Fatalf("%s returned %d, want %d", req.URL.Path, res.StatusCode, want)
		}
		return res.Cookies()
	}
	exchange := func(entry string, want int) *http.Cookie {
		t.Helper()
		u, err := url.Parse(entry)
		if err != nil || u.Fragment == "" || entry != origin+"/link-bootstrap#"+u.Fragment {
			t.Fatal("entry must keep the original loopback origin and a private fragment")
		}
		req, _ := http.NewRequest(http.MethodPost, origin+"/link-session", strings.NewReader(`{"token":"`+u.Fragment+`"}`))
		req.Header.Set("Origin", origin)
		cookies := request(req, want)
		if want == http.StatusNoContent {
			if len(cookies) != 1 || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode {
				t.Fatal("missing private local session")
			}
			return cookies[0]
		}
		if len(cookies) != 0 {
			t.Fatal("invalid entry received a cookie")
		}
		return nil
	}
	load := func(cookie *http.Cookie, want int) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, origin+"/mobile.html", nil)
		if cookie != nil {
			req.AddCookie(cookie)
		}
		request(req, want)
	}
	load(exchange(initial, http.StatusNoContent), http.StatusOK)
	c.Suspend()
	if c.RenewUI() != "" {
		t.Fatal("suspended client issued a new entry")
	}
	if !c.Resume() {
		t.Fatal("could not resume local listener")
	}
	load(nil, http.StatusUnauthorized)
	exchange(initial, http.StatusUnauthorized)
	stale, fresh := c.RenewUI(), c.RenewUI()
	exchange(stale, http.StatusUnauthorized)
	load(exchange(fresh, http.StatusNoContent), http.StatusOK)
	exchange(fresh, http.StatusUnauthorized)
	load(nil, http.StatusUnauthorized)
	c.Close()
	if c.RenewUI() != "" {
		t.Fatal("closed client issued a new entry")
	}
}

func TestSuspendBlocksRecoveryAndCancelsInFlightDial(t *testing.T) {
	lifetime, cancel := context.WithCancel(context.Background())
	defer cancel()

	dialStarted := make(chan struct{}, 1)
	dialCanceled := make(chan struct{}, 1)
	var dials atomic.Int32

	c := &Client{
		lifetime: lifetime,
		cancel:   cancel,
		recoverLink: func(ctx context.Context) (*mobilelink.Client, error) {
			n := dials.Add(1)
			if n == 1 {
				dialStarted <- struct{}{}
				<-ctx.Done()
				dialCanceled <- struct{}{}
				return nil, ctx.Err()
			}
			dialStarted <- struct{}{}
			return nil, errors.New("dial attempted after resume")
		},
	}

	errCh := make(chan error, 1)
	go func() {
		_, err := c.Do(context.Background(), http.MethodGet, "/api/mobile/cli/projects", nil)
		errCh <- err
	}()

	select {
	case <-dialStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("in-flight recovery did not start")
	}

	c.Suspend()

	select {
	case <-dialCanceled:
	case <-time.After(2 * time.Second):
		t.Fatal("Suspend did not cancel in-flight recovery")
	}
	if err := <-errCh; err == nil {
		t.Fatal("expected in-flight recovery to fail after Suspend")
	}

	// While suspended, new reads must fail immediately without calling recoverLink.
	if _, err := c.Do(context.Background(), http.MethodGet, "/api/mobile/cli/projects", nil); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("expected net.ErrClosed while suspended, got %v", err)
	}
	if got := dials.Load(); got != 1 {
		t.Fatalf("expected no recovery dial while suspended, got %d dials", got)
	}

	// Resume clears suspension and permits recovery again.
	if !c.Resume() {
		t.Fatal("Resume returned false with no UI listener")
	}
	select {
	case <-dialStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("Resume did not re-enable recovery")
	}
}

func TestResumeDoesNotWaitForSuspendedRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		defer close(release)
		var dials atomic.Int32
		c := &Client{recoverLink: func(ctx context.Context) (*mobilelink.Client, error) {
			if dials.Add(1) == 1 {
				<-ctx.Done()
				// The cancelled transport can still be unwinding when iOS resumes.
				<-release
				return nil, ctx.Err()
			}
			return nil, errors.New("relay offline")
		}}
		defer c.Close()
		go c.Do(context.Background(), http.MethodGet, "/api/mobile/cli/projects", nil)
		synctest.Wait()
		c.Suspend()
		time.Sleep(12 * time.Hour)
		start := time.Now()
		ok := c.Resume()
		synctest.Wait()
		if !ok || dials.Load() != 2 || time.Since(start) > time.Second {
			t.Fatalf("foreground failed to start a fresh lookup after %s, attempts=%d", time.Since(start), dials.Load())
		}
	})
}

func TestSlowComputerDoesNotBlockForegroundOrNextSuspend(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var slowLookups, activeLookups atomic.Int32
		var canceled atomic.Bool
		slow := &Client{recoverLink: func(ctx context.Context) (*mobilelink.Client, error) {
			slowLookups.Add(1)
			<-ctx.Done()
			canceled.Store(true)
			return nil, ctx.Err()
		}}
		active := &Client{recoverLink: func(ctx context.Context) (*mobilelink.Client, error) {
			activeLookups.Add(1)
			return nil, errors.New("test lookup")
		}}
		// Both native shells restore their computers on a single serial queue.
		for _, c := range []*Client{slow, active} {
			c.Suspend()
			defer c.Close()
			defer c.Suspend()
		}
		start := time.Now()
		for _, c := range []*Client{slow, active} {
			if !c.Resume() {
				t.Fatal("local workspace was discarded")
			}
		}
		go slow.Do(t.Context(), http.MethodGet, "/api/mobile/cli/projects", nil)
		synctest.Wait()
		if elapsed := time.Since(start); elapsed > time.Second || activeLookups.Load() != 1 || slowLookups.Load() != 1 {
			t.Fatalf("foreground took %v, selected lookups=%d slow lookups=%d", elapsed, activeLookups.Load(), slowLookups.Load())
		}
		slow.Suspend()
		synctest.Wait()
		if !canceled.Load() {
			t.Fatal("backgrounding left the slow lookup running")
		}
	})
}
