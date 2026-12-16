//go:build e2e

package workbench

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/lima-vm/lima/v2/pkg/instance"
	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
	"github.com/Lee-xeo/Claude-Cage/internal/vm"
)

func TestAccountProxyRealGuestE2E(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("real guest E2E requires macOS or Linux host")
	}

	// Use short /tmp root so Lima's Unix sockets stay well below macOS 104-byte limit,
	// completely isolated from ~/.claude-cage and any running desktop Cage instance.
	if runtime.GOOS == "darwin" {
		t.Setenv("TMPDIR", "/tmp")
	}
	root, err := os.MkdirTemp("/tmp", "ap-e2e-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })

	profile := filepath.Join(root, "profile")
	stateDir := filepath.Join(profile, "state")
	limaHome := filepath.Join(stateDir, "lima")
	vmShareDir := filepath.Join(root, "vm-share")
	cacheDir := strings.TrimSpace(os.Getenv("CAGE_LIMA_CACHE_DIR"))
	if cacheDir == "" {
		cacheDir = filepath.Join(root, "cache")
	}
	for _, d := range []string{profile, stateDir, limaHome, vmShareDir, cacheDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	t.Setenv("LIMA_HOME", limaHome)
	t.Setenv("CAGE_LOGICAL_LIMA_HOME", "")
	t.Setenv("LIMA_TEMPLATES_PATH", "")
	t.Setenv("CAGE_LIMA_CACHE_DIR", cacheDir)
	t.Setenv("AGENT_VM_LIMA_HOME", limaHome)
	t.Setenv("AGENT_VM_STATE_DIR", stateDir)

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
	if err := os.MkdirAll(s.environmentDir(), 0o700); err != nil {
		t.Fatal(err)
	}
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
				{ID: nodeA, Name: "node-a", Type: "socks5", Config: map[string]any{"server": "203.0.113.10", "port": 1080}},
				{ID: nodeB, Name: "node-b", Type: "socks5", Config: map[string]any{"server": "203.0.113.11", "port": 1081}},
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

	// Wait until guest loopback 127.0.0.1:18963 starts accepting connections.
	waitCtx, waitCancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer waitCancel()
	for {
		var probeOut bytes.Buffer
		code, err := l.Shell(waitCtx, vmName, vm.ShellOpts{
			Args:   []string{"python3", "-c", "import socket; s=socket.create_connection(('127.0.0.1', 18963), 1); s.close()"},
			Stdout: &probeOut, Stderr: &probeOut,
		})
		if err == nil && code == 0 {
			break
		}
		if waitCtx.Err() != nil {
			t.Fatalf("guest 127.0.0.1:18963 forward not ready: err=%v out=%s", err, probeOut.String())
		}
		time.Sleep(250 * time.Millisecond)
	}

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
    line = buf.split(b"\r\n", 1)[0].decode(errors="replace")
    parts = line.split(" ", 2)
    code = int(parts[1]) if len(parts) >= 2 and parts[1].isdigit() else 0
    return code, s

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

# 1. Verify isolation and cross-account denial.
c, s1 = connect_tunnel(USER_A, PASS_A)
assert c == 200, f"A->A expected 200 got {c}"
r1 = roundtrip(s1, "one")
assert r1 == "node-A:one", f"unexpected A reply: {r1}"
s1.close()

c, s2 = connect_tunnel(USER_B, PASS_B)
assert c == 200, f"B->B expected 200 got {c}"
r2 = roundtrip(s2, "one")
assert r2 == "node-B:one", f"unexpected B reply: {r2}"
s2.close()

c, sx1 = connect_tunnel(USER_B, PASS_A)
sx1.close()
assert c == 407, f"cross A->B expected 407 got {c}"

c, sx2 = connect_tunnel(USER_A, PASS_B)
sx2.close()
assert c == 407, f"cross B->A expected 407 got {c}"

# 2. Keep persistent tunnels open for A and B across host mutations.
c, ta = connect_tunnel(USER_A, PASS_A)
assert c == 200 and roundtrip(ta, "keep-a1") == "node-A:keep-a1"
c, tb = connect_tunnel(USER_B, PASS_B)
assert c == 200 and roundtrip(tb, "keep-b1") == "node-B:keep-b1"
print("PHASE_1_ISOLATION_OK", flush=True)

assert sys.stdin.readline().strip() == "DO_UNBIND_CHECK"
expect_closed(ta)
ta.close()
c, su = connect_tunnel(USER_A, PASS_A)
su.close()
assert c == 407, f"unbound A reconnect expected 407 got {c}"
assert roundtrip(tb, "keep-b2") == "node-B:keep-b2"
print("PHASE_2_UNBIND_OK", flush=True)

assert sys.stdin.readline().strip() == "DO_DISABLE_CHECK"
expect_closed(tb)
tb.close()
c, sd = connect_tunnel(USER_B, PASS_B)
sd.close()
assert c == 407, f"disabled B reconnect expected 407 got {c}"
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

	// Unbind acctA while keeping acctB active.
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

	// Disable acctB while its tunnel is open.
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

	// Closing proxy on host tears down guest 127.0.0.1:18963 listener.
	s.closeAccountProxy()
	closeCtx, closeCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer closeCancel()
	closeCode, closeErr := l.Shell(closeCtx, vmName, vm.ShellOpts{
		Args: []string{"python3", "-c", "import socket, sys\ntry:\n s=socket.create_connection(('127.0.0.1', 18963), 1)\n s.close()\n sys.exit(1)\nexcept OSError:\n sys.exit(0)"},
	})
	if closeErr != nil || closeCode != 0 {
		t.Fatalf("expected 127.0.0.1:18963 closed after closeAccountProxy, code=%d err=%v", closeCode, closeErr)
	}
}
