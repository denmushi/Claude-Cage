package cage

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
	"github.com/Lee-xeo/Claude-Cage/internal/usererror"
)

// stallingTLSServices accepts TCP and never answers the ClientHello, which the
// probe reports as a TLS handshake timeout. onAccept runs for every connection,
// standing in for the core logging while it dials the node.
func stallingTLSServices(t *testing.T, onAccept func()) []exitProbeService {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	t.Cleanup(func() { close(done); ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			onAccept()
			go func(conn net.Conn) {
				defer conn.Close()
				<-done
			}(c)
		}
	}()
	return []exitProbeService{{id: "a", name: "主检测服务", endpoint: "https://" + ln.Addr().String()}, {id: "b", name: "备用检测服务", endpoint: "https://" + ln.Addr().String()}}
}

func useDiagnosticStore(t *testing.T) *diagnostics.Store {
	t.Helper()
	store := diagnostics.New(t.TempDir())
	previous := diagnostics.Default()
	diagnostics.SetDefault(store)
	t.Cleanup(func() { diagnostics.SetDefault(previous) })
	return store
}

func dialFailureRecord(stage, cause, hop string) string {
	record := managedproxy.DialFailureMarker + stage + "/" + cause
	if hop != "" {
		record += " hop=" + hop
	}
	if stage == managedproxy.DialStageResolve {
		record += " server=domain"
	}
	return record
}

func TestTargetDNSDoesNotOutvoteHandshakeTimeout(t *testing.T) {
	store := useDiagnosticStore(t)
	stream := managedproxy.CoreLogStream(store, t.TempDir(), "warn")
	const dial = "[TCP] dial CAGE (match InUser/cage) 127.0.0.1:5000 --> site.example:443 error: "
	for _, reason := range []string{
		"dns resolve failed: context deadline exceeded",
		"context deadline exceeded",
		"dns resolve failed: context deadline exceeded",
	} {
		if _, err := stream.Write([]byte(dial + reason + "\n")); err != nil {
			t.Fatal(err)
		}
	}
	if err := stream.Close(); err != nil {
		t.Fatal(err)
	}
	// Older cores could have left a marker without any node-domain evidence.
	if err := store.Record("warn", "proxy", "cage-dial-failure=resolve/unavailable"); err != nil {
		t.Fatal(err)
	}
	failure, onlyTimeouts := coreDialFailure(time.Now().Add(-time.Minute))
	if failure == nil || !onlyTimeouts || failure.Stage != managedproxy.DialStageHandshake || failure.Cause != "timeout" {
		t.Fatalf("expected only a handshake timeout, got %+v, timeouts=%v", failure, onlyTimeouts)
	}
	err := dialFailureError(failure, nil, "", onlyTimeouts)
	if usererror.Code(err) != "node.handshake.timeout" || !ExitProbeTransient(err) || !strings.Contains(err.Error(), "UDP") {
		t.Fatalf("unexpected diagnosis or retry policy: %v", err)
	}
}

