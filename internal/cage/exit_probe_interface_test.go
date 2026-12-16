package cage

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const coreInterfaceRefusal = "[ip] connect error: dial tcp [ip]: connectex: The requested address is not valid in its context."

// closingTLSListener accepts TCP and closes at once, as the core does after
// Windows refuses its dial to the node; clients see an EOF in the handshake.
// onAccept runs for every connection, standing in for the core's log line.
func closingTLSListener(t *testing.T, onAccept func()) string {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			onAccept()
			_ = conn.Close()
		}
	}()
	return ln.Addr().String()
}

func TestExitProbeReportsCoreInterfaceDialRefusal(t *testing.T) {
	store := useDiagnosticStore(t)
	addr := closingTLSListener(t, func() { _ = store.Record("warn", "proxy", coreInterfaceRefusal) })
	services := []exitProbeService{{id: "a", name: "主检测服务", endpoint: "https://" + addr}, {id: "b", name: "备用检测服务", endpoint: "https://" + addr}}
	var checks atomic.Int32
	reachable := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		checks.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer reachable.Close()
	ip, err := probeExitIPServices(context.Background(), &http.Client{Timeout: 2 * time.Second}, services, time.Minute, reachable.URL)
	if ip != "" || !errors.Is(err, ErrInterfaceDialRefused) || errors.Is(err, ErrTLSHandshakeFailed) || errors.Is(err, ErrProxyConnectFailed) {
		t.Fatalf("expected ErrInterfaceDialRefused only, got ip=%q err=%v", ip, err)
	}
	message := err.Error()
	for _, want := range []string{"本机网卡连接代理节点失败", "Winsock 错误 10049", "0.0.0.0", "加密 DNS 端点", "不会有帮助", "重启 Cage 核心", "外网保持关闭", "备用检测服务"} {
		if !strings.Contains(message, want) {
			t.Fatalf("missing %q: %s", want, message)
		}
	}
	for _, unwanted := range []string{"TLS 握手失败", "可尝试在", "代理节点无法连通"} {
		if strings.Contains(message, unwanted) {
			t.Fatalf("unexpected %q: %s", unwanted, message)
		}
	}
	if checks.Load() != 0 {
		t.Fatalf("a refused dial must not run the connectivity check, got %d", checks.Load())
	}
	if reason := diagnosticProbeReason(err); reason != "interface_dial" {
		t.Fatalf("diagnostic reason = %q", reason)
	}
}

func TestExitProbeIgnoresInterfaceRefusalOutsideTheProbe(t *testing.T) {
	store := useDiagnosticStore(t)
	_ = store.Record("warn", "proxy", coreInterfaceRefusal)
	time.Sleep(20 * time.Millisecond)
	addr := closingTLSListener(t, func() {
		_ = store.Record("warn", "exit-probe", "error="+coreInterfaceRefusal)
	})
	services := []exitProbeService{{id: "a", name: "主检测服务", endpoint: "https://" + addr}}
	ip, err := probeExitIPServices(context.Background(), &http.Client{Timeout: 2 * time.Second}, services, time.Minute, "")
	if ip != "" || errors.Is(err, ErrInterfaceDialRefused) || !errors.Is(err, ErrTLSHandshakeFailed) {
		t.Fatalf("an earlier or non-core refusal must not change the classification: ip=%q err=%v", ip, err)
	}
}

func TestCheckDNSEndpointsNamesCoreInterfaceDialRefusal(t *testing.T) {
	for _, tc := range []struct {
		name   string
		during bool
		want   string
	}{
		{"refused during the check", true, "interface"},
		{"refused before the check", false, "tls"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := useDiagnosticStore(t)
			if !tc.during {
				_ = store.Record("warn", "proxy", coreInterfaceRefusal)
				time.Sleep(20 * time.Millisecond)
			}
			addr := closingTLSListener(t, func() {
				if tc.during {
					_ = store.Record("warn", "proxy", coreInterfaceRefusal)
				}
			})
			p, _ := testProxy(t)
			cfg := DefaultConfig()
			cfg.ProxyURL = p.URL
			cfg.DNSURL = "https://" + addr + "/dns-query"
			cfg.DNS = NewDNSOptions([]string{"https://" + addr + "/backup/dns-query"}, nil, false)
			e, err := NewEgress(cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer e.client.CloseIdleConnections()
			res, err := e.CheckDNSEndpoints(t.Context(), cfg, DefaultDNSCheckTarget)
			if err != nil {
				t.Fatal(err)
			}
			if res.OK || len(res.Endpoints) != 2 {
				t.Fatalf("expected two failed endpoints, got %+v", res)
			}
			for i, endpoint := range res.Endpoints {
				if endpoint.Status != DNSCheckConnection || endpoint.Detail != tc.want {
					t.Fatalf("endpoint[%d]: status=%q detail=%q, want connection/%s", i, endpoint.Status, endpoint.Detail, tc.want)
				}
			}
		})
	}
}

