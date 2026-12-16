package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
	"go.yaml.in/yaml/v3"
)

func TestLocalProfilesAllocateIndependentProxyPorts(t *testing.T) {
	oldValidate, oldStart, oldStop := validateProxyCore, startProxyCore, stopProxyCore
	t.Cleanup(func() { validateProxyCore, startProxyCore, stopProxyCore = oldValidate, oldStart, oldStop })
	validateProxyCore = func(context.Context, string, managedproxy.Store) error { return nil }
	listeners := make(map[string]net.Listener)
	stopProxyCore = func(profile string) error {
		if listener := listeners[profile]; listener != nil {
			delete(listeners, profile)
			return listener.Close()
		}
		return nil
	}
	startProxyCore = func(_ context.Context, profile string, store managedproxy.Store) error {
		listener, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", store.Port))
		if err == nil {
			listeners[profile] = listener
			t.Cleanup(func() { _ = listener.Close() })
		}
		return err
	}
	var applied []managedproxy.Store
	profiles := []*Server{testServer(t), testServer(t)}
	for _, s := range profiles {
		p, err := managedproxy.Load(s.profile)
		if err != nil {
			t.Fatal(err)
		}
		p.Revision = ""
		if err = p.Save(s.profile); err != nil {
			t.Fatal(err)
		}
		if err = s.changeProxy("select", proxyInput{NodeID: p.Selected}, nil); err != nil {
			t.Fatal(err)
		}
		cfg, err := loadConfig(s.configPath)
		if err != nil {
			t.Fatal(err)
		}
		p, err = managedproxy.Applied(s.profile, cfg.ProxyURL, cfg.ProxyRevision)
		if err != nil || !p.AutoPort || p.Port != listeners[s.profile].Addr().(*net.TCPAddr).Port {
			t.Fatalf("the applied route did not describe its running proxy: %+v, %v", p.Port, err)
		}
		applied = append(applied, p)
	}
	if applied[0].Port == applied[1].Port {
		t.Fatal("profiles shared a proxy port")
	}
	s := profiles[0]
	// Reapplying an owned endpoint must retain its port even when the core's
	// readiness check fails. Ordinary application stops that core before rebinding.
	if err := s.changeProxy("restart", proxyInput{}, nil); err != nil {
		t.Fatal(err)
	}
	if port := listeners[s.profile].Addr().(*net.TCPAddr).Port; port != applied[0].Port {
		t.Fatalf("restarting our own proxy moved its port from %d to %d", applied[0].Port, port)
	}
	// A stopped profile can also lose its port to an unrelated listener.
	if err := stopProxyCore(s.profile); err != nil {
		t.Fatal(err)
	}
	occupied, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", applied[0].Port))
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	if err = s.changeProxy("restart", proxyInput{}, nil); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig(s.configPath)
	if err != nil {
		t.Fatal(err)
	}
	p, err := managedproxy.Applied(s.profile, cfg.ProxyURL, cfg.ProxyRevision)
	if err != nil || p.Port == applied[0].Port || p.Selected != applied[0].Selected || !p.AutoPort {
		t.Fatalf("the route could not recover its occupied automatic port: %d, %v", p.Port, err)
	}
}