func TestExitProbeReportsCoreRealityAuthFailure(t *testing.T) {
	for _, tc := range []struct {
		name     string
		selected bool
		hops     []string
		want     []string
		unwanted []string
	}{
		{"relay on applied route", true, []string{managedproxy.RouteHopRelay}, []string{"代理链中的中转节点"}, []string{"最终出口节点", "SNI 嗅探"}},
		{"exit on applied route", true, []string{managedproxy.RouteHopExit}, []string{"代理链中的最终出口节点", "SNI 嗅探"}, []string{"中转节点"}},
		{"single node", true, []string{managedproxy.RouteHopSingle}, []string{"所选代理节点"}, []string{"中转节点", "最终出口节点", "SNI 嗅探"}},
		{"conflicting hops", true, []string{managedproxy.RouteHopRelay, managedproxy.RouteHopExit}, []string{"代理核心与代理节点握手"}, []string{"中转节点", "最终出口节点", "SNI 嗅探"}},
		{"unconfirmed hop", true, []string{""}, []string{"代理核心与代理节点握手"}, []string{"中转节点", "最终出口节点", "SNI 嗅探"}},
		{"other route", false, []string{managedproxy.RouteHopRelay}, []string{"代理核心与代理节点握手"}, []string{"中转节点", "最终出口节点", "SNI 嗅探"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := useDiagnosticStore(t)
			services := stallingTLSServices(t, func() {
				_ = store.Record("warn", "proxy", "[TCP] dial CAGE --> ipv4.icanhazip.com:443 error: 203.0.113.5:443 connect error: REALITY authentication failed")
				for _, hop := range tc.hops {
					_ = store.Record("warn", "proxy", dialFailureRecord(managedproxy.DialStageHandshake, "reality", hop))
				}
			})
			var checks atomic.Int32
			reachable := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				checks.Add(1)
				w.WriteHeader(http.StatusNoContent)
			}))
			defer reachable.Close()
			ctx := context.Background()
			if tc.selected {
				ctx = context.WithValue(ctx, selectedRouteProbe{}, true)
			}
			ip, err := probeExitIPServices(ctx, &http.Client{Timeout: 150 * time.Millisecond}, services, time.Minute, reachable.URL)
			if ip != "" || !errors.Is(err, ErrRealityAuthFailed) || errors.Is(err, ErrTLSHandshakeFailed) || errors.Is(err, ErrProxyConnectFailed) {
				t.Fatalf("expected ErrRealityAuthFailed only, got ip=%q err=%v", ip, err)
			}
			message := err.Error()
			for _, want := range append([]string{"代理节点 REALITY 认证失败", "public-key", "short-id", "servername", "support-x25519mlkem768", "不是目标网站的 TLS 问题", "不会有帮助", "外网保持关闭", "备用检测服务", "（代码 node.handshake.reality）"}, tc.want...) {
				if !strings.Contains(message, want) {
					t.Fatalf("missing %q: %s", want, message)
				}
			}
			for _, unwanted := range append([]string{"TLS 握手超时", "client-fingerprint", "可尝试在", "203.0.113.5"}, tc.unwanted...) {
				if strings.Contains(message, unwanted) {
					t.Fatalf("unexpected %q: %s", unwanted, message)
				}
			}
			if checks.Load() != 0 {
				t.Fatalf("REALITY failure must not run the connectivity check, got %d", checks.Load())
			}
			if reason := diagnosticProbeReason(err); reason != "reality_auth" {
				t.Fatalf("diagnostic reason = %q", reason)
			}
		})
	}
}

