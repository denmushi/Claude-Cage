package workbench

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"golang.org/x/crypto/ssh"
)

func testGuestSSH(t *testing.T, s *Server, ports map[uint32]string) *atomic.Int32 {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	_, key, _ := ed25519.GenerateKey(rand.Reader)
	signer, _ := ssh.NewSignerFromKey(key)
	config := &ssh.ServerConfig{NoClientAuth: true}
	config.AddHostKey(signer)
	var connections atomic.Int32
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				server, channels, requests, err := ssh.NewServerConn(conn, config)
				if err != nil {
					conn.Close()
					return
				}
				defer server.Close()
				connections.Add(1)
				go ssh.DiscardRequests(requests)
				for incoming := range channels {
					var target struct {
						Host       string
						Port       uint32
						Origin     string
						OriginPort uint32
					}
					if incoming.ChannelType() != "direct-tcpip" || ssh.Unmarshal(incoming.ExtraData(), &target) != nil || target.Host != "127.0.0.1" || ports[target.Port] == "" {
						_ = incoming.Reject(ssh.Prohibited, "unexpected destination")
						continue
					}
					channel, requests, err := incoming.Accept()
					if err != nil {
						return
					}
					go ssh.DiscardRequests(requests)
					remote, err := net.Dial("tcp", ports[target.Port])
					if err != nil {
						channel.Close()
						return
					}
					go func() { _, _ = io.Copy(remote, channel); remote.Close(); channel.Close() }()
					go func() { _, _ = io.Copy(channel, remote); remote.Close(); channel.Close() }()
				}
			}()
		}
	}()
	dir := s.instanceDir()
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	sshConfig := fmt.Sprintf("Host *\n HostName 127.0.0.1\n Port %d\n User cage\n StrictHostKeyChecking no\n UserKnownHostsFile %s\n", listener.Addr().(*net.TCPAddr).Port, os.DevNull)
	if err := os.WriteFile(filepath.Join(dir, "ssh.config"), []byte(sshConfig), 0600); err != nil {
		t.Fatal(err)
	}
	return &connections
}

