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
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
	"github.com/miekg/dns"
)

const testAccountProxyPublicIP = "93.184.216.34"

func proxyAuthHeader(user, pass string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))
}

func startFakeNodeSocket(t *testing.T, label string, denyDNS, denyConnect *atomic.Bool) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "apnode-*")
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
					A:   net.ParseIP(testAccountProxyPublicIP).To4(),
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
				if r.Host != testAccountProxyPublicIP+":8443" {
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
				for {
					line, err := buf.ReadString('\n')
					if err != nil {
						return
					}
					if _, err := io.WriteString(conn, label+":"+line); err != nil {
						return
					}
				}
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

func openProxyTunnelWithHeaders(t *testing.T, proxyAddr, user, pass, target string) (int, http.Header, net.Conn, *bufio.Reader) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", proxyAddr, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	req := "CONNECT " + target + " HTTP/1.1\r\nHost: " + target + "\r\n"
	if user != "" || pass != "" {
		req += "Proxy-Authorization: " + proxyAuthHeader(user, pass) + "\r\n"
	}
	req += "\r\n"
	if _, err := io.WriteString(conn, req); err != nil {
		_ = conn.Close()
		t.Fatal(err)
	}
	reader := bufio.NewReader(conn)
	resp, err := http.ReadResponse(reader, &http.Request{Method: http.MethodConnect})
	if err != nil {
		_ = conn.Close()
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_ = conn.Close()
		return resp.StatusCode, resp.Header.Clone(), nil, nil
	}
	_ = conn.SetDeadline(time.Time{})
	return resp.StatusCode, resp.Header.Clone(), conn, reader
}

func openProxyTunnel(t *testing.T, proxyAddr, user, pass, target string) (int, net.Conn, *bufio.Reader) {
	t.Helper()
	code, _, conn, reader := openProxyTunnelWithHeaders(t, proxyAddr, user, pass, target)
	return code, conn, reader
}

func dialProxyConnect(t *testing.T, proxyAddr, user, pass, target string) (int, string) {
	t.Helper()
	code, conn, reader := openProxyTunnel(t, proxyAddr, user, pass, target)
	if code != http.StatusOK {
		return code, ""
	}
	defer conn.Close()
	return code, roundTripTunnelLine(t, conn, reader, "ping")
}

func roundTripTunnelLine(t *testing.T, conn net.Conn, reader *bufio.Reader, payload string) string {
	t.Helper()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := io.WriteString(conn, payload+"\n"); err != nil {
		t.Fatalf("tunnel write %q: %v", payload, err)
	}
	line, err := reader.ReadString('\n')
	if err != nil {
		t.Fatalf("tunnel read %q: %v", payload, err)
	}
	_ = conn.SetDeadline(time.Time{})
	return strings.TrimSpace(line)
}

func assertTunnelTerminated(t *testing.T, conn net.Conn, reader *bufio.Reader) {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := reader.ReadByte(); err == nil {
		t.Fatal("expected active tunnel to terminate, but read succeeded")
	} else {
		var netErr net.Error
		if errors.As(err, &netErr) && netErr.Timeout() {
			t.Fatalf("expected immediate tunnel close, got timeout: %v", err)
		}
	}
	_ = conn.Close()
}

func writeTestAccountProxyStore(t *testing.T, profile string, nodeIDs ...string) {
	t.Helper()
	nodes := make([]managedproxy.Node, 0, len(nodeIDs))
	for i, id := range nodeIDs {
		nodes = append(nodes, managedproxy.Node{
			ID:     id,
			Name:   "node-" + string(rune('a'+i)),
			Type:   "socks5",
			Config: map[string]any{"server": "proxy-" + string(rune('a'+i)) + ".example.com", "port": 1080 + i},
		})
	}
	store := managedproxy.Store{
		Version:  1,
		Port:     17896,
		Auth:     strings.Repeat("f", 48),
		Selected: nodeIDs[0],
		Sources: []managedproxy.Source{{
			ID:    strings.Repeat("9", 24),
			Name:  "test",
			Nodes: nodes,
		}},
	}
	if err := store.Save(profile); err != nil {
		t.Fatal(err)
	}
}