// When no service got an answer in its handshake, the step the core logged
// decides the report.
func TestExitProbeReportsTheStepTheCoreStoppedAt(t *testing.T) {
	for _, tc := range []struct {
		stage, cause string
		is           error
		reason       string
		wanted       []string
		unwanted     []string
	}{
		{managedproxy.DialStageBind, "address-unavailable", ErrProxyBindFailed, "proxy_bind",
			[]string{"经本机网卡连接代理节点失败", "没有离开本机", "TUN", "更换节点或 DNS 端点不会有帮助"}, []string{"TLS 握手", "client-fingerprint"}},
		{managedproxy.DialStageBind, "interface-missing", ErrProxyBindFailed, "proxy_bind",
			[]string{"网卡已不存在", "自动重新绑定"}, []string{"TLS 握手", "client-fingerprint"}},
		{managedproxy.DialStageResolve, "not-found", ErrProxyResolveFailed, "proxy_resolve",
			[]string{"解析代理节点地址失败", "所选代理节点的域名没有解析到地址", "节点 DNS"}, []string{"TLS", "client-fingerprint", "VPN"}},
		{managedproxy.DialStageResolve, "unavailable", ErrProxyResolveFailed, "proxy_resolve",
			[]string{"未收到", "DNS 应答", "不会改用系统 DNS", "VPN", "绑定物理网卡"}, []string{"TLS", "client-fingerprint"}},
		{managedproxy.DialStageConnect, "refused", ErrProxyConnectFailed, "proxy_connect",
			[]string{"连接代理节点失败", "所选代理节点拒绝了连接", "端口"}, []string{"TLS", "client-fingerprint"}},
		{managedproxy.DialStageConnect, "timeout", ErrProxyConnectFailed, "node.connect.timeout",
			[]string{"连接所选代理节点超时"}, []string{"TLS", "client-fingerprint"}},
		{managedproxy.DialStageConnect, "unreachable", ErrProxyConnectFailed, "proxy_connect",
			[]string{"没有到所选代理节点的路由"}, []string{"TLS", "client-fingerprint"}},
		{managedproxy.DialStageHandshake, "certificate", ErrProxyHandshakeFailed, "proxy_handshake",
			[]string{"与代理节点握手失败", "证书没有通过验证", "skip-cert-verify", "不是目标网站的 TLS 问题"}, []string{"client-fingerprint"}},
		{managedproxy.DialStageHandshake, "ech", ErrProxyHandshakeFailed, "proxy_handshake",
			[]string{"与代理节点握手失败", "ECH", "ech-opts", "不是目标网站的 TLS 问题"}, []string{"client-fingerprint"}},
		{managedproxy.DialStageHandshake, "rejected", ErrProxyHandshakeFailed, "proxy_handshake",
			[]string{"拒绝了认证", "密码、UUID"}, []string{"client-fingerprint", "TLS"}},
		{managedproxy.DialStageHandshake, "timeout", ErrProxyHandshakeFailed, "node.handshake.timeout",
			[]string{"没有等到应答", "UDP", "client-fingerprint: safari"}, []string{"分段传输"}},
		{managedproxy.DialStageHandshake, "session-closed", ErrProxyHandshakeFailed, "proxy_handshake",
			[]string{"创建代理会话时连接已关闭", "中转节点", "最终出口"}, []string{"密码", "UUID", "拒绝了认证"}},
		{managedproxy.DialStageHandshake, "closed", ErrProxyHandshakeFailed, "proxy_handshake",
			[]string{"在握手完成前关闭了连接"}, []string{"client-fingerprint"}},
	} {
		t.Run(tc.stage+"/"+tc.cause, func(t *testing.T) {
			store := useDiagnosticStore(t)
			services := stallingTLSServices(t, func() {
				_ = store.Record("warn", "proxy", dialFailureRecord(tc.stage, tc.cause, managedproxy.RouteHopSingle))
			})
			var checks atomic.Int32
			reachable := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				checks.Add(1)
				w.WriteHeader(http.StatusNoContent)
			}))
			defer reachable.Close()
			ctx := context.WithValue(context.Background(), selectedRouteProbe{}, true)
			ip, err := probeExitIPServices(ctx, &http.Client{Timeout: 150 * time.Millisecond}, services, time.Minute, reachable.URL)
			if ip != "" || !errors.Is(err, tc.is) || errors.Is(err, ErrTLSHandshakeFailed) || errors.Is(err, ErrExitProbeTimeout) || errors.Is(err, ErrRealityAuthFailed) {
				t.Fatalf("got ip=%q err=%v", ip, err)
			}
			code := "node." + tc.stage + "." + tc.cause
			if retry := ExitProbeTransient(err); retry != (tc.cause == "timeout") {
				t.Fatalf("%s: monitor timeout retry = %t", code, retry)
			}
			if usererror.Code(err) != code {
				t.Fatalf("code = %q, want %q", usererror.Code(err), code)
			}
			message := err.Error()
			for _, want := range append([]string{"外网保持关闭。（代码 " + code + "）", "备用检测服务"}, tc.wanted...) {
				if !strings.Contains(message, want) {
					t.Fatalf("missing %q: %s", want, message)
				}
			}
			for _, unwanted := range tc.unwanted {
				if strings.Contains(message, unwanted) {
					t.Fatalf("unexpected %q: %s", unwanted, message)
				}
			}
			if checks.Load() != 0 {
				t.Fatalf("a logged dial failure must not run the connectivity check, got %d", checks.Load())
			}
			if reason := diagnosticProbeReason(err); reason != tc.reason {
				t.Fatalf("diagnostic reason = %q", reason)
			}
		})
	}
}

func TestExitProbeDoesNotDeferAfterAConnectionClosedOrTheCoreLoggedARejection(t *testing.T) {
	for _, mixedLogs := range []bool{false, true} {
		name := "one probe closed"
		if mixedLogs {
			name = "one node rejection"
		}
		t.Run(name, func(t *testing.T) {
			store := useDiagnosticStore(t)
			var once sync.Once
			services := stallingTLSServices(t, func() {
				once.Do(func() {
					timeout := dialFailureRecord(managedproxy.DialStageHandshake, "timeout", "")
					_ = store.Record("warn", "proxy", timeout)
					if mixedLogs {
						_ = store.Record("warn", "proxy", dialFailureRecord(managedproxy.DialStageHandshake, "rejected", ""))
						_ = store.Record("warn", "proxy", timeout)
					}
				})
			})
			if !mixedLogs {
				closed, _ := closingServices(t)
				services = append(services, closed...)
			}
			_, err := probeExitIPServices(context.Background(), &http.Client{Timeout: 150 * time.Millisecond}, services, time.Minute, "")
			if usererror.Code(err) != "node.handshake.timeout" || ExitProbeTransient(err) {
				t.Fatalf("expected a node timeout diagnosis with immediate gate closure, got %v", err)
			}
		})
	}
}

