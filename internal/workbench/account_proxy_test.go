package workbench

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miekg/dns"
	"github.com/sylvinus/agent-vm/internal/cage"
)

func proxyAuthHeader(user, pass string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))
}

func startFakeNodeSocket(t *testing.T, label string, denyDNS, denyConnect *atomic.Bool) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "apnode-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "n.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && r.URL.Path == "/dns" {
				if denyDNS != nil && denyDNS.Load() {
					http.Error(w, "closed", http.StatusForbidden)
					return
				}
				body, err := io.ReadAll(io.LimitReader(r.Body, 65535))
				if err != nil {
					http.Error(w, "bad dns", http.StatusBadRequest)
					return
				}
				var q dns.Msg
				if err := q.Unpack(body); err != nil || len(q.Question) != 1 {
					http.Error(w, "bad dns", http.StatusBadRequest)
					return
				}
				ans := new(dns.Msg)
				ans.SetReply(&q)
				ans.Answer = append(ans.Answer, &dns.A{
					Hdr: dns.RR_Header{Name: q.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60},
					A:   net.ParseIP("198.51.100.10").To4(),
				})
				wire, err := ans.Pack()
				if err != nil {
					http.Error(w, "pack failed", http.StatusInternalServerError)
					return
				}
				_, _ = w.Write(wire)
				return
			}
			if r.Method == http.MethodConnect {
				if denyConnect != nil && denyConnect.Load() {
					http.Error(w, "closed", http.StatusForbidden)
					return
				}
				if r.Host != "198.51.100.10:8443" {
					http.Error(w, "unexpected host "+r.Host, http.StatusBadGateway)
					return
				}
				hj, ok := w.(http.Hijacker)
				if !ok {
					http.Error(w, "no hijack", http.StatusInternalServerError)
					return
				}
				conn, buf, err := hj.Hijack()
				if err != nil {
					return
				}
				defer conn.Close()
				_, _ = buf.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n")
				_ = buf.Flush()
				line, err := buf.ReadString('\n')
				if err != nil {
					return
				}
				_, _ = io.WriteString(conn, label+":"+line)
				return
			}
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}),
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = ln.Close()
	})
	return sock
}

func dialProxyConnect(t *testing.T, proxyAddr, user, pass, target string) (int, string) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", proxyAddr, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	req := "CONNECT " + target + " HTTP/1.1\r\nHost: " + target + "\r\n"
	if user != "" || pass != "" {
		req += "Proxy-Authorization: " + proxyAuthHeader(user, pass) + "\r\n"
	}
	req += "\r\n"
	if _, err := io.WriteString(conn, req); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(conn)
	resp, err := http.ReadResponse(reader, &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode, ""
	}
	if _, err := io.WriteString(conn, "ping\n"); err != nil {
		t.Fatal(err)
	}
	line, err := reader.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, strings.TrimSpace(line)
}

func TestAccountProxyValidationAndAuth(t *testing.T) {
	acctA := strings.Repeat("a", 24)
	acctUnbound := strings.Repeat("b", 24)
	nodeA := strings.Repeat("1", 24)

	h := newAccountProxyHandler("secret-token-48-chars-0123456789abcdef0123456789", func(id string) (string, error) {
		if id == acctA {
			return nodeA, nil
		}
		return "", errAccountProxyUnbound
	}, func(context.Context, string) (string, error) {
		return "", errors.New("should not dial")
	})
	srv := httptest.NewServer(h)
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")

	// Non-CONNECT returns 405.
	resp, err := http.Get(srv.URL + "/health")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET status = %d, want 405", resp.StatusCode)
	}

	// Missing or invalid token returns 407.
	if code, _ := dialProxyConnect(t, addr, "", "", "api.example.com:8443"); code != http.StatusProxyAuthRequired {
		t.Fatalf("missing auth status = %d, want 407", code)
	}
	if code, _ := dialProxyConnect(t, addr, accountProxyUserPrefix+acctA, "wrong-token", "api.example.com:8443"); code != http.StatusProxyAuthRequired {
		t.Fatalf("wrong token status = %d, want 407", code)
	}

	// Malformed username returns 403.
	if code, _ := dialProxyConnect(t, addr, "baduser", h.token, "api.example.com:8443"); code != http.StatusForbidden {
		t.Fatalf("bad user status = %d, want 403", code)
	}

	// Unbound account returns 403 without fallback.
	if code, _ := dialProxyConnect(t, addr, accountProxyUserPrefix+acctUnbound, h.token, "api.example.com:8443"); code != http.StatusForbidden {
		t.Fatalf("unbound account status = %d, want 403", code)
	}

	// IPv6 and localhost targets return 403.
	if code, _ := dialProxyConnect(t, addr, accountProxyUserPrefix+acctA, h.token, "[::1]:8443"); code != http.StatusForbidden {
		t.Fatalf("ipv6 target status = %d, want 403", code)
	}
	if code, _ := dialProxyConnect(t, addr, accountProxyUserPrefix+acctA, h.token, "localhost:8443"); code != http.StatusForbidden {
		t.Fatalf("localhost target status = %d, want 403", code)
	}
}

