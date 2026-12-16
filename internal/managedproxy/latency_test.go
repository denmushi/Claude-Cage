package managedproxy

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
)

// The transport fixtures exercise the bundled core against an in-process HTTP
// server. Apply this replacement only to the isolated test process, after the
// production importer and lifecycle checks have accepted the remote node.
func attachLocalTestServer(t *testing.T, ctx context.Context, profile string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(Dir(profile), "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	const server = "server: upstream.example.test"
	if strings.Count(string(raw), server) != 1 {
		t.Fatal("expected one upstream fixture")
	}
	payload := strings.Replace(string(raw), server, "server: 127.0.0.1", 1)
	if err := API(ctx, profile, "PUT", "/configs", map[string]string{"payload": payload}, nil); err != nil {
		t.Fatal(err)
	}
}

// prepareCoreSocket makes the directory of the core's control socket, as
// starting the core does. Call it before generating the configuration: on
// Windows the socket's place is settled when its directory is created.
func prepareCoreSocket(t *testing.T, profile string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		if _, err := WindowsSocket(profile); err != nil {
			t.Fatal(err)
		}
	} else if err := os.MkdirAll(filepath.Dir(Socket(profile)), 0700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(filepath.Dir(Socket(profile))) })
}

// This runs the bundled core against local servers. A slow CONNECT handshake
// must affect elapsed time without inflating the displayed request latency.
func TestCoreLatencyExcludesProxyHandshake(t *testing.T) {
	if os.Getenv("CAGE_PROXY_INTEGRATION") != "1" {
		t.Skip("requires a test binary beside the bundled Mihomo")
	}
	var requests, connections atomic.Int32
	const handshake = 500 * time.Millisecond
	var nextHandshake atomic.Int64
	nextHandshake.Store(int64(handshake))
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodHead {
			t.Error("latency probe must use HEAD")
		}
		requests.Add(1)
		nextHandshake.Store(0) // only a completed connection warms the route
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(target.Close)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			t.Error("expected proxy CONNECT")
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		remote, err := net.Dial("tcp", strings.TrimPrefix(target.URL, "http://"))
		if err != nil {
			t.Error(err)
			return
		}
		defer remote.Close()
		client, buffered, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer client.Close()
		connections.Add(1)
		time.Sleep(time.Duration(nextHandshake.Load()))
		if _, err := io.WriteString(client, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
			return
		}
		go func() {
			_, _ = io.Copy(remote, buffered)
			_ = remote.(*net.TCPConn).CloseWrite()
		}()
		_, _ = io.Copy(client, remote)
	}))
	t.Cleanup(upstream.Close)

	profile := t.TempDir()
	s, err := Load(profile)
	if err != nil {
		t.Fatal(err)
	}
	address := strings.TrimPrefix(upstream.URL, "http://")
	_, port, _ := net.SplitHostPort(address)
	if err := s.Import("local", "", []byte("proxies: [{name: local, type: http, server: upstream.example.test, port: "+port+"}]"), "local", 0, ""); err != nil {
		t.Fatal(err)
	}
	mixedPort, releasePort := reserveTestMixedPort(t)
	s.Selected, s.Port = s.Sources[0].Nodes[0].ID, mixedPort
	prepareCoreSocket(t, profile)
	data, err := s.Runtime(profile)
	if err != nil {
		t.Fatal(err)
	}
	interfaces, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	loopback := ""
	for _, iface := range interfaces {
		if iface.Flags&net.FlagLoopback != 0 {
			loopback = iface.Name
			break
		}
	}
	data, err = BindInterface(data, loopback)
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(Dir(profile), "config.yaml")
	if err := Write(config, data); err != nil {
		t.Fatal(err)
	}
	core, err := CorePath()
	if err != nil {
		t.Fatal(err)
	}
	log, err := os.Create(filepath.Join(profile, "core.log"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(core, "-d", Dir(profile), "-f", config)
	cmd.Env, cmd.Stdout, cmd.Stderr = coreEnvironment(Dir(profile)), log, log
	releasePort()
	if err := cmd.Start(); err != nil {
		log.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait(); _ = log.Close() })
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for !Running(ctx, profile, s) {
		select {
		case <-ctx.Done():
			t.Fatal("generated configuration did not become ready")
		case <-ticker.C:
		}
	}
	attachLocalTestServer(t, ctx, profile)
	start := time.Now()
	delay, err := ProbeDelay(ctx, profile, s.Selected, target.URL)
	if err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(start)
	if delay <= 0 || elapsed-time.Duration(delay)*time.Millisecond < handshake-100*time.Millisecond || requests.Load() != 2 || connections.Load() != 1 {
		t.Fatalf("delay=%dms elapsed=%s HEADs=%d connections=%d; expected two requests on one connection with handshake excluded", delay, elapsed, requests.Load(), connections.Load())
	}
	t.Logf("reported=%dms elapsed=%s HEADs=%d CONNECTs=%d", delay, elapsed, requests.Load(), connections.Load())
	t.Run("cold selected route", func(t *testing.T) {
		nextHandshake.Store(int64(12 * time.Second))
		endpoint, err := url.Parse(s.Endpoint())
		if err != nil {
			t.Fatal(err)
		}
		client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(endpoint), DisableKeepAlives: true}, Timeout: 15 * time.Second}
		coldRequests := requests.Load()
		if response, err := client.Head(target.URL); err == nil {
			response.Body.Close()
			t.Fatal("ordinary forwarding completed a cold 12-second handshake")
		}
		if requests.Load() != coldRequests {
			t.Fatal("cold probe reached the target")
		}
		if err := WarmSelectedRoute(ctx, profile, target.URL); err != nil {
			t.Fatalf("cold handshake through selected group: %v", err)
		}
		start := time.Now()
		response, err := client.Head(target.URL)
		if err != nil {
			t.Fatal("ordinary forwarding after warm-up:", err)
		}
		response.Body.Close()
		if response.StatusCode != http.StatusNoContent {
			t.Fatalf("forwarded status = %d", response.StatusCode)
		}
		t.Logf("ordinary forwarding after cold handshake: %s", time.Since(start))
	})
	var legacy map[string]any
	if err := yaml.Unmarshal(data, &legacy); err != nil {
		t.Fatal(err)
	}
	legacy["unified-delay"] = false
	legacyData, err := yaml.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err := API(ctx, profile, "PUT", "/configs", map[string]string{"payload": string(legacyData)}, nil); err != nil {
		t.Fatal(err)
	}
	if Running(ctx, profile, s) {
		t.Fatal("core using the old latency metric was accepted for reuse")
	}
}

func TestDelayErrorKeepsCoreFailureClass(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{&coreError{stage: "api.http-404", status: 404}, "节点未载入核心"},
		{&coreError{stage: "api.http-504", status: 504}, "测速超时"},
		{&coreError{stage: "api.http-408", status: 408}, "测速超时"},
		{&coreError{stage: "api.http-503", status: 503}, "连接节点或上游代理时出错"},
		{&coreError{stage: "api.http-500", status: 500}, "HTTP 500"},
		{&coreError{stage: "api.transport", err: syscall.ECONNREFUSED}, "代理核心未运行"},
		{&coreError{stage: "api.decode", err: errors.New("bad json")}, "api.decode"},
	} {
		got := DelayError(tc.err).Error()
		if !strings.Contains(got, tc.want) {
			t.Errorf("DelayError(%v) = %q, want %q", tc.err, got, tc.want)
		}
		if tc.want != "节点未载入核心" && strings.Contains(got, "请先应用节点以载入当前列表") {
			t.Errorf("a loaded node failure still blamed loading: %q", got)
		}
	}
}
