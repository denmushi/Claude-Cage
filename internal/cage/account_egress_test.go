package cage

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/exitpolicy"
	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
	"github.com/miekg/dns"
)

func TestAccountRouteRequiresBothGateAndNodeEvidence(t *testing.T) {
	g := fixtureGate(t)
	verified := 0
	accepted := true
	h := nodeHandler{parent: g, life: t.Context(), fingerprint: g.Status().Configuration, verify: func(context.Context) error {
		verified++
		if !accepted {
			return errors.New("exit changed")
		}
		return nil
	}}
	reject := func() {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/dns", nil))
		if w.Code != http.StatusForbidden {
			t.Fatalf("closed gate served request: %d", w.Code)
		}
	}
	reject()
	if verified != 0 {
		t.Fatal("closed gate sent probes")
	}
	ready := func(expected int) {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodHead, "/ready", nil))
		if w.Code != expected {
			t.Fatalf("account node readiness is %d, want %d", w.Code, expected)
		}
	}
	ready(http.StatusForbidden)
	fixtureGrant(t, g)
	ready(http.StatusNoContent)
	permit, err := h.check(t.Context(), g.Status().Epoch, false)
	if err != nil {
		t.Fatal(err)
	}
	accepted = false
	h.checked = time.Now().Add(-time.Minute)
	ready(http.StatusForbidden)
	reject()
	select {
	case <-permit.Done():
	default:
		t.Fatal("active connections retained node permission")
	}
	g.Close("offline")
	accepted = true
	h.checked = time.Time{}
	reject()
	if verified != 2 {
		t.Fatal("unexpected verification count", verified)
	}
}

func TestNodeProbeDoesNotInheritRequestCancellation(t *testing.T) {
	g := fixtureGate(t)
	fixtureGrant(t, g)
	observed := make(chan context.Context, 1)
	release := make(chan struct{})
	h := nodeHandler{parent: g, life: t.Context(), fingerprint: g.Status().Configuration,
		verify: func(ctx context.Context) error {
			observed <- ctx
			<-release
			return ctx.Err()
		}}
	first, cancel := context.WithCancel(context.Background())
	type result struct {
		permit context.Context
		err    error
	}
	done := make(chan result, 1)
	go func() {
		permit, err := h.check(first, g.Status().Epoch, false)
		done <- result{permit, err}
	}()
	probe := <-observed
	cancel()
	if probe.Err() != nil {
		t.Fatal("node probe inherited the first request's cancellation")
	}
	close(release)
	got := <-done
	if got.err != nil || got.permit == nil || got.permit.Err() != nil {
		t.Fatal("cancelled request revoked the account-wide permit", got.err)
	}
	second, err := h.check(context.Background(), g.Status().Epoch, false)
	if err != nil || second.Err() != nil {
		t.Fatal("account permit unusable after first request was cancelled", err)
	}
}

func TestLocationLookupOptionsFollowWorkbenchPreference(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	if LocationLookupOptions(configPath).IPInfoFallback {
		t.Fatal("missing preferences must keep the ipinfo.io fallback off")
	}
	for _, tc := range []struct {
		body string
		want bool
	}{
		{`{"reuse_claude_login":true}`, false},
		{`{"location_ipinfo_fallback":false}`, false},
		{`not json`, false},
		{`{"location_ipinfo_fallback":true}`, true},
	} {
		if err := os.WriteFile(filepath.Join(dir, "workbench.json"), []byte(tc.body), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := LocationLookupOptions(configPath).IPInfoFallback; got != tc.want {
			t.Fatalf("%s: IPInfoFallback = %v, want %v", tc.body, got, tc.want)
		}
	}
}

func TestSaveAndLoadNodeLocation(t *testing.T) {
	profile := t.TempDir()
	nodeID := strings.Repeat("a", 24)
	if _, ok := LoadNodeLocation(profile, nodeID); ok {
		t.Fatal("missing node location reported ok")
	}
	if _, ok := LoadNodeLocation(profile, "not-a-valid-node-id"); ok {
		t.Fatal("invalid node id reported ok")
	}
	policyFile := filepath.Join(managedproxy.Dir(profile), "account-policy", nodeID+".json")
	saveNodeLocation(policyFile, exitpolicy.Location{CountryCode: "jp", Timezone: "Asia/Tokyo"})
	got, ok := LoadNodeLocation(profile, nodeID)
	if !ok || got.CountryCode != "JP" || got.Timezone != "Asia/Tokyo" {
		t.Fatalf("LoadNodeLocation = (%+v, %v), want ({JP Asia/Tokyo}, true)", got, ok)
	}
}

func TestAccountDNSPreservesTCPRetryForLargeAnswers(t *testing.T) {
	doh := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wire, _ := io.ReadAll(r.Body)
		q := new(dns.Msg)
		if err := q.Unpack(wire); err != nil {
			t.Error(err)
			return
		}
		reply := new(dns.Msg).SetReply(q)
		reply.Compress = true
		for i := 1; i <= 40; i++ {
			reply.Answer = append(reply.Answer, &dns.A{Hdr: dns.RR_Header{Name: q.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET}, A: net.IPv4(192, 0, 2, byte(i))})
		}
		wire, _ = reply.Pack()
		w.Write(wire)
	}))
	defer doh.Close()
	g := fixtureGate(t)
	fixtureGrant(t, g)
	h := nodeHandler{parent: g, life: t.Context(), fingerprint: g.Status().Configuration, verify: func(context.Context) error { return nil },
		raw: &Egress{client: doh.Client(), dnsURLs: []string{doh.URL}}}
	q := new(dns.Msg).SetQuestion("login.example.", dns.TypeA)
	q.SetEdns0(512, false)
	wire, _ := q.Pack()
	for _, path := range []string{"/dns?udp=1", "/dns"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, bytes.NewReader(wire)))
		reply := new(dns.Msg)
		if err := reply.Unpack(w.Body.Bytes()); err != nil || reply.Id != q.Id {
			t.Fatalf("%s returned HTTP %d, DNS error %v", path, w.Code, err)
		}
		if path == "/dns?udp=1" {
			if w.Body.Len() > 512 || !reply.Truncated || len(reply.Answer) != 0 {
				t.Fatalf("UDP reply %d bytes, TC=%v, %d records", w.Body.Len(), reply.Truncated, len(reply.Answer))
			}
		} else if reply.Truncated || len(reply.Answer) != 40 {
			t.Fatalf("legacy/TCP reply lost records: %d", len(reply.Answer))
		}
	}
}