func TestAccountProxyRoutingSwitchingAndFailClosed(t *testing.T) {
	acctA := strings.Repeat("a", 24)
	acctB := strings.Repeat("b", 24)
	nodeA := strings.Repeat("1", 24)
	nodeB := strings.Repeat("2", 24)
	nodeDown := strings.Repeat("3", 24)

	var denyDNSA, denyConnectA atomic.Bool
	sockA := startFakeNodeSocket(t, "node-A", &denyDNSA, &denyConnectA)
	sockB := startFakeNodeSocket(t, "node-B", nil, nil)

	var mu sync.Mutex
	bindings := map[string]string{
		acctA: nodeA,
		acctB: nodeB,
	}

	h := newAccountProxyHandler("token-123", func(id string) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		return bindings[id], nil
	}, func(_ context.Context, nodeID string) (string, error) {
		switch nodeID {
		case nodeA:
			return sockA, nil
		case nodeB:
			return sockB, nil
		case nodeDown:
			return "", errors.New("node offline")
		default:
			return "", cage.ErrGateClosed
		}
	})
	srv := httptest.NewServer(h)
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")

	// Account A routes via node A; Account B routes via node B.
	code, reply := dialProxyConnect(t, addr, accountProxyUserPrefix+acctA, h.token, "api.anthropic.com:8443")
	if code != http.StatusOK || reply != "node-A:ping" {
		t.Fatalf("acctA got (%d, %q), want (200, node-A:ping)", code, reply)
	}
	code, reply = dialProxyConnect(t, addr, accountProxyUserPrefix+acctB, h.token, "api.anthropic.com:8443")
	if code != http.StatusOK || reply != "node-B:ping" {
		t.Fatalf("acctB got (%d, %q), want (200, node-B:ping)", code, reply)
	}

	// Dynamic node switch for Account A takes effect without changing proxy credentials.
	mu.Lock()
	bindings[acctA] = nodeB
	mu.Unlock()
	code, reply = dialProxyConnect(t, addr, accountProxyUserPrefix+acctA, h.token, "api.anthropic.com:8443")
	if code != http.StatusOK || reply != "node-B:ping" {
		t.Fatalf("switched acctA got (%d, %q), want (200, node-B:ping)", code, reply)
	}

	// Switch back to A and verify fail-closed on DNS 403 and CONNECT 403.
	mu.Lock()
	bindings[acctA] = nodeA
	mu.Unlock()
	denyDNSA.Store(true)
	if code, _ := dialProxyConnect(t, addr, accountProxyUserPrefix+acctA, h.token, "api.anthropic.com:8443"); code != http.StatusForbidden {
		t.Fatalf("DNS 403 got %d, want 403", code)
	}
	denyDNSA.Store(false)
	denyConnectA.Store(true)
	if code, _ := dialProxyConnect(t, addr, accountProxyUserPrefix+acctA, h.token, "api.anthropic.com:8443"); code != http.StatusForbidden {
		t.Fatalf("CONNECT 403 got %d, want 403", code)
	}

	// Offline node returns 502 without fallback.
	mu.Lock()
	bindings[acctA] = nodeDown
	mu.Unlock()
	if code, _ := dialProxyConnect(t, addr, accountProxyUserPrefix+acctA, h.token, "api.anthropic.com:8443"); code != http.StatusBadGateway {
		t.Fatalf("offline node got %d, want 502", code)
	}
}