func setupAccountProxyTestServer(t *testing.T, acctA, acctB, acctDisabled, nodeA, nodeB string) (*Server, *accountProxyHandler, string) {
	t.Helper()
	profile := t.TempDir()
	s := &Server{
		profile:    profile,
		configPath: filepath.Join(profile, "config.json"),
		token:      randomToken(),
		origin:     "http://127.0.0.1:17777",
	}
	if err := writePrivate(s.configPath, defaultConfig()); err != nil {
		t.Fatal(err)
	}
	writeTestAccountProxyStore(t, profile, nodeA, nodeB)
	list := claudeAccountList{
		Accounts: []claudeAccount{
			{ID: acctA, Number: 1, Name: "alpha", Email: "a@example.com", Source: "managed", ProfileID: acctA, ProxyNodeID: nodeA, Enabled: true, Status: "ready"},
			{ID: acctB, Number: 2, Name: "beta", Email: "b@example.com", Source: "managed", ProfileID: acctB, ProxyNodeID: nodeB, Enabled: true, Status: "ready"},
			{ID: acctDisabled, Number: 3, Name: "gamma", Email: "c@example.com", Source: "managed", ProfileID: acctDisabled, ProxyNodeID: nodeA, Enabled: false, Status: "ready"},
		},
		Scheduling: (claudeScheduling{}).defaults(),
	}
	if err := s.saveClaudeAccounts(list); err != nil {
		t.Fatal(err)
	}
	// Pre-populate legacy token file to verify migration cleans it up and never trusts it.
	if err := os.WriteFile(filepath.Join(profile, legacyAccountProxyTokenFile), []byte(strings.Repeat("e", 48)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	handler := newAccountProxyHandler(s.verifyAccountProxyCredential, s.resolveAccountProxyNode, s.prepareAccountProxyNode)
	srv := &http.Server{Handler: handler}
	_, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Serve(ln)
	}()
	s.mu.Lock()
	s.preferences.AccountProxy = true
	s.accountProxy = &accountProxy{handler: handler, server: srv, ln: ln, cancel: cancel, done: done}
	s.mu.Unlock()
	t.Cleanup(func() {
		s.closeAccountProxy()
	})
	return s, handler, ln.Addr().String()
}

func proxyPasswordFromURL(t *testing.T, rawURL string) string {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("parse proxy_url %q: %v", rawURL, err)
	}
	pass, ok := u.User.Password()
	if !ok || pass == "" {
		t.Fatalf("missing password in %q", rawURL)
	}
	return pass
}

func replaceTokenFileWithDirectory(t *testing.T, profile string) (restore func()) {
	t.Helper()
	tokenPath := filepath.Join(profile, accountProxyTokensFile)
	backupPath := filepath.Join(t.TempDir(), "account-proxy-tokens.backup.json")
	data, err := os.ReadFile(tokenPath)
	if err != nil {
		t.Fatalf("read token file for backup: %v", err)
	}
	if err := os.WriteFile(backupPath, data, 0o600); err != nil {
		t.Fatalf("write backup token file: %v", err)
	}
	if err := os.Remove(tokenPath); err != nil {
		t.Fatalf("remove token file: %v", err)
	}
	if err := os.Mkdir(tokenPath, 0o700); err != nil {
		t.Fatalf("replace token file with directory: %v", err)
	}
	return func() {
		if err := os.RemoveAll(tokenPath); err != nil {
			t.Fatalf("remove blocking token directory: %v", err)
		}
		raw, err := os.ReadFile(backupPath)
		if err != nil {
			t.Fatalf("read backup token file: %v", err)
		}
		if err := os.WriteFile(tokenPath, raw, 0o600); err != nil {
			t.Fatalf("restore backup token file: %v", err)
		}
	}
}