// The core log is shared with other traffic. A service that got an answer, or
// failed on a certificate of its own, was carried by the node, whatever the
// core logged meanwhile.
func TestExitProbeKeepsAnAnswerDespiteALoggedDialFailure(t *testing.T) {
	store := useDiagnosticStore(t)
	logged := func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			_ = store.Record("warn", "proxy", dialFailureRecord(managedproxy.DialStageConnect, "refused", managedproxy.RouteHopSingle))
		}
	}
	plain := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	plain.Config.ConnState = logged
	plain.Start()
	defer plain.Close()
	untrusted := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	untrusted.Config.ConnState = logged
	untrusted.StartTLS()
	defer untrusted.Close()
	for _, tc := range []struct {
		name, endpoint string
		want           error
	}{
		{"plain HTTP answer", "https://" + strings.TrimPrefix(plain.URL, "http://"), http.ErrSchemeMismatch},
		{"certificate of its own", untrusted.URL, ErrTLSHandshakeFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			services := []exitProbeService{{id: "a", name: "主检测服务", endpoint: tc.endpoint}}
			ctx := context.WithValue(context.Background(), selectedRouteProbe{}, true)
			_, err := probeExitIPServices(ctx, &http.Client{Timeout: 2 * time.Second}, services, time.Minute, "")
			if !errors.Is(err, tc.want) || errors.Is(err, ErrProxyConnectFailed) || usererror.Code(err) != "" {
				t.Fatalf("got %v (code %q)", err, usererror.Code(err))
			}
		})
	}
}

// Retries and other traffic can log a different failure beside the one that
// keeps happening.
func TestExitProbeReportsTheMostFrequentDialFailure(t *testing.T) {
	store := useDiagnosticStore(t)
	var once sync.Once
	services := stallingTLSServices(t, func() {
		once.Do(func() {
			for _, record := range []string{
				dialFailureRecord(managedproxy.DialStageConnect, "timeout", managedproxy.RouteHopExit),
				dialFailureRecord(managedproxy.DialStageConnect, "refused", managedproxy.RouteHopRelay),
				dialFailureRecord(managedproxy.DialStageConnect, "refused", managedproxy.RouteHopRelay),
			} {
				_ = store.Record("warn", "proxy", record)
			}
		})
	})
	_, err := probeExitIPServices(context.WithValue(context.Background(), selectedRouteProbe{}, true), &http.Client{Timeout: 150 * time.Millisecond}, services, time.Minute, "")
	if !errors.Is(err, ErrProxyConnectFailed) || !strings.Contains(err.Error(), "代理链中的中转节点拒绝了连接") {
		t.Fatalf("got %v", err)
	}
}

func TestExitProbeIgnoresDialFailureBeforeTheProbe(t *testing.T) {
	store := useDiagnosticStore(t)
	_ = store.Record("warn", "proxy", "[ip] connect error: REALITY authentication failed")
	_ = store.Record("warn", "proxy", dialFailureRecord(managedproxy.DialStageHandshake, "reality", managedproxy.RouteHopRelay))
	_ = store.Record("warn", "exit-probe", dialFailureRecord(managedproxy.DialStageHandshake, "reality", ""))
	time.Sleep(20 * time.Millisecond)
	services := stallingTLSServices(t, func() {
		_ = store.Record("warn", "exit-probe", "error="+dialFailureRecord(managedproxy.DialStageHandshake, "reality", ""))
	})
	ip, err := probeExitIPServices(context.WithValue(context.Background(), selectedRouteProbe{}, true), &http.Client{Timeout: 150 * time.Millisecond}, services, time.Minute, "")
	if ip != "" || errors.Is(err, ErrRealityAuthFailed) || !errors.Is(err, ErrTLSHandshakeFailed) || !strings.Contains(err.Error(), "TLS 握手超时") || usererror.Code(err) != "" {
		t.Fatalf("an earlier or non-core record must not change the classification: ip=%q err=%v", ip, err)
	}
}