func TestProxyRouteAPIIsAtomicAndSurvivesRefresh(t *testing.T) {
	s := testServer(t)
	p, _ := managedproxy.Load(s.profile)
	entry := p.Selected
	if err := p.Import("home", "https://example.com/home?token=private-token", []byte(`proxies: [{name: home, type: http, server: 192.0.2.1, port: 1080, password: private-password}]`), "home", 0, ""); err != nil {
		t.Fatal(err)
	}
	exit := p.Sources[1].Nodes[0].ID
	if err := p.Save(s.profile); err != nil {
		t.Fatal(err)
	}
	oldValidate, oldStart, oldFetch := validateProxyCore, startProxyCore, fetchProxySource
	t.Cleanup(func() { validateProxyCore, startProxyCore, fetchProxySource = oldValidate, oldStart, oldFetch })
	validateProxyCore = func(_ context.Context, profile string, p managedproxy.Store) error {
		_, err := p.Runtime(profile)
		return err
	}
	failStart := false
	startProxyCore = func(context.Context, string, managedproxy.Store) error {
		if failStart {
			return errors.New("test core startup failed")
		}
		return nil
	}
	body, _ := json.Marshal(proxyInput{NodeIDs: []string{entry, exit}})
	if w := request(s, "POST", "/api/proxy/route", s.origin, string(body), false); w.Code != http.StatusUnauthorized {
		t.Fatal("unauthenticated chain accepted", w.Code)
	}
	if w := request(s, "POST", "/api/proxy/route", s.origin, string(body), true); w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		s.mu.Lock()
		job := s.jobs.snapshot()
		s.mu.Unlock()
		if !job.Running {
			if job.Error != "" {
				t.Fatal(job.Error)
			}
			if !strings.Contains(job.Message, "启动 Cage 环境后完成联网检查") || !job.SettingsSaved {
				t.Fatalf("an applied chain without a running VM must report the pending check: %+v", job)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("chain apply did not finish")
		}
		time.Sleep(10 * time.Millisecond)
	}
	applied, _ := managedproxy.Load(s.profile)
	if !reflect.DeepEqual(applied.Chain, []string{entry, exit}) || applied.Selected != exit || applied.Revision == p.Revision {
		t.Fatal("chain not applied atomically", applied.Chain)
	}
	w := request(s, "GET", "/api/proxy", s.origin, "", true)
	var view struct {
		Route []string `json:"route"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil || !reflect.DeepEqual(view.Route, applied.Chain) {
		t.Fatal("chain status missing", err, w.Body.String())
	}
	for _, secret := range []string{"private-token", "private-password", p.Auth} {
		if strings.Contains(w.Body.String(), secret) {
			t.Fatal("chain status leaked credentials")
		}
	}
	cfgBefore, _ := loadConfig(s.configPath)
	failStart = true
	if err := s.changeProxy("route", proxyInput{NodeIDs: []string{exit}}, nil); err == nil {
		t.Fatal("startup failure accepted")
	}
	after, _ := managedproxy.Load(s.profile)
	cfgAfter, _ := loadConfig(s.configPath)
	if !reflect.DeepEqual(after, applied) || !reflect.DeepEqual(cfgAfter, cfgBefore) {
		t.Fatal("failed chain application replaced last saved route")
	}
	failStart = false
	if err := s.changeProxy("route", proxyInput{NodeIDs: []string{entry, entry}}, nil); err == nil {
		t.Fatal("repeated node accepted")
	}
	if err := s.changeProxy("delete", proxyInput{ID: "source"}, nil); err == nil {
		t.Fatal("active transit source removed")
	}
	fetchProxySource = func(context.Context, *http.Client, string) ([]byte, string, error) {
		return []byte(`proxies: [{name: home, type: http, server: 192.0.2.1, port: 2080, password: updated}]`), "", nil
	}
	if err := s.changeProxy("refresh", proxyInput{ID: "home", HostDownload: true}, nil); err != nil {
		t.Fatal(err)
	}
	refreshed, _ := managedproxy.Load(s.profile)
	if !reflect.DeepEqual(refreshed.Chain, applied.Chain) || refreshed.Sources[1].Nodes[0].Config["password"] != "updated" {
		t.Fatal("subscription refresh lost the chain")
	}
	fetchProxySource = func(context.Context, *http.Client, string) ([]byte, string, error) {
		return []byte(`proxies: [{name: replacement, type: http, server: 192.0.2.1, port: 3080}]`), "", nil
	}
	if err := s.changeProxy("refresh", proxyInput{ID: "home", HostDownload: true}, nil); err == nil {
		t.Fatal("missing exit silently replaced")
	}
	retained, _ := managedproxy.Load(s.profile)
	if !reflect.DeepEqual(retained.Chain, applied.Chain) || retained.Sources[1].Nodes[0].ID != exit {
		t.Fatal("missing node refresh discarded the working chain")
	}
	if err := s.changeProxy("route", proxyInput{NodeIDs: []string{exit}}, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.changeProxy("delete", proxyInput{ID: "home"}, nil); err != nil {
		t.Fatal("single-node source could not be deleted", err)
	}
	deleted, _ := managedproxy.Load(s.profile)
	if deleted.Selected != "" || len(deleted.Chain) != 0 {
		t.Fatal("deleted single-node source retained an active route")
	}

}

// 回归 #275：链 [A,B] 后 select A 曾把链改写成 [A,A] 而报“代理链不能重复使用同一个节点”。
func TestProxySelectReplacesExistingChain(t *testing.T) {
	s := testServer(t)
	p, _ := managedproxy.Load(s.profile)
	a := p.Selected
	if err := p.Import("home", "", []byte(`proxies: [{name: home, type: http, server: 192.0.2.1, port: 1080}]`), "home", 0, ""); err != nil {
		t.Fatal(err)
	}
	b := p.Sources[1].Nodes[0].ID
	if err := p.Save(s.profile); err != nil {
		t.Fatal(err)
	}
	oldValidate, oldStart := validateProxyCore, startProxyCore
	t.Cleanup(func() { validateProxyCore, startProxyCore = oldValidate, oldStart })
	validateProxyCore = func(_ context.Context, profile string, p managedproxy.Store) error {
		_, err := p.Runtime(profile)
		return err
	}
	failStart := false
	startProxyCore = func(context.Context, string, managedproxy.Store) error {
		if failStart {
			return errors.New("test core startup failed")
		}
		return nil
	}
	if err := s.changeProxy("route", proxyInput{NodeIDs: []string{a, b}}, nil); err != nil {
		t.Fatal(err)
	}
	chained, _ := managedproxy.Load(s.profile)
	if !reflect.DeepEqual(chained.Chain, []string{a, b}) {
		t.Fatal("chain not configured", chained.Chain)
	}

	// 失败时状态保持原链。
	failStart = true
	if err := s.changeProxy("select", proxyInput{NodeID: a}, nil); err == nil {
		t.Fatal("startup failure accepted")
	}
	if after, _ := managedproxy.Load(s.profile); !reflect.DeepEqual(after, chained) {
		t.Fatal("failed select changed the saved route")
	}
	if err := s.changeProxy("select", proxyInput{NodeID: "missing"}, nil); err == nil {
		t.Fatal("unknown node accepted")
	}
	if after, _ := managedproxy.Load(s.profile); !reflect.DeepEqual(after, chained) {
		t.Fatal("rejected select changed the saved route")
	}
	failStart = false

	// 链成员（入口 A 与出口 B）都能被选为单节点出口。
	for _, id := range []string{a, b} {
		if err := s.changeProxy("route", proxyInput{NodeIDs: []string{a, b}}, nil); err != nil {
			t.Fatal(err)
		}
		if err := s.changeProxy("select", proxyInput{NodeID: id}, nil); err != nil {
			t.Fatalf("select %s: %v", id, err)
		}
		got, _ := managedproxy.Load(s.profile)
		route, err := got.Route()
		if err != nil || got.Selected != id || len(got.Chain) != 0 || !reflect.DeepEqual(route, []string{id}) {
			t.Fatal("select did not leave a single-node route", got.Chain, route, err)
		}
	}
	// 无链时的普通 select 与随后的 route 仍然可用。
	if err := s.changeProxy("select", proxyInput{NodeID: b}, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.changeProxy("route", proxyInput{NodeIDs: []string{a}}, nil); err != nil {
		t.Fatal(err)
	}
}

// 回归 #345：单节点应用曾以单元素显式链覆盖导入的 dialer-proxy，所选出口失去中转，
// 切走后旧出口又恢复中转。
func TestSingleNodeRouteKeepsImportedDialer(t *testing.T) {
	s := testServer(t)
	p, _ := managedproxy.Load(s.profile)
	if err := p.Import("chain", "", []byte(`proxies:
  - {name: T, type: http, server: transit.example, port: 1080}
  - {name: A, type: socks5, server: exit-a.example, port: 1081, dialer-proxy: T}
  - {name: B, type: socks5, server: exit-b.example, port: 1082, dialer-proxy: T}
`), "chain", 0, ""); err != nil {
		t.Fatal(err)
	}
	nodes := p.Sources[1].Nodes
	transit, a, b := nodes[0].ID, nodes[1].ID, nodes[2].ID
	if err := p.Save(s.profile); err != nil {
		t.Fatal(err)
	}
	oldValidate, oldStart := validateProxyCore, startProxyCore
	t.Cleanup(func() { validateProxyCore, startProxyCore = oldValidate, oldStart })
	validateProxyCore = func(_ context.Context, profile string, p managedproxy.Store) error {
		_, err := p.Runtime(profile)
		return err
	}
	startProxyCore = func(context.Context, string, managedproxy.Store) error { return nil }
	for _, exit := range []string{a, b, a} {
		if err := s.changeProxy("route", proxyInput{NodeIDs: []string{exit}}, nil); err != nil {
			t.Fatal(err)
		}
		got, _ := managedproxy.Load(s.profile)
		route, err := got.Route()
		if err != nil || got.Selected != exit || len(got.Chain) != 0 || !reflect.DeepEqual(route, []string{transit, exit}) {
			t.Fatalf("single exit lost its imported hop: chain=%v route=%v err=%v", got.Chain, route, err)
		}
		runtime, err := got.Runtime(s.profile)
		if err != nil {
			t.Fatal(err)
		}
		var config struct {
			Proxies []map[string]any `yaml:"proxies"`
		}
		if err := yaml.Unmarshal(runtime, &config); err != nil {
			t.Fatal(err)
		}
		for _, proxy := range config.Proxies {
			if (proxy["name"] == a || proxy["name"] == b) && proxy["dialer-proxy"] != transit {
				t.Fatalf("node %v lost its imported dialer after selecting %s: %v", proxy["name"], exit, proxy)
			}
		}
	}
}

func TestProxyRelayGroupRouteAPIValidationRefreshAndDelete(t *testing.T) {
	s := testServer(t)
	p, _ := managedproxy.Load(s.profile)
	if err := p.Import("airport", "https://example.com/sub?secret=sub-token", []byte(`proxies:
  - {name: hk-1, type: http, server: 198.51.100.1, port: 8080, password: pw1}
  - {name: hk-2, type: http, server: 198.51.100.2, port: 8080, password: pw2}
  - {name: jp-1, type: http, server: 198.51.100.3, port: 8080, password: pw3}
`), "airport", 0, ""); err != nil {
		t.Fatal(err)
	}
	if err := p.Import("home", "", []byte(`proxies:
  - {name: exit, type: socks5, server: 203.0.113.10, port: 1080, password: exit-password}
`), "home", 0, ""); err != nil {
		t.Fatal(err)
	}
	hk1, hk2, jp1 := p.Sources[1].Nodes[0].ID, p.Sources[1].Nodes[1].ID, p.Sources[1].Nodes[2].ID
	exitID := p.Sources[2].Nodes[0].ID
	if err := p.Save(s.profile); err != nil {
		t.Fatal(err)
	}

	oldValidate, oldStart, oldFetch, oldActive := validateProxyCore, startProxyCore, fetchProxySource, readRelayGroupActive
	t.Cleanup(func() {
		validateProxyCore, startProxyCore, fetchProxySource, readRelayGroupActive = oldValidate, oldStart, oldFetch, oldActive
	})
	validateProxyCore = func(_ context.Context, profile string, p managedproxy.Store) error {
		_, err := p.Runtime(profile)
		return err
	}
	startProxyCore = func(context.Context, string, managedproxy.Store) error { return nil }
	readRelayGroupActive = func(_ context.Context, _ string, group string) string {
		if group == "CAGE-RELAY-0" {
			return hk2
		}
		return ""
	}

	// 1. Apply source-based relay group route.
	hops := []managedproxy.RouteHop{
		{Relay: &managedproxy.RelayGroup{Strategy: managedproxy.RelayStrategyFallback, SourceID: "airport"}},
		{NodeID: exitID},
	}
	if err := s.changeProxy("route", proxyInput{Hops: hops}, nil); err != nil {
		t.Fatal(err)
	}
	w := request(s, "GET", "/api/proxy", s.origin, "", true)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/proxy: %d %s", w.Code, w.Body.String())
	}
	var view struct {
		Selected  string                     `json:"selected"`
		Route     []string                   `json:"route"`
		RouteHops []managedproxy.ResolvedHop `json:"route_hops"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if view.Selected != exitID || len(view.RouteHops) != 2 || view.RouteHops[0].Relay == nil || view.RouteHops[0].Relay.SourceID != "airport" || view.RouteHops[0].CandidateCount != 3 || view.RouteHops[1].NodeID != exitID {
		t.Fatalf("unexpected relay route_hops: %+v", view)
	}
	for _, secret := range []string{"sub-token", "pw1", "exit-password", p.Auth} {
		if strings.Contains(w.Body.String(), secret) {
			t.Fatalf("GET /api/proxy leaked secret %q", secret)
		}
	}

	// 2. Deleting a source referenced by an active relay group must be rejected.
	if err := s.changeProxy("delete", proxyInput{ID: "airport"}, nil); err == nil {
		t.Fatal("deleting active relay source should fail")
	}

	// 3. Apply custom ordered node pool route and test Option A refresh pruning.
	customHops := []managedproxy.RouteHop{
		{Relay: &managedproxy.RelayGroup{Strategy: managedproxy.RelayStrategyURLTest, NodeIDs: []string{jp1, hk1, hk2}}},
		{NodeID: exitID},
	}
	if err := s.changeProxy("route", proxyInput{Hops: customHops}, nil); err != nil {
		t.Fatal(err)
	}
	fetchProxySource = func(context.Context, *http.Client, string) ([]byte, string, error) {
		return []byte(`proxies:
  - {name: hk-1, type: http, server: 198.51.100.1, port: 8080}
  - {name: jp-1, type: http, server: 198.51.100.3, port: 8080}
`), "", nil
	}
	if err := s.changeProxy("refresh", proxyInput{ID: "airport", HostDownload: true}, nil); err != nil {
		t.Fatalf("relaxed refresh pruning failed: %v", err)
	}
	afterRefresh, _ := managedproxy.Load(s.profile)
	if !reflect.DeepEqual(afterRefresh.RouteHops[0].Relay.NodeIDs, []string{jp1, hk1}) {
		t.Fatalf("expected pruned custom pool [jp1 hk1], got %v", afterRefresh.RouteHops[0].Relay.NodeIDs)
	}

	// 4. Refresh removing all remaining candidates must fail and keep previous pool.
	fetchProxySource = func(context.Context, *http.Client, string) ([]byte, string, error) {
		return []byte(`proxies:
  - {name: brand-new, type: http, server: 198.51.100.9, port: 8080}
`), "", nil
	}
	if err := s.changeProxy("refresh", proxyInput{ID: "airport", HostDownload: true}, nil); err == nil {
		t.Fatal("refresh emptying custom relay pool should fail")
	}
	kept, _ := managedproxy.Load(s.profile)
	if !reflect.DeepEqual(kept.RouteHops[0].Relay.NodeIDs, []string{jp1, hk1}) {
		t.Fatalf("rejected refresh changed route_hops: %+v", kept.RouteHops)
	}

	// 5. proxy.select clears RouteHops cleanly.
	if err := s.changeProxy("select", proxyInput{NodeID: exitID}, nil); err != nil {
		t.Fatal(err)
	}
	single, _ := managedproxy.Load(s.profile)
	if len(single.RouteHops) != 0 || len(single.Chain) != 0 || single.Selected != exitID {
		t.Fatalf("select did not clear relay route: %+v", single)
	}
}

// #1576: the old route is rolled back after a failed core start. Its
// configuration is valid but proxy.status must still explain the stop.
func TestProxyStoppedReportsLastCoreStartFailure(t *testing.T) {
	s := testServer(t)
	oldValidate, oldStart, oldStop := validateProxyCore, startProxyCore, stopProxyCore
	t.Cleanup(func() { validateProxyCore, startProxyCore, stopProxyCore = oldValidate, oldStart, oldStop })
	validateProxyCore = func(context.Context, string, managedproxy.Store) error { return nil }
	stopProxyCore = func(string) error { return nil }
	const reason = "Cage 代理端口已被占用，请更换独立端口"
	startProxyCore = func(context.Context, string, managedproxy.Store) error { return errors.New(reason) }
	submit := func(action, body string) Job {
		t.Helper()
		w := request(s, "POST", "/api/proxy/"+action, s.origin, body, true)
		if w.Code != http.StatusOK {
			t.Fatalf("submit: %d %s", w.Code, w.Body.String())
		}
		return awaitJobIdle(t, &s.jobs)
	}
	check := func(want string) {
		t.Helper()
		var view struct {
			State      string
			RouteError string `json:"route_error"`
		}
		w := request(s, "GET", "/api/proxy", s.origin, "", true)
		if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil || view.State != "stopped" || view.RouteError != want {
			t.Fatalf("state=%q route_error=%q, want stopped and %q: %v", view.State, view.RouteError, want, err)
		}
	}
	check("")
	if job := submit("restart", "{}"); job.Error != reason || job.ProxyCheckPending || job.SettingsSaved {
		t.Fatalf("failed restart: %+v", job)
	}
	check(reason)
	// A different revision cannot inherit a failed startup of the old route.
	cfg, err := loadConfig(s.configPath)
	if err != nil {
		t.Fatal(err)
	}
	store, err := managedproxy.Load(s.profile)
	if err != nil {
		t.Fatal(err)
	}
	store.Revision = managedproxy.Token()
	cfg.ProxyRevision = store.Revision
	if err := store.Save(s.profile); err != nil {
		t.Fatal(err)
	}
	if err := writePrivate(s.configPath, cfg); err != nil {
		t.Fatal(err)
	}
	check("")
	// An unrelated mutation error is not an explanation for the stopped core.
	if job := submit("delete", `{"id":"missing"}`); job.Error == "" {
		t.Fatal("missing source deleted")
	}
	check("")
	startProxyCore = func(context.Context, string, managedproxy.Store) error { return nil }
	if job := submit("restart", "{}"); job.Error != "" || !job.ProxyCheckPending || !job.SettingsSaved {
		t.Fatalf("retry: %+v", job)
	}
	check("")
}