func TestAccountProxyPerAccountCredentialsAndIsolation(t *testing.T) {
	acctA := strings.Repeat("a", 24)
	acctB := strings.Repeat("b", 24)
	acctDisabled := strings.Repeat("c", 24)
	acctUnbound := strings.Repeat("d", 24)
	nodeA := strings.Repeat("1", 24)
	nodeB := strings.Repeat("2", 24)

	var denyDNSA, denyConnectA atomic.Bool
	sockA := startFakeNodeSocket(t, "node-A", &denyDNSA, &denyConnectA)
	sockB := startFakeNodeSocket(t, "node-B", nil, nil)

	s, _, addr := setupAccountProxyTestServer(t, acctA, acctB, acctDisabled, nodeA, nodeB)
	s.accountProxyPrepareNode = func(_ context.Context, nodeID string) (string, error) {
		switch nodeID {
		case nodeA:
			return sockA, nil
		case nodeB:
			return sockB, nil
		default:
			return "", cage.ErrGateClosed
		}
	}

	view, err := s.buildAccountProxyView(true)
	if err != nil {
		t.Fatal(err)
	}
	if _, statErr := os.Stat(filepath.Join(s.profile, legacyAccountProxyTokenFile)); !os.IsNotExist(statErr) {
		t.Fatalf("expected legacy token file removed, stat err = %v", statErr)
	}
	tokA := proxyPasswordFromURL(t, view.Accounts[0].ProxyURL)
	tokB := proxyPasswordFromURL(t, view.Accounts[1].ProxyURL)
	if tokA == tokB {
		t.Fatalf("accounts must receive distinct passwords, both got %q", tokA)
	}
	if view.Accounts[2].ProxyURL != "" {
		t.Fatalf("disabled account must not receive proxy_url, got %q", view.Accounts[2].ProxyURL)
	}

	// Non-CONNECT returns 405.
	resp, err := http.Get("http://" + addr + "/health")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET status = %d, want 405", resp.StatusCode)
	}

	// Valid account credentials route via their own bound nodes.
	if code, reply := dialProxyConnect(t, addr, accountProxyUserPrefix+acctA, tokA, "api.anthropic.com:8443"); code != http.StatusOK || reply != "node-A:ping" {
		t.Fatalf("acctA got (%d, %q), want (200, node-A:ping)", code, reply)
	}
	if code, reply := dialProxyConnect(t, addr, accountProxyUserPrefix+acctB, tokB, "api.anthropic.com:8443"); code != http.StatusOK || reply != "node-B:ping" {
		t.Fatalf("acctB got (%d, %q), want (200, node-B:ping)", code, reply)
	}

	// Cross-account credentials must fail with 407 and a neutral realm.
	code, hdr, _, _ := openProxyTunnelWithHeaders(t, addr, accountProxyUserPrefix+acctB, tokA, "api.anthropic.com:8443")
	if code != http.StatusProxyAuthRequired {
		t.Fatalf("cross-account acctB+tokA status = %d, want 407", code)
	}
	if realm := hdr.Get("Proxy-Authenticate"); realm != accountProxyAuthRealm || strings.Contains(strings.ToLower(realm), "cage") {
		t.Fatalf("Proxy-Authenticate = %q, want neutral %q", realm, accountProxyAuthRealm)
	}
	if code, _ := dialProxyConnect(t, addr, accountProxyUserPrefix+acctA, tokB, "api.anthropic.com:8443"); code != http.StatusProxyAuthRequired {
		t.Fatalf("cross-account acctA+tokB status = %d, want 407", code)
	}

	// Disabled or unbound accounts presenting another account's or legacy token are rejected.
	if code, _ := dialProxyConnect(t, addr, accountProxyUserPrefix+acctDisabled, tokA, "api.anthropic.com:8443"); code != http.StatusProxyAuthRequired {
		t.Fatalf("disabled account status = %d, want 407", code)
	}
	if code, _ := dialProxyConnect(t, addr, accountProxyUserPrefix+acctUnbound, tokA, "api.anthropic.com:8443"); code != http.StatusProxyAuthRequired {
		t.Fatalf("unbound account status = %d, want 407", code)
	}
	if code, _ := dialProxyConnect(t, addr, accountProxyUserPrefix+acctA, strings.Repeat("e", 48), "api.anthropic.com:8443"); code != http.StatusProxyAuthRequired {
		t.Fatalf("legacy shared token status = %d, want 407", code)
	}

	// Missing auth, malformed username, IPv6, localhost, and non-public/reserved IPv4 targets are rejected.
	if code, _ := dialProxyConnect(t, addr, "", "", "api.example.com:8443"); code != http.StatusProxyAuthRequired {
		t.Fatalf("missing auth status = %d, want 407", code)
	}
	if code, _ := dialProxyConnect(t, addr, "baduser", tokA, "api.example.com:8443"); code != http.StatusForbidden {
		t.Fatalf("bad user status = %d, want 403", code)
	}
	for _, blocked := range []string{
		"[::1]:8443",
		"localhost:8443",
		"127.0.0.1:8443",
		"0.0.0.0:8443",
		"10.0.0.1:8443",
		"100.64.0.1:8443",
		"169.254.169.254:80",
		"192.0.2.1:8443",
		"192.168.1.1:443",
		"198.18.0.1:8443",
		"198.51.100.10:8443",
		"203.0.113.1:8443",
		"255.255.255.255:80",
	} {
		if code, _ := dialProxyConnect(t, addr, accountProxyUserPrefix+acctA, tokA, blocked); code != http.StatusForbidden {
			t.Fatalf("target %s status = %d, want 403", blocked, code)
		}
	}

	// Node-level DNS/CONNECT 403 stays fail-closed.
	denyDNSA.Store(true)
	if code, _ := dialProxyConnect(t, addr, accountProxyUserPrefix+acctA, tokA, "api.anthropic.com:8443"); code != http.StatusForbidden {
		t.Fatalf("DNS 403 got %d, want 403", code)
	}
	denyDNSA.Store(false)
	denyConnectA.Store(true)
	if code, _ := dialProxyConnect(t, addr, accountProxyUserPrefix+acctA, tokA, "api.anthropic.com:8443"); code != http.StatusForbidden {
		t.Fatalf("CONNECT 403 got %d, want 403", code)
	}
}

