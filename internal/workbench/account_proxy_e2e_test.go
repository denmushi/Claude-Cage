//go:build e2e

package workbench

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
	"github.com/Lee-xeo/Claude-Cage/internal/exitpolicy"
	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
	"github.com/Lee-xeo/Claude-Cage/internal/vm"
	"github.com/lima-vm/lima/v2/pkg/instance"
)

func createE2ETempWorkspace(t *testing.T) (root, profile, stateDir, limaHome, vmShareDir, cacheDir string) {
	t.Helper()
	root, err := os.MkdirTemp("", "ap-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })

	profile = filepath.Join(root, "p")
	stateDir = filepath.Join(profile, "state")
	limaHome = filepath.Join(stateDir, "lima")
	vmShareDir = filepath.Join(root, "v")
	cacheDir = strings.TrimSpace(os.Getenv("CAGE_LIMA_CACHE_DIR"))
	if cacheDir == "" {
		cacheDir = filepath.Join(root, "c")
	}
	for _, d := range []string{profile, stateDir, limaHome, vmShareDir, cacheDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	envDir := cage.EnvironmentDir(profile)
	if err := os.MkdirAll(envDir, 0o700); err != nil {
		t.Fatal(err)
	}
	vmName := cage.InstanceName(profile, envDir)
	if maxName := vm.MaxName(limaHome); maxName > 0 && len(vmName) > maxName {
		t.Skipf("temp dir %q exceeds Unix socket budget for Lima VM %q (max=%d); set TMPDIR to a shorter directory", root, vmName, maxName)
	}

	t.Setenv("LIMA_HOME", limaHome)
	t.Setenv("CAGE_LOGICAL_LIMA_HOME", "")
	t.Setenv("LIMA_TEMPLATES_PATH", "")
	t.Setenv("CAGE_LIMA_CACHE_DIR", cacheDir)
	t.Setenv("AGENT_VM_LIMA_HOME", limaHome)
	t.Setenv("AGENT_VM_STATE_DIR", stateDir)
	return root, profile, stateDir, limaHome, vmShareDir, cacheDir
}

func waitForGuestAccountProxy(t *testing.T, l *vm.Lima, vmName string) {
	t.Helper()
	waitCtx, waitCancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer waitCancel()
	for {
		var probeOut bytes.Buffer
		code, err := l.Shell(waitCtx, vmName, vm.ShellOpts{
			Args:   []string{"python3", "-c", "import socket; s=socket.create_connection(('127.0.0.1', 18963), 1); s.close()"},
			Stdout: &probeOut, Stderr: &probeOut,
		})
		if err == nil && code == 0 {
			return
		}
		if waitCtx.Err() != nil {
			t.Fatalf("guest 127.0.0.1:18963 forward not ready: err=%v out=%s", err, probeOut.String())
		}
		time.Sleep(250 * time.Millisecond)
	}
}

func assertGuestAccountProxyClosed(t *testing.T, l *vm.Lima, vmName string) {
	t.Helper()
	closeCtx, closeCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer closeCancel()
	closeCode, closeErr := l.Shell(closeCtx, vmName, vm.ShellOpts{
		Args: []string{"python3", "-c", "import socket, sys\ntry:\n s=socket.create_connection(('127.0.0.1', 18963), 1)\n s.close()\n sys.exit(1)\nexcept OSError:\n sys.exit(0)"},
	})
	if closeErr != nil || closeCode != 0 {
		t.Fatalf("expected 127.0.0.1:18963 closed after closeAccountProxy, code=%d err=%v", closeCode, closeErr)
	}
}

func TestAccountProxyRealGuestE2E(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("real guest E2E requires macOS or Linux host")
	}

	_, profile, _, limaHome, vmShareDir, _ := createE2ETempWorkspace(t)

	acctA := strings.Repeat("a", 24)
	acctB := strings.Repeat("b", 24)
	nodeA := strings.Repeat("1", 24)
	nodeB := strings.Repeat("2", 24)

	sockA := startFakeNodeSocket(t, "node-A", nil, nil)
	sockB := startFakeNodeSocket(t, "node-B", nil, nil)

	s := &Server{
		profile:    profile,
		configPath: filepath.Join(profile, "config.json"),
		token:      randomToken(),
		origin:     "http://127.0.0.1:17777",
	}
	t.Cleanup(func() {
		s.closeAccountProxy()
		s.mu.Lock()
		cancel := s.lifeCancel
		s.closing = true
		s.mu.Unlock()
		if cancel != nil {
			cancel()
		}
	})
	if err := writePrivate(s.configPath, defaultConfig()); err != nil {
		t.Fatal(err)
	}
	store := managedproxy.Store{
		Version:  1,
		Port:     17896,
		Auth:     strings.Repeat("f", 48),
		Selected: nodeA,
		Sources: []managedproxy.Source{{
			ID:   strings.Repeat("9", 24),
			Name: "e2e-mock",
			Nodes: []managedproxy.Node{
				{ID: nodeA, Name: "node-a", Type: "socks5", Config: map[string]any{"server": "proxy-a.example.com", "port": 1080}},
				{ID: nodeB, Name: "node-b", Type: "socks5", Config: map[string]any{"server": "proxy-b.example.com", "port": 1081}},
			},
		}},
	}
	if err := store.Save(profile); err != nil {
		t.Fatal(err)
	}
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

	l, err := vm.NewLima(limaHome, vmShareDir)
	if err != nil {
		t.Fatal(err)
	}
	vmName := cage.InstanceName(profile, s.environmentDir())
	bootCtx := instance.WithWatchHostAgentTimeout(context.Background(), 12*time.Minute)
	mounts := []vm.Mount{}
	rev := vm.ReverseSSHFS
	if err := l.Create(bootCtx, vmName, "template:debian-13", vm.Settings{CPUs: 1, MemoryGiB: 2, DiskGiB: 10, Mounts: &mounts, MountType: &rev, NoContainerd: true}, io.Discard); err != nil {
		t.Fatalf("create e2e VM: %v", err)
	}
	t.Cleanup(func() {
		s.closeAccountProxy()
		_ = l.Delete(context.Background(), vmName)
	})

	var bootLog bytes.Buffer
	startAt := time.Now()
	if err := l.Start(bootCtx, vmName, &bootLog); err != nil {
		t.Fatalf("start e2e VM: %v\n%s", err, bootLog.String())
	}
	t.Logf("isolated guest VM %s booted in %v", vmName, time.Since(startAt).Round(time.Second))

	s.mu.Lock()
	s.preferences.AccountProxy = true
	s.ready = true
	s.mu.Unlock()
	s.ensureAccountProxy()
	if s.currentRunningAccountProxy() == nil {
		t.Fatal("accountProxy did not start ssh -R forward")
	}
	waitForGuestAccountProxy(t, l, vmName)

	view, err := s.buildAccountProxyView(true)
	if err != nil {
		t.Fatal(err)
	}
	uA, _ := url.Parse(view.Accounts[0].ProxyURL)
	uB, _ := url.Parse(view.Accounts[1].ProxyURL)
	passA, _ := uA.User.Password()
	passB, _ := uB.User.Password()

	guestScript := fmt.Sprintf(`
import base64, socket, sys

PORT = %d
USER_A = %q
PASS_A = %q
USER_B = %q
PASS_B = %q

def connect_tunnel(user, passw, host="api.anthropic.com:8443"):
    s = socket.create_connection(("127.0.0.1", PORT), timeout=5)
    auth = base64.b64encode(f"{user}:{passw}".encode()).decode()
    req = f"CONNECT {host} HTTP/1.1\r\nHost: {host}\r\nProxy-Authorization: Basic {auth}\r\n\r\n"
    s.sendall(req.encode())
    buf = b""
    while b"\r\n\r\n" not in buf and b"\n\n" not in buf:
        chunk = s.recv(4096)
        if not chunk:
            break
        buf += chunk
    head = buf.decode(errors="replace")
    line = head.split("\r\n", 1)[0]
    parts = line.split(" ", 2)
    code = int(parts[1]) if len(parts) >= 2 and parts[1].isdigit() else 0
    return code, head, s

def roundtrip(s, payload):
    s.settimeout(5)
    s.sendall((payload + "\n").encode())
    data = b""
    while not data.endswith(b"\n"):
        chunk = s.recv(4096)
        if not chunk:
            raise EOFError("closed")
        data += chunk
    return data.decode().strip()

def expect_closed(s):
    s.settimeout(5)
    data = s.recv(1024)
    if data != b"":
        raise AssertionError(f"expected EOF on revoked tunnel, got {data!r}")

c, _, s1 = connect_tunnel(USER_A, PASS_A)
assert c == 200 and roundtrip(s1, "one") == "node-A:one"
s1.close()

c, _, s2 = connect_tunnel(USER_B, PASS_B)
assert c == 200 and roundtrip(s2, "one") == "node-B:one"
s2.close()

c, head1, sx1 = connect_tunnel(USER_B, PASS_A)
sx1.close()
assert c == 407 and 'realm="account-proxy"' in head1 and "cage" not in head1.lower()

c, _, sx2 = connect_tunnel(USER_A, PASS_B)
sx2.close()
assert c == 407

c, _, ta = connect_tunnel(USER_A, PASS_A)
assert c == 200 and roundtrip(ta, "keep-a1") == "node-A:keep-a1"
c, _, tb = connect_tunnel(USER_B, PASS_B)
assert c == 200 and roundtrip(tb, "keep-b1") == "node-B:keep-b1"
print("PHASE_1_ISOLATION_OK", flush=True)

assert sys.stdin.readline().strip() == "DO_UNBIND_CHECK"
expect_closed(ta)
ta.close()
c, _, su = connect_tunnel(USER_A, PASS_A)
su.close()
assert c == 407
assert roundtrip(tb, "keep-b2") == "node-B:keep-b2"
print("PHASE_2_UNBIND_OK", flush=True)

assert sys.stdin.readline().strip() == "DO_DISABLE_CHECK"
expect_closed(tb)
tb.close()
c, _, sd = connect_tunnel(USER_B, PASS_B)
sd.close()
assert c == 407
print("PHASE_3_DISABLE_OK", flush=True)
`, accountProxyPort, accountProxyUserPrefix+acctA, passA, accountProxyUserPrefix+acctB, passB)

	guestInR, guestInW := io.Pipe()
	guestOutR, guestOutW := io.Pipe()
	var guestStderr bytes.Buffer

	shellErrCh := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		defer guestOutW.Close()
		code, err := l.Shell(ctx, vmName, vm.ShellOpts{
			Args:   []string{"python3", "-u", "-c", guestScript},
			Stdin:  guestInR,
			Stdout: guestOutW,
			Stderr: &guestStderr,
		})
		if err != nil {
			shellErrCh <- err
			return
		}
		if code != 0 {
			shellErrCh <- fmt.Errorf("guest script exited %d", code)
			return
		}
		shellErrCh <- nil
	}()
	defer func() { _ = guestInW.Close() }()

	rd := bufio.NewReader(guestOutR)
	waitMarker := func(want string) {
		line, readErr := rd.ReadString('\n')
		if readErr != nil {
			t.Fatalf("reading guest marker %q failed: %v stderr=%s", want, readErr, guestStderr.String())
		}
		if strings.TrimSpace(line) != want {
			t.Fatalf("got guest output %q, want %q stderr=%s", line, want, guestStderr.String())
		}
		t.Logf("guest verified: %s", want)
	}

	waitMarker("PHASE_1_ISOLATION_OK")

	cur, err := s.loadClaudeAccounts()
	if err != nil {
		t.Fatal(err)
	}
	cur.Accounts[0].ProxyNodeID = ""
	if err := s.saveClaudeAccounts(cur); err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(guestInW, "DO_UNBIND_CHECK\n")
	waitMarker("PHASE_2_UNBIND_OK")

	cur.Accounts[1].Enabled = false
	if err := s.saveClaudeAccounts(cur); err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(guestInW, "DO_DISABLE_CHECK\n")
	_ = guestInW.Close()
	waitMarker("PHASE_3_DISABLE_OK")

	if err := <-shellErrCh; err != nil {
		t.Fatalf("guest e2e script failed: %v\nstderr=%s", err, guestStderr.String())
	}

	s.closeAccountProxy()
	assertGuestAccountProxyClosed(t, l, vmName)
}

func pickFreeLoopbackPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func openAuthorizedRealGate(t *testing.T, gate *cage.EgressGate) {
	t.Helper()
	if err := gate.BeginCheck(); err != nil {
		t.Fatalf("BeginCheck: %v", err)
	}
	st := gate.Status()
	now := time.Now().UTC()
	checkIDs := []string{
		"egress_policy", "proxy_transport", "dns_transport", "guest_settings",
		"browser_settings", "filesystem_boundary", "management_boundary",
		"fail_closed", "udp_policy", "ipv6_policy", "exit_consistency",
	}
	checks := make([]cage.SafetyCheck, 0, len(checkIDs))
	for _, id := range checkIDs {
		checks = append(checks, cage.SafetyCheck{
			ID: id, Title: id, State: cage.CheckPassed, Critical: true, Evidence: "ok", CheckedAt: now,
		})
	}
	report := cage.SafetyReport{
		Policy:        cage.SafetyPolicyVersion,
		ID:            randomToken()[:16],
		RunID:         st.RunID,
		CheckID:       st.CheckID,
		Configuration: st.Configuration,
		CreatedAt:     now,
		Checks:        checks,
	}
	if err := gate.Grant(report); err != nil {
		t.Fatalf("Grant gate: %v", err)
	}
}

func probeExitViaEgress(ctx context.Context, cfg cage.Config) (string, error) {
	eg, err := cage.NewEgress(cfg)
	if err != nil {
		return "", err
	}
	tr := &http.Transport{DialContext: eg.DialContext, DisableKeepAlives: true}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, Timeout: 20 * time.Second}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://cloudflare.com/cdn-cgi/trace", nil)
	if err != nil {
		return "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8192))
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(body), "\n") {
		if ip, ok := strings.CutPrefix(strings.TrimSpace(line), "ip="); ok && ip != "" {
			return ip, nil
		}
	}
	return "", fmt.Errorf("trace missing ip field (status=%d)", resp.StatusCode)
}