// closingServices accepts TCP and closes at once, as the core's local port
// does when the node behind it drops the stream.
func closingServices(t *testing.T) ([]exitProbeService, string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	address := ln.Addr().String()
	return []exitProbeService{{id: "a", name: "主检测服务", endpoint: "https://" + address}}, "http://" + address
}

// The core logs every node it cannot reach. With nothing logged and nothing
// carried, not even to the plain connectivity address, the node itself is the
// one that dropped the stream.
func TestExitProbeReadsACoreSilentAboutAClosedStream(t *testing.T) {
	services, reachability := closingServices(t)
	_, err := probeExitIPServices(context.Background(), &http.Client{Timeout: 2 * time.Second}, services, time.Minute, reachability)
	if !errors.Is(err, ErrProxyConnectFailed) || usererror.Code(err) != "" || !strings.Contains(err.Error(), "代理节点无法连通") {
		t.Fatalf("without the core's log the probe must not read its silence: %v", err)
	}
	useDiagnosticStore(t)
	_, err = probeExitIPServices(context.Background(), &http.Client{Timeout: 2 * time.Second}, services, time.Minute, reachability)
	if !errors.Is(err, ErrProxyConnectFailed) || usererror.Code(err) != "node.forward.closed" {
		t.Fatalf("got %v", err)
	}
	// A REALITY node without a matching uTLS fingerprint is accepted and then
	// carries nothing, with nothing in the core's log either (#1260).
	for _, want := range []string{"经代理节点转发请求失败", "没有记录到连接节点失败", "密码、UUID", "REALITY 节点缺少 client-fingerprint", "public-key、short-id", "公网 IPv4", "外网保持关闭。（代码 node.forward.closed）"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("missing %q: %v", want, err)
		}
	}
	if strings.Contains(err.Error(), "分段传输") || strings.Contains(err.Error(), "client-fingerprint: safari") {
		t.Fatalf("advice for another failure: %v", err)
	}
}

// The core connects to an address only after the node's name resolved, so a
// domain server that times out or has no route was resolved to an address
// this machine cannot reach (#1220).
func TestExitProbeSaysAResolvedNodeAddressIsUnreachable(t *testing.T) {
	const resolved = "节点域名已解析成功，但解析到的地址经本机网卡不可达"
	for _, tc := range []struct {
		name    string
		records []string
		want    bool
	}{
		{"domain timed out", []string{dialFailureRecord(managedproxy.DialStageConnect, "timeout", managedproxy.RouteHopSingle) + " server=domain"}, true},
		{"domain unreachable", []string{dialFailureRecord(managedproxy.DialStageConnect, "unreachable", managedproxy.RouteHopSingle) + " server=domain"}, true},
		{"domain refused", []string{dialFailureRecord(managedproxy.DialStageConnect, "refused", managedproxy.RouteHopSingle) + " server=domain"}, false},
		{"address timed out", []string{dialFailureRecord(managedproxy.DialStageConnect, "timeout", managedproxy.RouteHopSingle)}, false},
		{"domain and address timed out", []string{
			dialFailureRecord(managedproxy.DialStageConnect, "timeout", "") + " server=domain",
			dialFailureRecord(managedproxy.DialStageConnect, "timeout", ""),
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := useDiagnosticStore(t)
			var once sync.Once
			services := stallingTLSServices(t, func() {
				once.Do(func() {
					for _, record := range tc.records {
						_ = store.Record("warn", "proxy", record)
					}
				})
			})
			_, err := probeExitIPServices(context.WithValue(context.Background(), selectedRouteProbe{}, true), &http.Client{Timeout: 150 * time.Millisecond}, services, time.Minute, "")
			if !errors.Is(err, ErrProxyConnectFailed) {
				t.Fatalf("got %v", err)
			}
			if got := strings.Contains(err.Error(), resolved) && strings.Contains(err.Error(), "节点域名解析"); got != tc.want {
				t.Fatalf("resolved-address advice = %t, want %t: %v", got, tc.want, err)
			}
		})
	}
}