// A refused dial ends at once. Requests that all time out or get an HTTP
// answer were not refused, so a refusal the core logs for other traffic in
// the same window must not relabel them.
func TestExitProbeKeepsTimeoutsAndAnswersDespiteACoreRefusal(t *testing.T) {
	store := useDiagnosticStore(t)
	refuse := func() { _ = store.Record("warn", "proxy", coreInterfaceRefusal) }
	stalled, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer stalled.Close()
	release := make(chan struct{})
	defer close(release)
	go func() {
		for {
			conn, err := stalled.Accept()
			if err != nil {
				return
			}
			refuse()
			go func() {
				defer conn.Close()
				<-release
			}()
		}
	}()
	plain := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	plain.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			refuse()
		}
	}
	plain.Start()
	defer plain.Close()
	for _, tc := range []struct {
		name     string
		endpoint string
		timeout  time.Duration
		want     error
	}{
		{"timed out", "https://" + stalled.Addr().String(), 150 * time.Millisecond, ErrExitProbeTimeout},
		{"plain HTTP answer", "https://" + strings.TrimPrefix(plain.URL, "http://"), 2 * time.Second, http.ErrSchemeMismatch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			services := []exitProbeService{{id: "a", name: "主检测服务", endpoint: tc.endpoint}}
			ip, err := probeExitIPServices(context.Background(), &http.Client{Timeout: tc.timeout}, services, time.Minute, "")
			if ip != "" || errors.Is(err, ErrInterfaceDialRefused) || !errors.Is(err, tc.want) {
				t.Fatalf("expected %v without ErrInterfaceDialRefused, got ip=%q err=%v", tc.want, ip, err)
			}
		})
	}
}

func TestExitProbePreservesHTTPResponseDespiteConcurrentCoreRefusal(t *testing.T) {
	store := useDiagnosticStore(t)
	service := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = store.Record("warn", "proxy", coreInterfaceRefusal)
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer service.Close()
	services := []exitProbeService{{id: "limited", name: "主检测服务", endpoint: service.URL}}
	_, err := probeExitIPServices(t.Context(), service.Client(), services, time.Minute, "")
	if err == nil || errors.Is(err, ErrInterfaceDialRefused) || !strings.Contains(err.Error(), "HTTP 429") {
		t.Fatalf("expected the received HTTP response, got %v", err)
	}
}

func TestDNSCheckKeepsCertificateFailureDespiteConcurrentCoreRefusal(t *testing.T) {
	store := useDiagnosticStore(t)
	service := httptest.NewUnstartedServer(http.NotFoundHandler())
	service.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			_ = store.Record("warn", "proxy", coreInterfaceRefusal)
		}
	}
	service.StartTLS()
	defer service.Close()
	proxy, _ := testProxy(t)
	cfg := DefaultConfig()
	cfg.ProxyURL = proxy.URL
	// The default client cannot verify this endpoint's test certificate.
	cfg.DNSURL = service.URL + "/dns-query"
	cfg.DNS = NewDNSOptions(nil, nil, false)
	egress, err := NewEgress(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer egress.client.CloseIdleConnections()
	result, err := egress.CheckDNSEndpoints(t.Context(), cfg, DefaultDNSCheckTarget)
	if err != nil || len(result.Endpoints) != 1 || result.Endpoints[0].Detail != "tls" {
		t.Fatalf("expected the endpoint's TLS failure, got %+v, %v", result, err)
	}
}
