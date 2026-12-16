package cage

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
	"github.com/Lee-xeo/Claude-Cage/internal/usererror"
)

// The live monitor keeps its lease only when ExitProbeTransient accepts the
// probe's error, and closes the gate at once otherwise. Feed it the errors the
// probe really returns, through the same classification the monitor meets:
// diagnostics store attached, core dial log read, reachability followed up.
// A new return branch in probeExitIPServices that drops or wrongly gains the
// timeout marker breaks this test instead of the monitor.
func TestExitProbeErrorsMeetTheMonitorRetryContract(t *testing.T) {
	stalledReachability := func(t *testing.T) string {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		t.Cleanup(func() { close(done); ln.Close() })
		go func() {
			for {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				go func() { <-done; conn.Close() }()
			}
		}()
		return "http://" + ln.Addr().String()
	}
	logging := func(records ...string) func(*testing.T, *diagnostics.Store) ([]exitProbeService, string) {
		return func(t *testing.T, store *diagnostics.Store) ([]exitProbeService, string) {
			services := stallingTLSServices(t, func() {
				for _, record := range records {
					_ = store.Record("warn", "proxy", record)
				}
			})
			return services, stalledReachability(t)
		}
	}
	for _, tc := range []struct {
		name     string
		services func(*testing.T, *diagnostics.Store) ([]exitProbeService, string)
		code     string
		retry    bool
	}{
		{name: "every request timed out", services: logging(), retry: true},
		{name: "core logged handshake timeouts", services: logging(dialFailureRecord(managedproxy.DialStageHandshake, "timeout", managedproxy.RouteHopSingle)), code: "node.handshake.timeout", retry: true},
		{name: "core logged connect timeouts", services: logging(dialFailureRecord(managedproxy.DialStageConnect, "timeout", managedproxy.RouteHopSingle)), code: "node.connect.timeout", retry: true},
		{name: "node rejected authentication", services: logging(dialFailureRecord(managedproxy.DialStageHandshake, "rejected", managedproxy.RouteHopSingle)), code: "node.handshake.rejected"},
		{name: "REALITY authentication failed", services: logging(dialFailureRecord(managedproxy.DialStageHandshake, "reality", managedproxy.RouteHopSingle)), code: "node.handshake.reality"},
		{name: "a rejection among timeouts", services: logging(
			dialFailureRecord(managedproxy.DialStageHandshake, "timeout", ""),
			dialFailureRecord(managedproxy.DialStageHandshake, "rejected", ""),
			dialFailureRecord(managedproxy.DialStageHandshake, "timeout", ""),
		), code: "node.handshake.timeout"},
		{name: "target certificate refused", services: func(t *testing.T, _ *diagnostics.Store) ([]exitProbeService, string) {
			untrusted := httptest.NewTLSServer(http.NotFoundHandler())
			t.Cleanup(untrusted.Close)
			reachable := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
			t.Cleanup(reachable.Close)
			return []exitProbeService{{id: "a", name: "主检测服务", endpoint: untrusted.URL}}, reachable.URL
		}},
		{name: "node closed the stream", services: func(t *testing.T, _ *diagnostics.Store) ([]exitProbeService, string) {
			return closingServices(t)
		}, code: "node.forward.closed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := useDiagnosticStore(t)
			services, reachability := tc.services(t, store)
			ctx := context.WithValue(context.Background(), selectedRouteProbe{}, true)
			ip, err := probeExitIPServices(ctx, &http.Client{Timeout: 150 * time.Millisecond}, services, time.Minute, reachability)
			if ip != "" || err == nil || usererror.Code(err) != tc.code {
				t.Fatalf("ip=%q code=%q err=%v, want code %q", ip, usererror.Code(err), err, tc.code)
			}
			if got := ExitProbeTransient(err); got != tc.retry {
				t.Fatalf("monitor retry within the lease = %t, want %t: %v", got, tc.retry, err)
			}
		})
	}
}