func TestBrowserUsesInstanceSSHWithHostPortOccupied(t *testing.T) {
	var leaked atomic.Bool
	unrelated := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		leaked.Store(true)
		http.Error(w, "unrelated application", http.StatusForbidden)
	}))
	defer unrelated.Close()
	streamClosed := make(chan struct{})
	guest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer isolated-test-token" {
			t.Error("guest request lost authentication")
		}
		if r.URL.Path == "/events" {
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			close(streamClosed)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer guest.Close()
	s := testServer(t)
	connections := testGuestSSH(t, s, map[uint32]string{18500: guest.Listener.Addr().String()})
	client := s.browserClient()
	defer client.close()
	// Model an occupied host port at the socket boundary without binding or
	// contacting an existing host service. The production SSH dialer ignores
	// this host address; the old TCP dialer reaches the unrelated application.
	transport := client.http.Transport.(*http.Transport)
	dial := transport.DialContext
	transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return dial(ctx, network, unrelated.Listener.Addr().String())
	}
	// Exercise the real SSH transport with time for a cold OpenSSH process.
	// The interactive /tabs deadline is independent of which endpoint is used.
	response, err := client.open(t.Context(), "isolated-test-token", http.MethodGet, "/tabs", "", nil, 0, 30*time.Second)
	if err != nil {
		t.Fatalf("open browser via instance SSH: %v (SSH=%d host-port-contacted=%t)", err, connections.Load(), leaked.Load())
	}
	data, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil || response.StatusCode != http.StatusOK || string(data) != `{"ok":true}` || connections.Load() == 0 || leaked.Load() {
		t.Fatalf("browser did not use instance SSH: status=%d data=%q err=%v SSH=%d host-port-contacted=%t", response.StatusCode, data, err, connections.Load(), leaked.Load())
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	body, err := client.events(ctx, "isolated-test-token")
	if err != nil {
		t.Fatal(err)
	}
	defer body.Close()
	client.close()
	select {
	case <-streamClosed:
		if err := ctx.Err(); err != nil {
			t.Fatalf("subscription context expired before client closure was confirmed: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("SSH browser subscription survived client closure")
	}
}

func TestBrowserDisplaysUseTheirOwnProfileSSH(t *testing.T) {
	control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(control.Close)
	// When the old shared port is free, give it a listener that records any
	// attempted connection. It may already belong to a running local Cage.
	var leaked atomic.Bool
	if old, err := net.Listen("tcp4", "127.0.0.1:15900"); err == nil {
		t.Cleanup(func() { _ = old.Close() })
		go func() {
			conn, err := old.Accept()
			if err == nil {
				leaked.Store(true)
				_ = conn.Close()
			}
		}()
	}
	for _, marker := range []string{"first display", "second display"} {
		s := testServer(t)
		s.ready = true
		s.credentials.Token = "display-regression-test"
		t.Cleanup(s.browserClient().close)
		guest, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = guest.Close() })
		guestClosed := make(chan struct{})
		go func() {
			defer close(guestClosed)
			conn, err := guest.Accept()
			if err != nil {
				return
			}
			defer conn.Close()
			_, _ = io.WriteString(conn, marker)
			_, _ = io.Copy(io.Discard, conn)
		}()
		testGuestSSH(t, s, map[uint32]string{18500: control.Listener.Addr().String(), 15900: guest.Addr().String()})
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			s.vnc(w, r)
		}))
		t.Cleanup(server.Close)
		s.origin = server.URL
		ws, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http")+"/api/vnc", http.Header{"Origin": {server.URL}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = ws.Close()
			select {
			case <-guestClosed:
			case <-time.After(3 * time.Second):
				t.Error("guest display connection survived its viewer")
			}
		})
		_ = ws.SetReadDeadline(time.Now().Add(5 * time.Second))
		kind, data, err := ws.ReadMessage()
		if err != nil || kind != websocket.BinaryMessage || string(data) != marker {
			t.Fatalf("display %q got frame %q of type %d: %v", marker, data, kind, err)
		}
	}
	if leaked.Load() {
		t.Fatal("one of the workbenches contacted the shared host port")
	}
}

func TestExpiredBrowserRequestsDoNotStartQueuedSSH(t *testing.T) {
	s := testServer(t)
	guest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" {
			t.Errorf("unexpected request %s", r.URL.Path)
		}
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer guest.Close()
	connections := testGuestSSH(t, s, map[uint32]string{18500: guest.Listener.Addr().String()})
	client := s.browserClient()
	defer client.close()

	// Stall the first handshake while browser requests time out behind it.
	release, err := s.link().preauth.begin(t.Context(), client.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	transport := client.http.Transport.(*http.Transport)
	dial := transport.DialContext
	const queued = 4
	started := make(chan struct{}, queued+1)
	finished := make(chan bool, queued+1)
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		started <- struct{}{}
		conn, err := dial(ctx, network, addr)
		finished <- conn != nil
		return conn, err
	}
	ctx, stop := context.WithTimeout(t.Context(), 20*time.Second)
	defer stop()
	for range queued {
		request, cancel := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() {
			_, err := client.request(request, "token", "GET", "/tabs", nil)
			done <- err
		}()
		select {
		case <-started:
		case <-ctx.Done():
			cancel()
			t.Fatal("browser dial did not queue")
		}
		cancel()
		if err := <-done; err == nil {
			t.Fatal("cancelled request succeeded")
		}
	}
	release()
	var stale int
	for range queued {
		select {
		case opened := <-finished:
			if opened {
				stale++
			}
		case <-ctx.Done():
			t.Fatal("queued dials did not finish")
		}
	}
	if stale != 0 {
		t.Fatalf("%d expired requests started SSH ahead of the next health check", stale)
	}
	response, err := client.open(ctx, "token", "GET", "/health", "", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || connections.Load() != 1 {
		t.Fatalf("health status=%d, SSH connections=%d", response.StatusCode, connections.Load())
	}
}