// TestAccountProxyRealEgressGateE2E exercises the complete production path
// without any mocked node socket: real Lima guest -> ssh -R 127.0.0.1:18963 ->
// accountProxy -> real cage.OpenGateClient().PrepareAccountNode() -> real
// nodeHandler (DoH /dns + exitpolicy verifyNodeExit + CONNECT) -> isolated
// mihomo instance -> real outbound nodes.
//
// Set CAGE_E2E_REAL_PROXY_SOURCES (read-only path to a managedproxy sources.json)
// and CAGE_E2E_MIHOMO_BIN (path to mihomo binary) to run; test logs redact all
// credentials and exit IP addresses.
func TestAccountProxyRealEgressGateE2E(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("real egress gate E2E requires macOS or Linux host")
	}
	srcPath := strings.TrimSpace(os.Getenv("CAGE_E2E_REAL_PROXY_SOURCES"))
	mihomoBin := strings.TrimSpace(os.Getenv("CAGE_E2E_MIHOMO_BIN"))
	if srcPath == "" || mihomoBin == "" {
		t.Skip("set CAGE_E2E_REAL_PROXY_SOURCES and CAGE_E2E_MIHOMO_BIN to run real egress gate E2E")
	}

	rawSrc, err := os.ReadFile(srcPath)
	if err != nil {
		t.Fatalf("read sources.json: %v", err)
	}
	var srcStore managedproxy.Store
	if err := json.Unmarshal(rawSrc, &srcStore); err != nil {
		t.Fatalf("parse sources.json: %v", err)
	}
	var availableNodes []managedproxy.Node
	blocked := srcStore.BlockedNodes()
	for _, src := range srcStore.Sources {
		for _, n := range src.Nodes {
			if blocked[n.ID] == "" {
				availableNodes = append(availableNodes, n)
			}
		}
	}
	if len(availableNodes) < 2 {
		t.Fatalf("need at least 2 unblocked proxy nodes in %s, found %d", srcPath, len(availableNodes))
	}

	_, profile, _, limaHome, vmShareDir, _ := createE2ETempWorkspace(t)

	startIsolatedMihomo := func(st managedproxy.Store) func() {
		if err := st.Save(profile); err != nil {
			t.Fatalf("save isolated store: %v", err)
		}
		proxyDir := managedproxy.Dir(profile)
		rendered, err := st.Runtime(profile)
		if err != nil {
			t.Fatalf("render isolated mihomo config: %v", err)
		}
		if runtime.GOOS == "darwin" {
			if iface, ifErr := managedproxy.EgressInterface(context.Background(), profile); ifErr == nil && iface != "" {
				if bound, bindErr := managedproxy.BindInterface(rendered, iface); bindErr == nil {
					rendered = bound
				}
			}
		}
		cfgYAMLPath := filepath.Join(proxyDir, "config.yaml")
		if err := managedproxy.Write(cfgYAMLPath, rendered); err != nil {
			t.Fatalf("write isolated config.yaml: %v", err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		cmd := exec.CommandContext(ctx, mihomoBin, "-d", proxyDir, "-f", cfgYAMLPath)
		cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + proxyDir}
		var out bytes.Buffer
		cmd.Stdout = &out
		cmd.Stderr = &out
		if err := cmd.Start(); err != nil {
			cancel()
			t.Fatalf("start isolated mihomo: %v", err)
		}
		done := make(chan error, 1)
		go func() {
			done <- cmd.Wait()
		}()
		stopped := false
		stop := func() {
			if stopped {
				return
			}
			stopped = true
			cancel()
			<-done
		}
		readyDeadline := time.Now().Add(15 * time.Second)
		for {
			select {
			case exitErr := <-done:
				stopped = true
				cancel()
				t.Fatalf("isolated mihomo exited early (%v): %s", exitErr, diagnostics.Redact(out.String()))
			default:
			}
			c, dialErr := net.DialTimeout("tcp4", fmt.Sprintf("127.0.0.1:%d", st.Port), 500*time.Millisecond)
			if dialErr == nil {
				_ = c.Close()
				break
			}
			if time.Now().After(readyDeadline) {
				stop()
				t.Fatalf("isolated mihomo did not listen on port %d: %v\noutput: %s", st.Port, dialErr, diagnostics.Redact(out.String()))
			}
			time.Sleep(200 * time.Millisecond)
		}
		return stop
	}

	guestDNS := append([]string(nil), srcStore.GuestDNS...)
	if len(guestDNS) == 0 {
		guestDNS = []string{"https://1.1.1.1/dns-query"}
	}
	bootstrapDNS := append([]string(nil), srcStore.BootstrapDNS...)

	// Phase 1: probe candidate real nodes in an isolated mihomo instance to pick
	// two verified working nodes (preferring distinct exit IPs).
	probeStore := managedproxy.Store{
		Version:      1,
		Port:         pickFreeLoopbackPort(t),
		Auth:         managedproxy.Token(),
		Revision:     managedproxy.Token(),
		Selected:     availableNodes[0].ID,
		GuestDNS:     guestDNS,
		BootstrapDNS: bootstrapDNS,
		Sources:      append([]managedproxy.Source(nil), srcStore.Sources...),
	}
	stopProbeMihomo := startIsolatedMihomo(probeStore)

	baseCfg := defaultConfig()
	baseCfg.ProxyURL = probeStore.Endpoint()
	baseCfg.ProxyRevision = probeStore.Revision
	baseCfg.ExitPolicy = exitpolicy.Policy{Mode: "dynamic", Scope: "country"}

	type probedNode struct {
		node   managedproxy.Node
		exitIP string
	}
	var working []probedNode
	for _, n := range availableNodes {
		ep, epErr := probeStore.NodeEndpoint(n.ID)
		if epErr != nil {
			continue
		}
		ncfg := baseCfg
		ncfg.ProxyURL = ep
		pctx, pcancel := context.WithTimeout(context.Background(), 20*time.Second)
		ip, probeErr := probeExitViaEgress(pctx, ncfg)
		pcancel()
		if probeErr == nil && ip != "" {
			working = append(working, probedNode{node: n, exitIP: ip})
		}
	}
	stopProbeMihomo()
	if len(working) < 2 {
		t.Fatalf("need at least 2 working outbound nodes for real egress verification, got %d", len(working))
	}
	nodeA := working[0]
	nodeB := working[1]
	for _, candidate := range working[1:] {
		if candidate.exitIP != nodeA.exitIP {
			nodeB = candidate
			break
		}
	}

	// Phase 2: build the final isolated store with default Selected=nodeB (so
	// account A bound to nodeA proves traffic does not fall back to default),
	// a synthetic unreachable node, and a verified-working clone of nodeA with
	// an intentionally mismatched ExitPolicy (CountryCode "AQ").
	deadNodeID := strings.Repeat("d", 24)
	badPolicyNodeID := strings.Repeat("e", 24)
	cloneCfg := make(map[string]any, len(nodeA.node.Config))
	for k, v := range nodeA.node.Config {
		cloneCfg[k] = v
	}
	cloneCfg["name"] = badPolicyNodeID
	store := managedproxy.Store{
		Version:      1,
		Port:         pickFreeLoopbackPort(t),
		Auth:         managedproxy.Token(),
		Revision:     managedproxy.Token(),
		Selected:     nodeB.node.ID,
		GuestDNS:     guestDNS,
		BootstrapDNS: bootstrapDNS,
		Sources: append(append([]managedproxy.Source(nil), srcStore.Sources...), managedproxy.Source{
			ID:   strings.Repeat("8", 24),
			Name: "e2e-synthetic",
			Nodes: []managedproxy.Node{
				{ID: deadNodeID, Name: "e2e-dead", Type: "socks5", Config: map[string]any{"name": deadNodeID, "type": "socks5", "server": "dead.invalid", "port": 1080}},
				{ID: badPolicyNodeID, Name: "e2e-bad-policy", Type: nodeA.node.Type, Config: cloneCfg},
			},
		}),
		ExitPolicies: map[string]exitpolicy.Policy{
			badPolicyNodeID: {Mode: "dynamic", Scope: "country", CountryCode: "AQ"},
		},
	}
	stopMihomo := startIsolatedMihomo(store)
	t.Cleanup(stopMihomo)
	baseCfg.ProxyURL = store.Endpoint()
	baseCfg.ProxyRevision = store.Revision

	acctA := strings.Repeat("a", 24)
	acctB := strings.Repeat("b", 24)
	acctDead := strings.Repeat("c", 24)
	acctBadPolicy := strings.Repeat("f", 24)

	s := &Server{
		profile:    profile,
		configPath: filepath.Join(profile, "config.json"),
		token:      randomToken(),
		origin:     "http://127.0.0.1:17777",
	}
	t.Cleanup(func() {
		s.closeAccountProxy()
		s.mu.Lock()
		cancel := s.lifeCancel
		s.closing = true
		s.mu.Unlock()
		if cancel != nil {
			cancel()
		}
	})
	if err := writePrivate(s.configPath, baseCfg); err != nil {
		t.Fatal(err)
	}
	list := claudeAccountList{
		Accounts: []claudeAccount{
			{ID: acctA, Number: 1, Name: "alpha", Email: "a@example.com", Source: "managed", ProfileID: acctA, ProxyNodeID: nodeA.node.ID, Enabled: true, Status: "ready"},
			{ID: acctB, Number: 2, Name: "beta", Email: "b@example.com", Source: "managed", ProfileID: acctB, ProxyNodeID: nodeB.node.ID, Enabled: true, Status: "ready"},
			{ID: acctDead, Number: 3, Name: "dead", Email: "d@example.com", Source: "managed", ProfileID: acctDead, ProxyNodeID: deadNodeID, Enabled: true, Status: "ready"},
			{ID: acctBadPolicy, Number: 4, Name: "badpolicy", Email: "p@example.com", Source: "managed", ProfileID: acctBadPolicy, ProxyNodeID: badPolicyNodeID, Enabled: true, Status: "ready"},
		},
		Scheduling: (claudeScheduling{}).defaults(),
	}
	if err := s.saveClaudeAccounts(list); err != nil {
		t.Fatal(err)
	}

	// Boot real isolated Lima guest VM.
	l, err := vm.NewLima(limaHome, vmShareDir)
	if err != nil {
		t.Fatal(err)
	}
	vmName := cage.InstanceName(profile, s.environmentDir())
	bootCtx := instance.WithWatchHostAgentTimeout(context.Background(), 12*time.Minute)
	mounts := []vm.Mount{}
	rev := vm.ReverseSSHFS
	if err := l.Create(bootCtx, vmName, "template:debian-13", vm.Settings{CPUs: 1, MemoryGiB: 2, DiskGiB: 10, Mounts: &mounts, MountType: &rev, NoContainerd: true}, io.Discard); err != nil {
		t.Fatalf("create e2e VM: %v", err)
	}
	t.Cleanup(func() {
		s.closeAccountProxy()
		_ = l.Delete(context.Background(), vmName)
	})

	var bootLog bytes.Buffer
	startAt := time.Now()
	if err := l.Start(bootCtx, vmName, &bootLog); err != nil {
		t.Fatalf("start e2e VM: %v\n%s", err, bootLog.String())
	}
	t.Logf("isolated real-egress guest VM %s booted in %v", vmName, time.Since(startAt).Round(time.Second))

	// Start real cage EgressGate + GateControl on the VM's instanceDir so
	// accountProxy uses the real PrepareAccountNode + nodeHandler (NO mocks).
	gate, err := cage.NewEgressGate(baseCfg)
	if err != nil {
		t.Fatalf("NewEgressGate: %v", err)
	}
	stopControl, err := cage.StartGateControl(s.configPath, s.instanceDir(), gate)
	if err != nil {
		t.Fatalf("StartGateControl: %v", err)
	}
	t.Cleanup(func() {
		gate.Close("e2e cleanup")
		stopControl()
	})
	openAuthorizedRealGate(t, gate)

	s.mu.Lock()
	s.preferences.AccountProxy = true
	s.ready = true
	s.mu.Unlock()
	s.ensureAccountProxy()
	if s.currentRunningAccountProxy() == nil {
		t.Fatal("accountProxy did not start ssh -R forward")
	}
	waitForGuestAccountProxy(t, l, vmName)

	view, err := s.buildAccountProxyView(true)
	if err != nil {
		t.Fatal(err)
	}
	passByID := make(map[string]string, len(view.Accounts))
	for _, a := range view.Accounts {
		u, parseErr := url.Parse(a.ProxyURL)
		if parseErr != nil || u.User == nil {
			t.Fatalf("missing proxy_url for %s", a.Name)
		}
		p, _ := u.User.Password()
		passByID[a.ID] = p
	}

	guestScript := fmt.Sprintf(`
import base64, socket, ssl, sys

PORT = %d
USER_A, PASS_A, EXPECT_A = %q, %q, %q
USER_B, PASS_B, EXPECT_B = %q, %q, %q
USER_DEAD, PASS_DEAD = %q, %q
USER_BADPOL, PASS_BADPOL = %q, %q

def open_connect(user, passw, host="cloudflare.com:443", timeout=25):
    s = socket.create_connection(("127.0.0.1", PORT), timeout=timeout)
    s.settimeout(timeout)
    auth = base64.b64encode(f"{user}:{passw}".encode()).decode()
    req = f"CONNECT {host} HTTP/1.1\r\nHost: {host}\r\nProxy-Authorization: Basic {auth}\r\n\r\n"
    s.sendall(req.encode())
    buf = b""
    while b"\r\n\r\n" not in buf and b"\n\n" not in buf:
        chunk = s.recv(4096)
        if not chunk:
            break
        buf += chunk
    line = buf.decode(errors="replace").split("\r\n", 1)[0]
    parts = line.split(" ", 2)
    code = int(parts[1]) if len(parts) >= 2 and parts[1].isdigit() else 0
    return code, s

def fetch_trace_ip(user, passw):
    code, raw = open_connect(user, passw, "cloudflare.com:443")
    if code != 200:
        raw.close()
        return code, ""
    ctx = ssl.create_default_context()
    tls = ctx.wrap_socket(raw, server_hostname="cloudflare.com")
    try:
        tls.settimeout(20)
        tls.sendall(b"GET /cdn-cgi/trace HTTP/1.1\r\nHost: cloudflare.com\r\nConnection: close\r\n\r\n")
        resp = b""
        while True:
            chunk = tls.recv(4096)
            if not chunk:
                break
            resp += chunk
        for line in resp.decode(errors="replace").splitlines():
            if line.startswith("ip="):
                return 200, line[3:].strip()
        return 200, ""
    finally:
        tls.close()

# 1. Real DoH + HTTPS via bound node A and node B.
cA, ipA = fetch_trace_ip(USER_A, PASS_A)
assert cA == 200 and ipA == EXPECT_A, f"nodeA mismatch code={cA} matched={ipA == EXPECT_A}"
cB, ipB = fetch_trace_ip(USER_B, PASS_B)
assert cB == 200 and ipB == EXPECT_B, f"nodeB mismatch code={cB} matched={ipB == EXPECT_B}"
print(f"REAL_ROUTING_OK distinct_exits={ipA != ipB}", flush=True)

# 2. Cross-account credential denial.
cCross, sx = open_connect(USER_B, PASS_A, "cloudflare.com:443", timeout=10)
sx.close()
assert cCross == 407, f"cross expected 407 got {cCross}"

# 3. Unreachable node fails closed (no fallback to default exit).
cDead, sdead = open_connect(USER_DEAD, PASS_DEAD, "cloudflare.com:443", timeout=25)
sdead.close()
assert cDead in (403, 502), f"dead node expected 403/502 got {cDead}"

# 4. Exit-policy mismatch node fails closed at real gate (403, no fallback).
cBadPol, sbad = open_connect(USER_BADPOL, PASS_BADPOL, "cloudflare.com:443", timeout=25)
sbad.close()
assert cBadPol == 403, f"bad policy node expected 403 got {cBadPol}"
print(f"REAL_FAIL_CLOSED_OK cross={cCross} dead={cDead} bad_policy={cBadPol}", flush=True)

# 5. Persistent real TLS connection terminates immediately on unbind / disable.
ctx = ssl.create_default_context()
c1, rawA = open_connect(USER_A, PASS_A, "cloudflare.com:443")
assert c1 == 200
tlsA = ctx.wrap_socket(rawA, server_hostname="cloudflare.com")
tlsA.settimeout(15)
tlsA.sendall(b"HEAD /cdn-cgi/trace HTTP/1.1\r\nHost: cloudflare.com\r\nConnection: keep-alive\r\n\r\n")
hdr = b""
while b"\r\n\r\n" not in hdr:
    chunk = tlsA.recv(4096)
    assert chunk, "unexpected EOF reading keep-alive HEAD response"
    hdr += chunk
assert b"HTTP/1.1 " in hdr, f"unexpected HEAD response: {hdr[:80]!r}"
print("REAL_TUNNEL_READY", flush=True)

assert sys.stdin.readline().strip() == "CHECK_UNBIND"
tlsA.settimeout(5)
try:
    rem = tlsA.recv(1024)
    assert rem == b"", f"expected EOF on unbound real TLS tunnel, got {len(rem)} bytes"
except (OSError, ssl.SSLError):
    pass
finally:
    tlsA.close()
cAfter, sAfter = open_connect(USER_A, PASS_A, "cloudflare.com:443", timeout=10)
sAfter.close()
assert cAfter == 407, f"post-unbind reconnect expected 407 got {cAfter}"
print("REAL_UNBIND_OK", flush=True)
`,
		accountProxyPort,
		accountProxyUserPrefix+acctA, passByID[acctA], nodeA.exitIP,
		accountProxyUserPrefix+acctB, passByID[acctB], nodeB.exitIP,
		accountProxyUserPrefix+acctDead, passByID[acctDead],
		accountProxyUserPrefix+acctBadPolicy, passByID[acctBadPolicy],
	)

	guestInR, guestInW := io.Pipe()
	guestOutR, guestOutW := io.Pipe()
	var guestStderr bytes.Buffer

	shellErrCh := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		defer guestOutW.Close()
		code, err := l.Shell(ctx, vmName, vm.ShellOpts{
			Args:   []string{"python3", "-u", "-c", guestScript},
			Stdin:  guestInR,
			Stdout: guestOutW,
			Stderr: &guestStderr,
		})
		if err != nil {
			shellErrCh <- err
			return
		}
		if code != 0 {
			shellErrCh <- fmt.Errorf("guest script exited %d", code)
			return
		}
		shellErrCh <- nil
	}()
	defer func() { _ = guestInW.Close() }()

	rd := bufio.NewReader(guestOutR)
	waitPrefix := func(prefix string) string {
		line, readErr := rd.ReadString('\n')
		if readErr != nil {
			t.Fatalf("waiting for %q failed: %v stderr=%s", prefix, readErr, guestStderr.String())
		}
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, prefix) {
			t.Fatalf("got guest output %q, want prefix %q stderr=%s", trimmed, prefix, guestStderr.String())
		}
		t.Logf("guest verified: %s", trimmed)
		return trimmed
	}

	waitPrefix("REAL_ROUTING_OK")
	waitPrefix("REAL_FAIL_CLOSED_OK")
	waitPrefix("REAL_TUNNEL_READY")

	// Unbind acctA while its real TLS tunnel is open.
	cur, err := s.loadClaudeAccounts()
	if err != nil {
		t.Fatal(err)
	}
	cur.Accounts[0].ProxyNodeID = ""
	if err := s.saveClaudeAccounts(cur); err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(guestInW, "CHECK_UNBIND\n")
	_ = guestInW.Close()
	waitPrefix("REAL_UNBIND_OK")

	if err := <-shellErrCh; err != nil {
		t.Fatalf("real egress guest script failed: %v\nstderr=%s", err, guestStderr.String())
	}

	s.closeAccountProxy()
	assertGuestAccountProxyClosed(t, l, vmName)
}
