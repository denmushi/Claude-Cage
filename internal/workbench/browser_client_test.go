package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
)

func browserClientForTest(t *testing.T, s *Server, transport http.RoundTripper) *browserClient {
	t.Helper()
	client := newBrowserClient(s.lifetimeContext())
	client.http.Transport = transport
	t.Cleanup(client.close)
	return client
}

// Keep the production URL, authentication and redirect policy while routing
// the socket to a private HTTP server. No request reaches the real guest port.
func localBrowserClient(t *testing.T, parent context.Context, server *httptest.Server) *browserClient {
	t.Helper()
	client := newBrowserClient(parent)
	client.http.Transport.(*http.Transport).DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		if address != "127.0.0.1:18500" {
			return nil, fmt.Errorf("unexpected browser address: %s", address)
		}
		return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
	}
	t.Cleanup(client.close)
	return client
}

func TestBrowserClientBoundsCompleteResponseAndRefusesRedirect(t *testing.T) {
	var redirected atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { redirected.Store(true) }))
	defer target.Close()
	guest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "127.0.0.1:18500" || r.Header.Get("Authorization") != "Bearer "+r.URL.Query().Get("token") {
			t.Error("browser destination or per-request credentials changed")
		}
		switch r.URL.Path {
		case "/exact":
			_, _ = io.WriteString(w, strings.Repeat("x", browserResponseLimit))
		case "/large":
			_, _ = io.WriteString(w, strings.Repeat("x", browserResponseLimit+1))
		case "/redirect":
			http.Redirect(w, r, target.URL, http.StatusFound)
		}
	}))
	defer guest.Close()
	client := localBrowserClient(t, context.Background(), guest)
	data, err := client.request(context.Background(), "first", http.MethodGet, "/exact?token=first", nil)
	if err != nil || len(data) != browserResponseLimit {
		t.Fatalf("exact response limit rejected: %d %v", len(data), err)
	}
	if data, err := client.request(context.Background(), "second", http.MethodGet, "/large?token=second", nil); err == nil || data != nil {
		t.Fatal("oversized response was silently truncated")
	}
	if _, err := client.request(context.Background(), "third", http.MethodGet, "/redirect?token=third", nil); err == nil || redirected.Load() {
		t.Fatal("browser redirect was followed")
	}
}

func TestBrowserClientCloseCancelsRequestsAndEvents(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprint("events=", stream), func(t *testing.T) {
			started, guestDone := make(chan struct{}), make(chan struct{})
			guest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, ": ready\n\n")
				w.(http.Flusher).Flush()
				close(started)
				<-r.Context().Done()
				close(guestDone)
			}))
			defer guest.Close()
			client := localBrowserClient(t, context.Background(), guest)
			defer client.close()
			done := make(chan error, 1)
			go func() {
				if stream {
					body, err := client.events(context.Background(), "token")
					if err == nil {
						_, err = io.ReadAll(body)
						body.Close()
					}
					done <- err
				} else {
					_, err := client.request(context.Background(), "token", http.MethodGet, "/tabs", nil)
					done <- err
				}
			}()
			select {
			case <-started:
			case <-time.After(3 * time.Second):
				t.Fatal("guest request did not start")
			}
			client.close()
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("cancelled response appeared complete")
				}
			case <-time.After(3 * time.Second):
				t.Fatal("browser close did not release in-flight response")
			}
			select {
			case <-guestDone:
			case <-time.After(3 * time.Second):
				t.Fatal("guest subscription survived browser close")
			}
			if _, err := client.events(context.Background(), "later-token"); !errors.Is(err, context.Canceled) {
				t.Fatalf("closed browser accepted new subscription: %v", err)
			}
		})
	}
}

func TestBrowserSubscriptionCancellationKeepsClientUsable(t *testing.T) {
	guestDone := make(chan struct{})
	guest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/events" {
			_, _ = io.WriteString(w, `{"ok":true}`)
			return
		}
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		close(guestDone)
	}))
	defer guest.Close()
	lifetime, closeLifetime := context.WithCancel(context.Background())
	defer closeLifetime()
	client := localBrowserClient(t, lifetime, guest)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	body, err := client.events(ctx, "token")
	if err != nil {
		t.Fatal(err)
	}
	defer body.Close()
	cancel()
	select {
	case <-guestDone:
	case <-time.After(3 * time.Second):
		t.Fatal("cancelled subscription stayed connected")
	}
	if _, err := client.request(context.Background(), "next-token", http.MethodGet, "/health", nil); err != nil {
		t.Fatalf("closing a subscription closed the browser client: %v", err)
	}
	closeLifetime()
	if _, err := client.events(context.Background(), "token"); !errors.Is(err, context.Canceled) {
		t.Fatalf("browser accepted request after service lifetime ended: %v", err)
	}
}