func TestSSHHostKeyMismatchSurvivesFallbackAndRedaction(t *testing.T) {
	store := useDiagnosticStore(t)
	stream := managedproxy.CoreLogStream(store, t.TempDir(), "warn")
	const dial = "[TCP] dial CAGE --> site.example:443 error: ssh.example:22 connect error: "
	const key = "AAAAbcd/ECH+XXX/EOF+1234"
	for _, cause := range []string{"connection refused", "ssh: handshake failed: host key mismatch, server send: ssh-ed25519 " + key} {
		if _, err := stream.Write([]byte(dial + cause + "\n")); err != nil {
			t.Fatal(err)
		}
	}
	if err := stream.Close(); err != nil {
		t.Fatal(err)
	}
	since := time.Now().Add(-time.Minute)
	f, onlyTimeouts := coreDialFailure(since)
	if f == nil || onlyTimeouts {
		t.Fatalf("missing SSH diagnosis: %v", f)
	}
	err := dialFailureError(f, nil, "", onlyTimeouts)
	if usererror.Code(err) != "node.handshake.host-key" || !errors.Is(err, ErrProxyHandshakeFailed) || ExitProbeTransient(err) || !strings.Contains(err.Error(), "host-key-algorithms") {
		t.Fatalf("unexpected SSH diagnosis: %v", err)
	}
	events, err := store.EventsSince(since, "proxy")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range events {
		if strings.Contains(e.Message, key) {
			t.Fatal("server key appeared in diagnostics")
		}
	}
}

func TestResetAfterResolvingSingleNodeDoesNotBlameDNS(t *testing.T) {
	for _, tc := range []struct {
		domain   bool
		hop      string
		resolved bool
	}{
		{true, managedproxy.RouteHopSingle, true},
		{false, managedproxy.RouteHopSingle, false},
		{true, "", false},
		{true, managedproxy.RouteHopExit, false},
	} {
		failure := &managedproxy.DialFailure{Stage: managedproxy.DialStageConnect, Cause: "reset", DomainServer: tc.domain, Hop: tc.hop}
		err := dialFailureError(failure, nil, "外网保持关闭。", false)
		if !errors.Is(err, ErrProxyConnectFailed) || usererror.Code(err) != "node.connect.reset" ||
			strings.Contains(err.Error(), "节点域名已解析成功") != tc.resolved || strings.Contains(err.Error(), "不可达") ||
			!strings.Contains(err.Error(), "连接被重置") || !strings.Contains(err.Error(), "外网保持关闭") {
			t.Errorf("%+v: %v", tc, err)
		}
	}
}

// #1576: a second attempt reached the exit and received a redirect.
func TestExitRedirectExplainsSameHopTimeout(t *testing.T) {
	store := useDiagnosticStore(t)
	profile := t.TempDir()
	const chain = `proxies:
  - {name: relay, server: relay.example, port: 1080}
  - {name: exit, server: exit.example, port: 443, dialer-proxy: relay}
proxy-groups: [{name: CAGE, proxies: [exit]}]`
	if err := managedproxy.Write(filepath.Join(managedproxy.Dir(profile), "config.yaml"), []byte(chain)); err != nil {
		t.Fatal(err)
	}
	stream := managedproxy.CoreLogStream(store, profile, "warn")
	const dial = "[TCP] dial CAGE --> site.example:443 error: exit.example:443 connect error: "
	for _, cause := range []string{"context deadline exceeded", "unexpected status: 302 Moved temporarily"} {
		if _, err := stream.Write([]byte(dial + cause + "\n")); err != nil {
			t.Fatal(err)
		}
	}
	if err := stream.Close(); err != nil {
		t.Fatal(err)
	}
	f, onlyTimeouts := coreDialFailure(time.Now().Add(-time.Minute))
	if f == nil || onlyTimeouts {
		t.Fatalf("redirect mistaken for a timeout: %+v", f)
	}
	err := dialFailureError(f, nil, "外网保持关闭。", onlyTimeouts)
	message := diagnostics.Redact(err.Error())
	if !strings.Contains(message, "最终出口节点") || !strings.Contains(message, "HTTP 302") ||
		!strings.Contains(message, "node.handshake.http-302") || strings.Contains(message, "exit.example") || ExitProbeTransient(err) {
		t.Fatal(message)
	}
}