func TestAccountProxyTerminateActiveConnectionsOnUnbindDisableSwitchAndRotate(t *testing.T) {
	acctA := strings.Repeat("a", 24)
	acctB := strings.Repeat("b", 24)
	acctDisabled := strings.Repeat("c", 24)
	nodeA := strings.Repeat("1", 24)
	nodeB := strings.Repeat("2", 24)

	sockA := startFakeNodeSocket(t, "node-A", nil, nil)
	sockB := startFakeNodeSocket(t, "node-B", nil, nil)

	s, _, addr := setupAccountProxyTestServer(t, acctA, acctB, acctDisabled, nodeA, nodeB)
	s.accountProxyPrepareNode = func(_ context.Context, nodeID string) (string, error) {
		switch nodeID {
		case nodeA:
			return sockA, nil
		case nodeB:
			return sockB, nil
		default:
			return "", cage.ErrGateClosed
		}
	}

	view, err := s.buildAccountProxyView(true)
	if err != nil {
		t.Fatal(err)
	}
	tokA := proxyPasswordFromURL(t, view.Accounts[0].ProxyURL)
	tokB := proxyPasswordFromURL(t, view.Accounts[1].ProxyURL)

	code, connA, rdA := openProxyTunnel(t, addr, accountProxyUserPrefix+acctA, tokA, "api.anthropic.com:8443")
	if code != http.StatusOK {
		t.Fatalf("open acctA tunnel = %d", code)
	}
	if got := roundTripTunnelLine(t, connA, rdA, "one"); got != "node-A:one" {
		t.Fatalf("acctA echo = %q, want node-A:one", got)
	}

	code, connB, rdB := openProxyTunnel(t, addr, accountProxyUserPrefix+acctB, tokB, "api.anthropic.com:8443")
	if code != http.StatusOK {
		t.Fatalf("open acctB tunnel = %d", code)
	}
	if got := roundTripTunnelLine(t, connB, rdB, "one"); got != "node-B:one" {
		t.Fatalf("acctB echo = %q, want node-B:one", got)
	}

	// 1) Unbinding acctA terminates connA and revokes tokA while leaving connB intact.
	list, err := s.loadClaudeAccounts()
	if err != nil {
		t.Fatal(err)
	}
	list.Accounts[0].ProxyNodeID = ""
	if err := s.saveClaudeAccounts(list); err != nil {
		t.Fatal(err)
	}
	assertTunnelTerminated(t, connA, rdA)
	if code, _ := dialProxyConnect(t, addr, accountProxyUserPrefix+acctA, tokA, "api.anthropic.com:8443"); code != http.StatusProxyAuthRequired {
		t.Fatalf("unbound acctA reconnect = %d, want 407", code)
	}
	if got := roundTripTunnelLine(t, connB, rdB, "two"); got != "node-B:two" {
		t.Fatalf("acctB should stay connected after acctA unbind, got %q", got)
	}

	// 2) Rebinding acctA to nodeA issues a brand-new credential; old tokA stays invalid.
	list.Accounts[0].ProxyNodeID = nodeA
	if err := s.saveClaudeAccounts(list); err != nil {
		t.Fatal(err)
	}
	if code, _ := dialProxyConnect(t, addr, accountProxyUserPrefix+acctA, tokA, "api.anthropic.com:8443"); code != http.StatusProxyAuthRequired {
		t.Fatalf("rebound acctA old tokA should stay rejected, got %d", code)
	}
	view, err = s.buildAccountProxyView(true)
	if err != nil {
		t.Fatal(err)
	}
	tokA2 := proxyPasswordFromURL(t, view.Accounts[0].ProxyURL)
	if tokA2 == tokA {
		t.Fatal("rebinding acctA should issue a new token")
	}
	code, connA, rdA = openProxyTunnel(t, addr, accountProxyUserPrefix+acctA, tokA2, "api.anthropic.com:8443")
	if code != http.StatusOK || roundTripTunnelLine(t, connA, rdA, "rebound") != "node-A:rebound" {
		t.Fatalf("rebound acctA tunnel failed (code=%d)", code)
	}

	// 3) Switching acctA from nodeA to nodeB cuts the nodeA tunnel without disconnecting acctB.
	list.Accounts[0].ProxyNodeID = nodeB
	if err := s.saveClaudeAccounts(list); err != nil {
		t.Fatal(err)
	}
	assertTunnelTerminated(t, connA, rdA)
	if got := roundTripTunnelLine(t, connB, rdB, "three"); got != "node-B:three" {
		t.Fatalf("acctB should stay connected after acctA switch, got %q", got)
	}
	code, connA, rdA = openProxyTunnel(t, addr, accountProxyUserPrefix+acctA, tokA2, "api.anthropic.com:8443")
	if code != http.StatusOK {
		t.Fatalf("switched acctA tunnel = %d", code)
	}
	if got := roundTripTunnelLine(t, connA, rdA, "switched"); got != "node-B:switched" {
		t.Fatalf("switched acctA routed to %q, want node-B:switched", got)
	}

	// 4) Disabling acctB cuts connB and revokes tokB immediately without dropping acctA.
	list.Accounts[1].Enabled = false
	if err := s.saveClaudeAccounts(list); err != nil {
		t.Fatal(err)
	}
	assertTunnelTerminated(t, connB, rdB)
	if code, _ := dialProxyConnect(t, addr, accountProxyUserPrefix+acctB, tokB, "api.anthropic.com:8443"); code != http.StatusProxyAuthRequired {
		t.Fatalf("disabled acctB reconnect = %d, want 407", code)
	}
	if got := roundTripTunnelLine(t, connA, rdA, "four"); got != "node-B:four" {
		t.Fatalf("acctA should survive acctB disable, got %q", got)
	}

	// 5) Per-account token rotation via API cuts connA, revokes tokA2, and issues tokA3.
	rec := httptest.NewRecorder()
	req := trustedPluginRequest(s, http.MethodPost, "/api/account-proxy", `{"rotate_token":true,"account_id":"`+acctA+`"}`)
	s.setAccountProxy(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("single rotate POST = %d body=%s", rec.Code, rec.Body.String())
	}
	assertTunnelTerminated(t, connA, rdA)
	if code, _ := dialProxyConnect(t, addr, accountProxyUserPrefix+acctA, tokA2, "api.anthropic.com:8443"); code != http.StatusProxyAuthRequired {
		t.Fatalf("rotated tokA2 reconnect = %d, want 407", code)
	}
	var rotatedView accountProxyView
	if err := json.Unmarshal(rec.Body.Bytes(), &rotatedView); err != nil {
		t.Fatal(err)
	}
	tokA3 := proxyPasswordFromURL(t, rotatedView.Accounts[0].ProxyURL)
	if tokA3 == tokA2 {
		t.Fatal("single-account rotation did not issue a new token")
	}
	code, connA, rdA = openProxyTunnel(t, addr, accountProxyUserPrefix+acctA, tokA3, "api.anthropic.com:8443")
	if code != http.StatusOK {
		t.Fatalf("post-rotate acctA tunnel = %d", code)
	}

	// 6) Closing gate / active connections terminates remaining active tunnel.
	s.closeAccountProxyActive()
	assertTunnelTerminated(t, connA, rdA)
}

