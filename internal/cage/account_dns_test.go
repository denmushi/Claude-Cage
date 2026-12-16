package cage

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/exitpolicy"
	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
	"github.com/miekg/dns"
)

// #1581: exercise the listener's real DoH transport through an actual CONNECT
// proxy. Two lookups should share a tunnel, but neither gate nor node revocation
// may leave it usable. The resolver still sees each individual query.
func TestAccountDNSReusesOnlyAuthorizedTunnel(t *testing.T) {
	t.Run("HTTP1", func(t *testing.T) { testAccountDNS(t, false) })
	t.Run("HTTP2", func(t *testing.T) { testAccountDNS(t, true) })
}

func testAccountDNS(t *testing.T, http2 bool) {
	started := make(chan struct{})
	release := make(chan struct{})
	doh := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if (r.ProtoMajor == 2) != http2 {
			t.Error("unexpected HTTP protocol", r.Proto)
		}
		wire, _ := io.ReadAll(r.Body)
		q := new(dns.Msg)
		if q.Unpack(wire) != nil || q.Id != 0 {
			t.Error("invalid DoH wire request")
			return
		}
		if q.Question[0].Name == "active.example." {
			close(started)
			select {
			case <-r.Context().Done():
			case <-release:
			}
		}
		answer, _ := new(dns.Msg).SetReply(q).Pack()
		_, _ = w.Write(answer)
	}))
	doh.EnableHTTP2 = http2
	doh.StartTLS()
	defer doh.Close()
	defer close(release)
	proxy, tunnels := testProxy(t)
	profile := t.TempDir()
	store, err := managedproxy.Load(profile)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Import("remote", "", []byte("proxies: [{name: remote, type: socks5, server: remote.example, port: 1080}]"), "remote", 0, ""); err != nil {
		t.Fatal(err)
	}
	store.Selected = store.Sources[0].Nodes[0].ID
	store.Revision = "current"
	if err := store.Save(profile); err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig()
	cfg.ProxyURL, cfg.ProxyRevision, cfg.DNSURL = store.Endpoint(), store.Revision, doh.URL
	path := filepath.Join(profile, "config.json")
	data, _ := json.Marshal(cfg)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err = Load(path)
	if err != nil {
		t.Fatal(err)
	}
	g, err := NewEgressGate(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close("test complete")
	fixtureGrant(t, g)
	base, err := gateSocketBase(profile)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(base, "n")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	var deny bool
	listeners := nodeListeners{dir: dir, configPath: path, gate: g, verify: func(context.Context, *Egress, Config, string, exitpolicy.LookupOptions) error {
		if deny {
			return ErrGateClosed
		}
		return nil
	}}
	defer listeners.close()
	if err := listeners.prepare(store.Selected); err != nil {
		t.Fatal(err)
	}
	route := listeners.routes[store.Selected].server.Handler.(*nodeHandler)
	route.raw.upstream, _ = url.Parse(proxy.URL)
	route.raw.client.Transport.(*http.Transport).TLSClientConfig = &tls.Config{RootCAs: doh.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs}
	lookup := func(name string, expected int) {
		t.Helper()
		q := new(dns.Msg).SetQuestion(name, dns.TypeA)
		wire, _ := q.Pack()
		w := httptest.NewRecorder()
		route.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/dns", bytes.NewReader(wire)))
		if w.Code != expected {
			t.Fatalf("lookup HTTP %d, want %d", w.Code, expected)
		}
		if expected == 200 {
			var reply dns.Msg
			if reply.Unpack(w.Body.Bytes()) != nil || reply.Id != q.Id || len(reply.Question) != 1 || reply.Question[0] != q.Question[0] {
				t.Fatal("mismatched DNS answer")
			}
		}
	}
	lookup("first.example.", 200)
	lookup("second.example.", 200)
	if got := tunnels.Load(); got != 1 {
		t.Fatalf("two authorized lookups opened %d proxy tunnels, want one", got)
	}
	if g.Status().Connections != 1 {
		t.Fatal("the parent gate does not own the live DNS connection")
	}
	g.Close("pause")
	lookup("closed.example.", 403)
	fixtureGrant(t, g)
	lookup("reopen.example.", 200)
	if tunnels.Load() != 2 {
		t.Fatal("DNS reused a tunnel across gate revocation")
	}
	// Force a failed probe while a DNS request is in flight on the reused connection.
	active := make(chan int, 1)
	go func() {
		wire, _ := new(dns.Msg).SetQuestion("active.example.", dns.TypeA).Pack()
		w := httptest.NewRecorder()
		route.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/dns", bytes.NewReader(wire)))
		active <- w.Code
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("query did not reach resolver")
	}
	deny = true
	route.mu.Lock()
	route.checked = time.Now().Add(-time.Minute)
	route.mu.Unlock()
	// Explicit readiness waits for the decision. A data request alone now
	// starts a background refresh while the last success is still valid.
	if got := accountReady(route); got != http.StatusForbidden {
		t.Fatalf("failed node verification returned HTTP %d", got)
	}
	lookup("denied.example.", 403)
	select {
	case code := <-active:
		if code != http.StatusBadGateway {
			t.Fatal("revoked query returned", code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("revocation left the DNS request running")
	}
	deadline := time.Now().Add(2 * time.Second)
	for g.Status().Connections != 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if g.Status().Connections != 0 || tunnels.Load() != 2 {
		t.Fatal("node revocation left a DNS tunnel or sent another request")
	}
}