func TestAccountProxyAPIAndSettingsPreservation(t *testing.T) {
	profile := t.TempDir()
	acctA := strings.Repeat("a", 24)
	acctB := strings.Repeat("b", 24)
	nodeA := strings.Repeat("1", 24)

	s := &Server{
		profile:    profile,
		configPath: filepath.Join(profile, "config.json"),
		token:      randomToken(),
		origin:     "http://127.0.0.1:17777",
	}
	if err := writePrivate(s.configPath, defaultConfig()); err != nil {
		t.Fatal(err)
	}
	list := claudeAccountList{
		Accounts: []claudeAccount{
			{ID: acctA, Number: 1, Name: "alpha", Email: "a@example.com", Source: "managed", ProfileID: acctA, ProxyNodeID: nodeA, Enabled: true, Status: "ready"},
			{ID: acctB, Number: 2, Name: "beta", Email: "b@example.com", Source: "managed", ProfileID: acctB, Enabled: true, Status: "ready"},
		},
		Scheduling: (claudeScheduling{}).defaults(),
	}
	if err := s.saveClaudeAccounts(list); err != nil {
		t.Fatal(err)
	}

	// Untrusted POST is rejected.
	untrustedReq := httptest.NewRequest(http.MethodPost, "/api/account-proxy", strings.NewReader(`{"enabled":true}`))
	untrustedReq.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.setAccountProxy(rec, untrustedReq)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("untrusted POST status = %d, want 403", rec.Code)
	}

	// Trusted POST enables account proxy and persists workbench.json.
	rec = httptest.NewRecorder()
	s.setAccountProxy(rec, trustedPluginRequest(s, http.MethodPost, "/api/account-proxy", `{"enabled":true}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("enable POST status = %d body=%s", rec.Code, rec.Body.String())
	}
	var view accountProxyView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if !view.Enabled || len(view.Accounts) != 2 || view.Accounts[0].ProxyURL == "" || view.Accounts[1].ProxyURL != "" {
		t.Fatalf("unexpected enabled view: %+v", view)
	}
	firstURL := view.Accounts[0].ProxyURL

	// Untrusted GET omits proxy_url credentials.
	rec = httptest.NewRecorder()
	s.getAccountProxy(rec, httptest.NewRequest(http.MethodGet, "/api/account-proxy", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET status = %d", rec.Code)
	}
	var publicView accountProxyView
	if err := json.Unmarshal(rec.Body.Bytes(), &publicView); err != nil {
		t.Fatal(err)
	}
	if !publicView.Enabled || publicView.Accounts[0].ProxyURL != "" {
		t.Fatalf("untrusted GET leaked proxy_url: %+v", publicView)
	}

	// Rotating token issues a new proxy_url.
	rec = httptest.NewRecorder()
	s.setAccountProxy(rec, trustedPluginRequest(s, http.MethodPost, "/api/account-proxy", `{"rotate_token":true}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("rotate POST status = %d", rec.Code)
	}
	var rotated accountProxyView
	if err := json.Unmarshal(rec.Body.Bytes(), &rotated); err != nil {
		t.Fatal(err)
	}
	if rotated.Accounts[0].ProxyURL == "" || rotated.Accounts[0].ProxyURL == firstURL {
		t.Fatalf("token was not rotated: old=%q new=%q", firstURL, rotated.Accounts[0].ProxyURL)
	}

	// Saving general settings preserves AccountProxy preference.
	s.mu.Lock()
	s.preferences.Keyboard = "mac"
	s.mu.Unlock()
	settingsBody := `{"keyboard":"mac","timezone":"Etc/UTC","locale":"en_US.UTF-8","browser_language":"en-US","dns_url":"https://1.1.1.1/dns-query","exit_policy":{"mode":"dynamic","scope":"country"}}`
	settingsReq := httptest.NewRequest(http.MethodPost, "/api/settings", strings.NewReader(settingsBody))
	settingsReq.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	saved, ok := s.proposed(rec, settingsReq)
	if !ok {
		t.Fatalf("proposed failed: %d %s", rec.Code, rec.Body.String())
	}
	if !saved.Preferences.AccountProxy {
		t.Fatalf("proposed overwrote AccountProxy to false")
	}
}