func TestAccountProxyDisconnectsAndPreventsRevivalWhenTokenStoreBroken(t *testing.T) {
	acctA := strings.Repeat("a", 24)
	acctB := strings.Repeat("b", 24)
	acctDisabled := strings.Repeat("c", 24)
	nodeA := strings.Repeat("1", 24)
	nodeB := strings.Repeat("2", 24)

	cases := []struct {
		name      string
		mutate    func(list *claudeAccountList)
		restoreOp func(list *claudeAccountList)
		expectNew bool
		wantNode  string
	}{
		{
			name:      "unbind",
			mutate:    func(list *claudeAccountList) { list.Accounts[0].ProxyNodeID = "" },
			restoreOp: func(list *claudeAccountList) { list.Accounts[0].ProxyNodeID = nodeA },
			expectNew: true,
			wantNode:  "node-A",
		},
		{
			name:      "disable",
			mutate:    func(list *claudeAccountList) { list.Accounts[0].Enabled = false },
			restoreOp: func(list *claudeAccountList) { list.Accounts[0].Enabled = true },
			expectNew: true,
			wantNode:  "node-A",
		},
		{
			name:      "switch",
			mutate:    func(list *claudeAccountList) { list.Accounts[0].ProxyNodeID = nodeB },
			restoreOp: nil,
			expectNew: false,
			wantNode:  "node-B",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sockA := startFakeNodeSocket(t, "node-A", nil, nil)
			sockB := startFakeNodeSocket(t, "node-B", nil, nil)
			s, _, addr := setupAccountProxyTestServer(t, acctA, acctB, acctDisabled, nodeA, nodeB)
			s.accountProxyPrepareNode = func(_ context.Context, nodeID string) (string, error) {
				switch nodeID {
				case nodeA:
					return sockA, nil
				case nodeB:
					return sockB, nil
				default:
					return "", cage.ErrGateClosed
				}
			}

			view, err := s.buildAccountProxyView(true)
			if err != nil {
				t.Fatal(err)
			}
			tokA := proxyPasswordFromURL(t, view.Accounts[0].ProxyURL)
			tokB := proxyPasswordFromURL(t, view.Accounts[1].ProxyURL)

			code, connA, rdA := openProxyTunnel(t, addr, accountProxyUserPrefix+acctA, tokA, "api.anthropic.com:8443")
			if code != http.StatusOK || roundTripTunnelLine(t, connA, rdA, "init") != "node-A:init" {
				t.Fatalf("initial acctA tunnel failed (code=%d)", code)
			}
			code, connB, rdB := openProxyTunnel(t, addr, accountProxyUserPrefix+acctB, tokB, "api.anthropic.com:8443")
			if code != http.StatusOK || roundTripTunnelLine(t, connB, rdB, "init") != "node-B:init" {
				t.Fatalf("initial acctB tunnel failed (code=%d)", code)
			}

			// Break account-proxy-tokens.json by replacing it with a directory.
			restoreTokenFile := replaceTokenFileWithDirectory(t, s.profile)

			list, err := s.loadClaudeAccounts()
			if err != nil {
				t.Fatal(err)
			}
			tc.mutate(&list)
			if err := s.saveClaudeAccounts(list); err != nil {
				t.Fatal(err)
			}
			// Confirm account mutation was persisted on disk.
			reloaded, err := s.loadClaudeAccounts()
			if err != nil {
				t.Fatal(err)
			}
			if reloaded.Accounts[0].ProxyNodeID != list.Accounts[0].ProxyNodeID || reloaded.Accounts[0].Enabled != list.Accounts[0].Enabled {
				t.Fatalf("account change was not persisted: got %+v", reloaded.Accounts[0])
			}

			// acctA's active tunnel must terminate immediately even though token storage failed,
			// while acctB's unaffected tunnel keeps working.
			assertTunnelTerminated(t, connA, rdA)
			if got := roundTripTunnelLine(t, connB, rdB, "after-break"); got != "node-B:after-break" {
				t.Fatalf("acctB tunnel broke during acctA %s: got %q", tc.name, got)
			}

			// Restore the pre-mutation token file (which still contains old tokA).
			restoreTokenFile()
			if tc.expectNew {
				// Before re-binding/re-enabling, old tokA must remain rejected.
				if code, _ := dialProxyConnect(t, addr, accountProxyUserPrefix+acctA, tokA, "api.anthropic.com:8443"); code != http.StatusProxyAuthRequired {
					t.Fatalf("restored old tokA before re-enabling got %d, want 407", code)
				}
				tc.restoreOp(&reloaded)
				if err := s.saveClaudeAccounts(reloaded); err != nil {
					t.Fatal(err)
				}
				// Even after re-binding/re-enabling, previously revoked tokA must NEVER revive.
				if code, _ := dialProxyConnect(t, addr, accountProxyUserPrefix+acctA, tokA, "api.anthropic.com:8443"); code != http.StatusProxyAuthRequired {
					t.Fatalf("revoked tokA revived after %s + recovery (got %d, want 407)", tc.name, code)
				}
				nextView, err := s.buildAccountProxyView(true)
				if err != nil {
					t.Fatal(err)
				}
				tokA2 := proxyPasswordFromURL(t, nextView.Accounts[0].ProxyURL)
				if tokA2 == tokA {
					t.Fatalf("recovery after %s reused revoked token", tc.name)
				}
				if code, reply := dialProxyConnect(t, addr, accountProxyUserPrefix+acctA, tokA2, "api.anthropic.com:8443"); code != http.StatusOK || reply != tc.wantNode+":ping" {
					t.Fatalf("reissued acctA got (%d, %q), want (200, %s:ping)", code, reply, tc.wantNode)
				}
			} else {
				// Switch case: after token file recovery, subsequent connections must route only via node-B.
				if code, reply := dialProxyConnect(t, addr, accountProxyUserPrefix+acctA, tokA, "api.anthropic.com:8443"); code != http.StatusOK || reply != tc.wantNode+":ping" {
					t.Fatalf("switched acctA after recovery got (%d, %q), want (200, %s:ping)", code, reply, tc.wantNode)
				}
			}
			if got := roundTripTunnelLine(t, connB, rdB, "after-recovery"); got != "node-B:after-recovery" {
				t.Fatalf("acctB tunnel broke after recovery: got %q", got)
			}
			_ = connB.Close()
		})
	}
}