func TestBrowserClientLogsControllerAuthSeparately(t *testing.T) {
	profile := t.TempDir()
	previous := diagnostics.Default()
	diagnostics.SetDefault(diagnostics.New(profile))
	t.Cleanup(func() { diagnostics.SetDefault(previous) })
	guest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "token rejected", http.StatusUnauthorized)
	}))
	defer guest.Close()
	client := localBrowserClient(t, context.Background(), guest)
	if _, err := client.request(context.Background(), "token", http.MethodGet, "/health?name=private-file.mov&token=secret-value", nil); err == nil {
		t.Fatal("expected the controller to reject the token")
	}
	log, err := os.ReadFile(filepath.Join(profile, "logs", "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(log)
	if !strings.Contains(text, "operation=/health stage=controller_auth http=401") {
		t.Fatalf("controller auth was not named: %s", text)
	}
	if strings.Contains(text, "stage=ssh_handshake") || strings.Contains(text, "secret-value") || strings.Contains(text, "token rejected") || strings.Contains(text, "private-file.mov") {
		t.Fatalf("controller auth was recorded as an SSH handshake or leaked the response: %s", text)
	}
}

func TestBrowserClientLogsAllowlistedReasonOnly(t *testing.T) {
	profile := t.TempDir()
	previous := diagnostics.Default()
	diagnostics.SetDefault(diagnostics.New(profile))
	t.Cleanup(func() { diagnostics.SetDefault(previous) })

	var currentErr string
	guest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": currentErr})
	}))
	defer guest.Close()

	client := localBrowserClient(t, context.Background(), guest)

	currentErr = "Failed to open new tab - no browser is open"
	if _, err := client.request(context.Background(), "token", http.MethodPost, "/audit", []byte(`{}`)); err == nil {
		t.Fatal("expected audit error for known reason")
	}

	currentErr = "授权页面未能打开"
	if _, err := client.request(context.Background(), "token", http.MethodPost, "/new", []byte(`{}`)); err == nil || !strings.Contains(err.Error(), "未能打开授权页面") {
		t.Fatalf("expected specific login open error, got %v", err)
	}

	currentErr = "Browser window did not change state"
	if _, err := client.request(context.Background(), "token", http.MethodPost, "/new", []byte(`{}`)); err == nil || !strings.Contains(err.Error(), "窗口状态切换超时") {
		t.Fatalf("expected specific visibility timeout error, got %v", err)
	}

	currentErr = "https://private.example/secret-token"
	if _, err := client.request(context.Background(), "token", http.MethodPost, "/audit", []byte(`{}`)); err == nil {
		t.Fatal("expected audit error for unknown reason")
	}
	guest.Close()
	if _, err := client.request(t.Context(), "token", http.MethodGet, "/health?request=private-query-value", nil); err == nil {
		t.Fatal("expected transport error after guest shutdown")
	}

	log, err := os.ReadFile(filepath.Join(profile, "logs", "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(log)
	if !strings.Contains(text, "operation=/audit http=400 reason=Failed to open new tab - no browser is open") {
		t.Fatalf("missing allowlisted diagnostic reason: %s", text)
	}
	if !strings.Contains(text, "operation=/health transport=") {
		t.Fatalf("missing transport diagnostic: %s", text)
	}
	if strings.Contains(text, "private.example") || strings.Contains(text, "secret-token") || strings.Contains(text, "private-query-value") {
		t.Fatalf("guest error or request detail leaked into diagnostics log: %s", text)
	}
}

func TestBrowserClientLogsAuditStageWithoutGuestText(t *testing.T) {
	profile := t.TempDir()
	previous := diagnostics.Default()
	diagnostics.SetDefault(diagnostics.New(profile))
	t.Cleanup(func() { diagnostics.SetDefault(previous) })
	guest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"stage": "attach_target",
			"code":  "cdp_timeout",
			"error": "Browser command timed out: Target.attachToTarget /home/cage/secret-token",
		})
	}))
	defer guest.Close()
	client := localBrowserClient(t, context.Background(), guest)
	_, err := client.request(context.Background(), "token", http.MethodPost, "/audit", []byte(`{}`))
	var class classifiedBrowserError
	if err == nil || !errors.As(err, &class) || class.stage != "attach_target" || class.code != "cdp_timeout" || !strings.Contains(err.Error(), "浏览器控制暂时无响应") {
		t.Fatalf("audit failure was not classified: %v", err)
	}
	log, readErr := os.ReadFile(filepath.Join(profile, "logs", "events.jsonl"))
	if readErr != nil {
		t.Fatal(readErr)
	}
	text := string(log)
	if !strings.Contains(text, "operation=/audit http=500 stage=attach_target code=cdp_timeout") {
		t.Fatalf("missing redacted audit stage: %s", text)
	}
	if strings.Contains(text, "secret-token") || strings.Contains(text, "/home/cage") || strings.Contains(text, "Target.attachToTarget") {
		t.Fatalf("guest exception leaked into diagnostics log: %s", text)
	}
}

func TestBrowserAuditStartupKeepsGuestStageAndControlCode(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("cross-language browser controller check needs Node.js")
	}
	data, err := exec.Command(node, "--input-type=module", "-e", `
import {classifyAuditFailure} from "../cage/browser-audit.mjs";
const {status, ...body} = classifyAuditFailure(new Error("Browser is starting"));
console.log(JSON.stringify({status, body}));`).Output()
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Status int
		Body   json.RawMessage
	}
	if err := json.Unmarshal(data, &result); err != nil || result.Status != http.StatusServiceUnavailable {
		t.Fatalf("bad guest startup classification %s: %v", data, err)
	}
	guest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(result.Status)
		_, _ = w.Write(result.Body)
	}))
	defer guest.Close()
	client := localBrowserClient(t, t.Context(), guest)
	_, err = client.request(t.Context(), "token", http.MethodPost, "/audit", nil)
	detail := browserObservationFailureDetail(t.TempDir(), err)
	if !strings.Contains(detail, "failure_stage=readiness failure_code=not_ready") || browserControlCode(err) != "browser.control.starting" {
		t.Fatalf("lost startup context: %s: %v", detail, err)
	}
}