func TestAccountProxyDisableAndRotateFailureStillClosesListenerAndConnections(t *testing.T) {
	acctA := strings.Repeat("a", 24)
	acctB := strings.Repeat("b", 24)
	acctDisabled := strings.Repeat("c", 24)
	nodeA := strings.Repeat("1", 24)
	nodeB := strings.Repeat("2", 24)

	sockA := startFakeNodeSocket(t, "node-A", nil, nil)
	s, _, addr := setupAccountProxyTestServer(t, acctA, acctB, acctDisabled, nodeA, nodeB)
	s.accountProxyPrepareNode = func(_ context.Context, nodeID string) (string, error) {
		if nodeID == nodeA {
			return sockA, nil
		}
		return "", cage.ErrGateClosed
	}

	view, err := s.buildAccountProxyView(true)
	if err != nil {
		t.Fatal(err)
	}
	tokA := proxyPasswordFromURL(t, view.Accounts[0].ProxyURL)
	code, connA, rdA := openProxyTunnel(t, addr, accountProxyUserPrefix+acctA, tokA, "api.anthropic.com:8443")
	if code != http.StatusOK || roundTripTunnelLine(t, connA, rdA, "ping") != "node-A:ping" {
		t.Fatalf("initial tunnel failed (code=%d)", code)
	}

	// Replace token file with directory so rotate_token fails during disable+rotate.
	restoreTokenFile := replaceTokenFileWithDirectory(t, s.profile)
	rec := httptest.NewRecorder()
	s.setAccountProxy(rec, trustedPluginRequest(s, http.MethodPost, "/api/account-proxy", `{"enabled":false,"rotate_token":true}`))
	if rec.Code == http.StatusOK {
		t.Fatalf("expected rotate failure status when token file is a directory, got 200")
	}

	// Even though rotation failed, persisted enabled=false must have closed both
	// existing connections and the TCP listener immediately.
	assertTunnelTerminated(t, connA, rdA)
	if s.currentRunningAccountProxy() != nil {
		t.Fatal("accountProxy remained running after enabled=false + failed rotate_token")
	}
	if c, dialErr := net.DialTimeout("tcp", addr, time.Second); dialErr == nil {
		_ = c.Close()
		t.Fatal("proxy listener kept accepting connections after enabled=false + failed rotate_token")
	}

	// After restoring the old token file and re-enabling, old tokA must not revive.
	restoreTokenFile()
	rec = httptest.NewRecorder()
	s.setAccountProxy(rec, trustedPluginRequest(s, http.MethodPost, "/api/account-proxy", `{"enabled":true}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("re-enable POST = %d body=%s", rec.Code, rec.Body.String())
	}
	var reenabled accountProxyView
	if err := json.Unmarshal(rec.Body.Bytes(), &reenabled); err != nil {
		t.Fatal(err)
	}
	if got := proxyPasswordFromURL(t, reenabled.Accounts[0].ProxyURL); got == tokA {
		t.Fatal("re-enabling after failed global rotation revived pre-rotation token")
	}
	if s.verifyAccountProxyCredential(acctA, tokA) {
		t.Fatal("old pre-rotation token was still accepted")
	}
}

func TestAccountProxyAPIAndSettingsPreservation(t *testing.T) {
	profile := t.TempDir()
	acctA := strings.Repeat("a", 24)
	acctB := strings.Repeat("b", 24)
	nodeA := strings.Repeat("1", 24)
	nodeB := strings.Repeat("2", 24)

	s := &Server{
		profile:    profile,
		configPath: filepath.Join(profile, "config.json"),
		token:      randomToken(),
		origin:     "http://127.0.0.1:17777",
	}
	if err := writePrivate(s.configPath, defaultConfig()); err != nil {
		t.Fatal(err)
	}
	writeTestAccountProxyStore(t, profile, nodeA, nodeB)
	list := claudeAccountList{
		Accounts: []claudeAccount{
			{ID: acctA, Number: 1, Name: "alpha", Email: "a@example.com", Source: "managed", ProfileID: acctA, ProxyNodeID: nodeA, Enabled: true, Status: "ready"},
			{ID: acctB, Number: 2, Name: "beta", Email: "b@example.com", Source: "managed", ProfileID: acctB, ProxyNodeID: nodeB, Enabled: true, Status: "ready"},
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

	// Malformed account_id on rotation returns 400.
	rec = httptest.NewRecorder()
	s.setAccountProxy(rec, trustedPluginRequest(s, http.MethodPost, "/api/account-proxy", `{"rotate_token":true,"account_id":"not-hex"}`))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid account_id POST status = %d, want 400", rec.Code)
	}

	// Trusted POST enables account proxy and issues independent URLs per enabled bound account.
	rec = httptest.NewRecorder()
	s.setAccountProxy(rec, trustedPluginRequest(s, http.MethodPost, "/api/account-proxy", `{"enabled":true}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("enable POST status = %d body=%s", rec.Code, rec.Body.String())
	}
	var view accountProxyView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if !view.Enabled || !view.Supported || len(view.Accounts) != 2 || view.Accounts[0].ProxyURL == "" || view.Accounts[1].ProxyURL == "" {
		t.Fatalf("unexpected enabled view: %+v", view)
	}
	firstURLA, firstURLB := view.Accounts[0].ProxyURL, view.Accounts[1].ProxyURL
	if proxyPasswordFromURL(t, firstURLA) == proxyPasswordFromURL(t, firstURLB) {
		t.Fatal("expected distinct per-account tokens")
	}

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
	if !publicView.Enabled || publicView.Accounts[0].ProxyURL != "" || publicView.Accounts[1].ProxyURL != "" {
		t.Fatalf("untrusted GET leaked proxy_url: %+v", publicView)
	}

	// Single-account rotation only rotates acctA, preserving acctB's URL.
	rec = httptest.NewRecorder()
	s.setAccountProxy(rec, trustedPluginRequest(s, http.MethodPost, "/api/account-proxy", `{"rotate_token":true,"account_id":"`+acctA+`"}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("single rotate POST status = %d", rec.Code)
	}
	var rotatedSingle accountProxyView
	if err := json.Unmarshal(rec.Body.Bytes(), &rotatedSingle); err != nil {
		t.Fatal(err)
	}
	if rotatedSingle.Accounts[0].ProxyURL == firstURLA || rotatedSingle.Accounts[1].ProxyURL != firstURLB {
		t.Fatalf("single rotation mismatch: got (%q, %q), old (%q, %q)", rotatedSingle.Accounts[0].ProxyURL, rotatedSingle.Accounts[1].ProxyURL, firstURLA, firstURLB)
	}

	// Global rotation refreshes all accounts.
	rec = httptest.NewRecorder()
	s.setAccountProxy(rec, trustedPluginRequest(s, http.MethodPost, "/api/account-proxy", `{"rotate_token":true}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("global rotate POST status = %d", rec.Code)
	}
	var rotatedAll accountProxyView
	if err := json.Unmarshal(rec.Body.Bytes(), &rotatedAll); err != nil {
		t.Fatal(err)
	}
	if rotatedAll.Accounts[0].ProxyURL == rotatedSingle.Accounts[0].ProxyURL || rotatedAll.Accounts[1].ProxyURL == firstURLB {
		t.Fatalf("global rotation failed: %+v", rotatedAll)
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

func TestAccountProxyUnsupportedInCloudContainer(t *testing.T) {
	profile := t.TempDir()
	acctA := strings.Repeat("a", 24)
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
	if err := os.WriteFile(filepath.Join(profile, "container.json"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeTestAccountProxyStore(t, profile, nodeA)
	if err := s.saveClaudeAccounts(claudeAccountList{
		Accounts:   []claudeAccount{{ID: acctA, Number: 1, Name: "alpha", Source: "managed", ProfileID: acctA, ProxyNodeID: nodeA, Enabled: true, Status: "ready"}},
		Scheduling: (claudeScheduling{}).defaults(),
	}); err != nil {
		t.Fatal(err)
	}

	if !s.accountDesktopsSupported() {
		t.Fatal("expected cloud container to keep accountDesktopsSupported=true")
	}
	if s.accountNetworksSupported() {
		t.Fatal("expected cloud container to report accountNetworksSupported=false")
	}
	rec := httptest.NewRecorder()
	s.getAccountProxy(rec, trustedPluginRequest(s, http.MethodGet, "/api/account-proxy", ""))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET status = %d", rec.Code)
	}
	var view accountProxyView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if view.Supported || len(view.Accounts) != 1 || view.Accounts[0].ProxyURL != "" {
		t.Fatalf("cloud container must report unsupported without proxy_url: %+v", view)
	}

	rec = httptest.NewRecorder()
	s.setAccountProxy(rec, trustedPluginRequest(s, http.MethodPost, "/api/account-proxy", `{"enabled":true}`))
	if rec.Code != http.StatusConflict {
		t.Fatalf("cloud container enable POST = %d, want 409", rec.Code)
	}
}

func TestAccountProxyPreservesTokensOnCorruptStore(t *testing.T) {
	acctA := strings.Repeat("a", 24)
	acctB := strings.Repeat("b", 24)
	acctDisabled := strings.Repeat("c", 24)
	nodeA := strings.Repeat("1", 24)
	nodeB := strings.Repeat("2", 24)

	sockA := startFakeNodeSocket(t, "node-A", nil, nil)
	s, _, addr := setupAccountProxyTestServer(t, acctA, acctB, acctDisabled, nodeA, nodeB)
	s.accountProxyPrepareNode = func(_ context.Context, nodeID string) (string, error) {
		if nodeID == nodeA {
			return sockA, nil
		}
		return "", cage.ErrGateClosed
	}

	view, err := s.buildAccountProxyView(true)
	if err != nil {
		t.Fatal(err)
	}
	tokA := proxyPasswordFromURL(t, view.Accounts[0].ProxyURL)
	code, connA, rdA := openProxyTunnel(t, addr, accountProxyUserPrefix+acctA, tokA, "api.anthropic.com:8443")
	if code != http.StatusOK || roundTripTunnelLine(t, connA, rdA, "ping") != "node-A:ping" {
		t.Fatalf("initial tunnel failed (code=%d)", code)
	}

	// Corrupt sources.json and trigger reconcile: active connection must fail-closed,
	// while persisted per-account tokens on disk are preserved instead of wiped.
	sourcesPath := filepath.Join(managedproxy.Dir(s.profile), "sources.json")
	if err := os.WriteFile(sourcesPath, []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.reconcileAccountProxyFromDisk()
	assertTunnelTerminated(t, connA, rdA)

	s.accountProxyTokensMu.Lock()
	tokens, exists, readErr := s.readAccountProxyTokensLocked()
	s.accountProxyTokensMu.Unlock()
	if readErr != nil || !exists || tokens[acctA] != tokA {
		t.Fatalf("expected persisted token preserved on store error, got err=%v exists=%v tok=%q want=%q", readErr, exists, tokens[acctA], tokA)
	}
}

func TestAccountProxyConcurrentLifecycleAndSettingsNoRace(t *testing.T) {
	s := testServer(t)
	acctA := strings.Repeat("a", 24)
	nodeA := strings.Repeat("1", 24)
	writeTestAccountProxyStore(t, s.profile, nodeA)
	if err := s.saveClaudeAccounts(claudeAccountList{
		Accounts:   []claudeAccount{{ID: acctA, Number: 1, Name: "alpha", Source: "managed", ProfileID: acctA, ProxyNodeID: nodeA, Enabled: true, Status: "ready"}},
		Scheduling: (claudeScheduling{}).defaults(),
	}); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(iter int) {
			defer wg.Done()
			payload := `{"enabled":true}`
			if iter%2 == 0 {
				payload = `{"enabled":false}`
			}
			rec := httptest.NewRecorder()
			s.setAccountProxy(rec, trustedPluginRequest(s, http.MethodPost, "/api/account-proxy", payload))
			s.ensureAccountProxy()

			settingsBody := `{"keyboard":"mac","timezone":"Etc/UTC","locale":"en_US.UTF-8","browser_language":"en-US","dns_url":"https://1.1.1.1/dns-query","exit_policy":{"mode":"dynamic","scope":"country"}}`
			req := httptest.NewRequest(http.MethodPost, "/api/settings", strings.NewReader(settingsBody))
			req.Header.Set("Content-Type", "application/json")
			_, _ = s.proposed(httptest.NewRecorder(), req)
			s.closeAccountProxy()
		}(i)
	}
	wg.Wait()
	if s.currentRunningAccountProxy() != nil {
		t.Fatal("expected no lingering accountProxy after closeAccountProxy")
	}
}

func TestAccountProxyRemoteGatewayBoundary(t *testing.T) {
	s := testServer(t)
	s.remote = newRemoteGateway(s.profile)
	defer s.remote.manager.Close()
	s.remote.setRemote(true)

	getRec := request(s, http.MethodGet, "/api/account-proxy", s.origin, "", true)
	if getRec.Code != http.StatusForbidden || !strings.Contains(getRec.Body.String(), "账号代理") {
		t.Fatalf("remote GET /api/account-proxy = (%d, %q), want 403", getRec.Code, getRec.Body.String())
	}
	postRec := request(s, http.MethodPost, "/api/account-proxy", s.origin, `{"enabled":true}`, true)
	if postRec.Code != http.StatusForbidden || !strings.Contains(postRec.Body.String(), "账号代理") {
		t.Fatalf("remote POST /api/account-proxy = (%d, %q), want 403", postRec.Code, postRec.Body.String())
	}
}
