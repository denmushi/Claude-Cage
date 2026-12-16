package workbench

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
	"go.yaml.in/yaml/v3"
)

func localUpdateServer(t *testing.T) (*Server, string) {
	t.Helper()
	s := testServer(t)
	if !strings.HasPrefix(s.profile, os.TempDir()) {
		t.Fatalf("profile %q is outside the test temp dir", s.profile)
	}
	p, _ := managedproxy.Load(s.profile)
	if err := p.Import("本地", "", []byte(`proxies:
  - {name: A, type: socks5, server: 203.0.113.10, port: 1081, username: u, password: keep-secret}
  - {name: B, type: socks5, server: 203.0.113.10, port: 1082}
`), "local", 0, ""); err != nil {
		t.Fatal(err)
	}
	if err := p.Import("订阅", "https://sub.example.com/x", []byte(`proxies: [{name: R, type: socks5, server: 203.0.113.10, port: 1090}]`), "remote", 0, ""); err != nil {
		t.Fatal(err)
	}
	if err := p.Save(s.profile); err != nil {
		t.Fatal(err)
	}
	validate, start := validateProxyCore, startProxyCore
	t.Cleanup(func() { validateProxyCore, startProxyCore = validate, start })
	validateProxyCore = func(_ context.Context, profile string, p managedproxy.Store) error {
		_, err := p.Runtime(profile)
		return err
	}
	startProxyCore = func(context.Context, string, managedproxy.Store) error { return nil }
	a := p.Sources[1].Nodes[0].ID
	if err := s.changeProxy("select", proxyInput{NodeID: a}, nil); err != nil {
		t.Fatal(err)
	}
	c, _ := loadConfig(s.configPath)
	c.ExitPolicy.Mode = "static"
	c.ExitPolicy = c.ExitPolicy.BindMissing(cage.ExitLocation{IP: "1.1.1.1", CountryCode: "US"})
	if err := s.saveExitPolicyConfig(c); err != nil {
		t.Fatal(err)
	}
	return s, a
}

func nodeConfig(t *testing.T, s *Server, source, name string) map[string]any {
	t.Helper()
	p, _ := managedproxy.Load(s.profile)
	for _, src := range p.Sources {
		if src.ID != source {
			continue
		}
		for _, n := range src.Nodes {
			if n.Name == name {
				return n.Config
			}
		}
	}
	return nil
}

func refreshProxyJob(t *testing.T, s *Server, in proxyInput) Job {
	t.Helper()
	body, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	w := request(s, "POST", "/api/proxy/refresh", s.origin, string(body), true)
	if w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	return awaitJobIdle(t, &s.jobs)
}

func TestLocalSourceRefreshFromNewYAMLKeepsSelectionAndBinding(t *testing.T) {
	s, a := localUpdateServer(t)
	err := s.changeProxy("refresh", proxyInput{ID: "local", Content: `proxies:
  - {name: A, type: socks5, server: 203.0.113.20, port: 2081, username: u, password: new-secret}
  - {name: C, type: http, server: 203.0.113.30, port: 3128}
`}, nil)
	if err != nil {
		t.Fatal(err)
	}
	p, _ := managedproxy.Load(s.profile)
	cfg, _ := loadConfig(s.configPath)
	if p.Selected != a || cfg.ExitPolicy.IP != "1.1.1.1" {
		t.Fatalf("update lost the selection or exit binding: selected=%s policy=%+v", p.Selected, cfg.ExitPolicy)
	}
	if got := nodeConfig(t, s, "local", "A"); got["server"] != "203.0.113.20" || fmt.Sprint(got["port"]) != "2081" || got["password"] != "new-secret" {
		t.Fatalf("node A was not updated: %v", got)
	}
	if nodeConfig(t, s, "local", "B") != nil || nodeConfig(t, s, "local", "C") == nil {
		t.Fatal("node list was not replaced")
	}
	if p.Sources[1].Name != "本地" || p.Sources[1].URL != "" {
		t.Fatal("update changed the source identity")
	}
	// Removing the applied exit keeps the saved source untouched.
	conflict := refreshProxyJob(t, s, proxyInput{ID: "local", Content: `proxies: [{name: C, type: http, server: 203.0.113.30, port: 3128}]`})
	if conflict.Recovery != "proxy-route-removed" || !strings.Contains(conflict.Error, "原配置已保留") {
		t.Fatalf("removing the current exit was accepted: %+v", conflict)
	}
	if nodeConfig(t, s, "local", "A") == nil {
		t.Fatal("failed update changed the source")
	}
	if job := refreshProxyJob(t, s, proxyInput{ID: "local", ConfirmRefresh: conflict.ID}); job.Error != "" {
		t.Fatalf("confirmed update was rejected: %s", job.Error)
	}
	if p, _ = managedproxy.Load(s.profile); p.Selected != "" || p.Chain != nil || p.RouteHops != nil {
		t.Fatalf("confirmed update kept the removed exit: selected=%q chain=%v", p.Selected, p.Chain)
	}
	if nodeConfig(t, s, "local", "A") != nil || nodeConfig(t, s, "local", "C") == nil {
		t.Fatal("confirmed update did not save the new node list")
	}
	if err := s.changeProxy("refresh", proxyInput{ID: "local"}, nil); err == nil {
		t.Fatal("local refresh without content accepted")
	}
	if err := s.changeProxy("refresh", proxyInput{ID: "remote", Content: "proxies: []"}, nil); err == nil {
		t.Fatal("pasted content replaced a subscription")
	}
}

func TestRealityNodeOverrideSurvivesRefreshAndCanFollowSourceAgain(t *testing.T) {
	s, local := localUpdateServer(t)
	store, err := managedproxy.Load(s.profile)
	if err != nil {
		t.Fatal(err)
	}
	const source = "https://sub.example.com/x"
	const option = "support-x25519mlkem768"
	const original = "vless://0b1e2a3c-0000-4000-8000-000000000003@r.example.com:443?security=reality&pbk=private-test-key"
	if err := store.Import("订阅", source, []byte(original+"#R"), "remote", 0, ""); err != nil {
		t.Fatal(err)
	}
	if err := store.Save(s.profile); err != nil {
		t.Fatal(err)
	}
	var id string
	for _, src := range store.Sources {
		if src.ID == "remote" {
			id = src.Nodes[0].ID
		}
	}
	edit := func(mode string) {
		t.Helper()
		body := fmt.Sprintf(`{"id":"remote","node_id":%q,"reality_mlkem":%q}`, id, mode)
		w := request(s, "POST", "/api/proxy/edit-node", s.origin, body, true)
		if w.Code != http.StatusOK {
			t.Fatal(w.Code, w.Body.String())
		}
		if job := awaitJobIdle(t, &s.jobs); job.Error != "" {
			t.Fatal(job.Error)
		}
	}
	check := func(mode string, want, fromSource any) {
		t.Helper()
		w := request(s, "GET", "/api/proxy", s.origin, "", true)
		if w.Code != 200 || !strings.Contains(w.Body.String(), `"reality_mlkem":"`+mode+`"`) ||
			strings.Contains(w.Body.String(), "private-test-key") || strings.Contains(w.Body.String(), "r.example.com") {
			t.Fatalf("unexpected subscription node visibility or mode %s", mode)
		}
		saved, err := managedproxy.Load(s.profile)
		if err != nil {
			t.Fatal(err)
		}
		if saved.Selected != local {
			t.Fatal("editing an unselected node changed the route")
		}
		data, err := saved.Runtime(s.profile)
		if err != nil {
			t.Fatal(err)
		}
		var out struct{ Proxies []map[string]any }
		if err := yaml.Unmarshal(data, &out); err != nil {
			t.Fatal(err)
		}
		for _, n := range out.Proxies {
			if n["name"] != id {
				continue
			}
			got := n["reality-opts"].(map[string]any)[option]
			fromDisk, _ := saved.Find(id)
			raw := fromDisk.Config["reality-opts"].(map[string]any)[option]
			if got != want || raw != fromSource {
				t.Errorf("mode %s generated %v (want %v), source value %v (want %v)", mode, got, want, raw, fromSource)
			}
			return
		}
		t.Fatal("node disappeared from runtime")
	}
	refresh := func(data string) {
		t.Helper()
		store, err := managedproxy.Load(s.profile)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Import("订阅", source, []byte(data), "remote", 0, ""); err != nil {
			t.Fatal(err)
		}
		if err := store.Save(s.profile); err != nil {
			t.Fatal(err)
		}
	}
	check("source", nil, nil)
	if err := s.changeProxy("edit-node", proxyInput{ID: "remote", NodeID: id, RealityMLKEM: "on", Server: "another.example", ServerPort: 443}, nil); err == nil {
		t.Fatal("a local override allowed rewriting the subscription address")
	}
	check("source", nil, nil)
	edit("on")
	check("on", true, nil)
	refresh(original + "&" + option + "=false#R")
	check("on", true, false)
	edit("off")
	refresh(original + "&" + option + "=true#R")
	check("off", false, true)
	edit("source")
	check("source", true, true)
	edit("on")
	refresh(original + "#another")
	refresh(original + "#R")
	check("source", nil, nil)
}

func TestEditNodeAddressKeepsCredentialsAndIdentity(t *testing.T) {
	s, a := localUpdateServer(t)
	if err := s.changeProxy("edit-node", proxyInput{ID: "local", NodeID: a, Server: " node.example.com ", ServerPort: 4443}, nil); err != nil {
		t.Fatal(err)
	}
	got := nodeConfig(t, s, "local", "A")
	if got["server"] != "node.example.com" || fmt.Sprint(got["port"]) != "4443" || got["password"] != "keep-secret" || got["username"] != "u" {
		t.Fatalf("edit changed more than the address: %v", got)
	}
	p, _ := managedproxy.Load(s.profile)
	cfg, _ := loadConfig(s.configPath)
	if p.Selected != a || cfg.ExitPolicy.IP != "1.1.1.1" {
		t.Fatal("edit lost selection or exit binding; the next exit check decides whether the new address still matches")
	}
	if err := s.changeProxy("edit-node", proxyInput{ID: "local", NodeID: a, Server: "[2001:db8::1]", ServerPort: 443}, nil); err != nil {
		t.Fatal(err)
	}
	if got := nodeConfig(t, s, "local", "A"); got["server"] != "2001:db8::1" {
		t.Fatalf("IPv6 literal not stored bare: %v", got["server"])
	}
	remote := ""
	for _, src := range p.Sources {
		if src.ID == "remote" {
			remote = src.Nodes[0].ID
		}
	}
	for _, bad := range []proxyInput{
		{ID: "local", NodeID: a, RealityMLKEM: "on"},
		{ID: "remote", NodeID: remote, RealityMLKEM: "off"},
		{ID: "remote", NodeID: remote, Server: "198.51.100.1", ServerPort: 1},
		{ID: "local", NodeID: a, Server: "bad host", ServerPort: 1},
		{ID: "local", NodeID: a, Server: "[2001:db8::2", ServerPort: 443},
		{ID: "local", NodeID: a, Server: "[node.example.com]", ServerPort: 443},
		{ID: "local", NodeID: a, Server: "user@host", ServerPort: 1},
		{ID: "local", NodeID: a, Server: "", ServerPort: 1},
		{ID: "local", NodeID: a, Server: "198.51.100.1", ServerPort: 0},
		{ID: "local", NodeID: a, Server: "198.51.100.1", ServerPort: 70000},
		{ID: "local", NodeID: "missing", Server: "198.51.100.1", ServerPort: 1},
	} {
		if err := s.changeProxy("edit-node", bad, nil); err == nil {
			t.Fatalf("invalid edit accepted: %+v", bad)
		}
	}
	if got := nodeConfig(t, s, "local", "A"); got["server"] != "2001:db8::1" || fmt.Sprint(got["port"]) != "443" {
		t.Fatal("rejected edits changed the node")
	}
}

func TestConfirmedRefreshAppliesTheReviewedSubscription(t *testing.T) {
	s, _ := localUpdateServer(t)
	p, err := managedproxy.Load(s.profile)
	if err != nil {
		t.Fatal(err)
	}
	for _, source := range p.Sources {
		if source.ID == "remote" {
			if err := s.changeProxy("select", proxyInput{NodeID: source.Nodes[0].ID}, nil); err != nil {
				t.Fatal(err)
			}
		}
	}
	oldFetch := fetchProxySource
	t.Cleanup(func() { fetchProxySource = oldFetch })
	requests := 0
	fetchProxySource = func(context.Context, *http.Client, string) ([]byte, string, error) {
		requests++
		if requests == 1 {
			return []byte(`proxies: [{name: replacement, type: http, server: 203.0.113.30, port: 3128}]`), "first", nil
		}
		// A new request would reintroduce the active route.
		return []byte(`proxies: [{name: R, type: socks5, server: 203.0.113.10, port: 1090}]`), "second", nil
	}
	conflict := refreshProxyJob(t, s, proxyInput{ID: "remote", HostDownload: true})
	if conflict.Recovery != "proxy-route-removed" || conflict.ID == "" || nodeConfig(t, s, "remote", "R") == nil {
		t.Fatalf("expected a staged conflict preserving the applied source: %+v", conflict)
	}
	if job := refreshProxyJob(t, s, proxyInput{ID: "remote", ConfirmRefresh: "obsolete"}); job.Error == "" {
		t.Fatal("an unrelated job could confirm the refresh")
	}
	if job := refreshProxyJob(t, s, proxyInput{ID: "remote", ConfirmRefresh: conflict.ID}); job.Error != "" {
		t.Fatal(job.Error)
	}
	status := request(s, "GET", "/api/proxy", s.origin, "", true)
	var view struct {
		Selected    string `json:"selected"`
		NetworkOpen bool   `json:"network_open"`
	}
	if err := json.Unmarshal(status.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if requests != 1 || view.Selected != "" || view.NetworkOpen || nodeConfig(t, s, "remote", "R") != nil || nodeConfig(t, s, "remote", "replacement") == nil {
		t.Fatalf("confirmation did not publish the reviewed source and disconnected status: requests=%d status=%+v", requests, view)
	}
	if job := refreshProxyJob(t, s, proxyInput{ID: "remote", ConfirmRefresh: conflict.ID}); job.Error == "" {
		t.Fatal("an applied confirmation was reused")
	}
}

func TestEditWireGuardPeerPersistsTheDialedAddress(t *testing.T) {
	s, _ := localUpdateServer(t)
	p, err := managedproxy.Load(s.profile)
	if err != nil {
		t.Fatal(err)
	}
	const data = `proxies:
 - {name: single, type: wireguard, ip: 10.0.0.3, private-key: "ERERERERERERERERERERERERERERERERERERERERERE=", peers: [{server: 203.0.113.5, port: 51820, public-key: "IiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiI=", allowed-ips: ["0.0.0.0/0"]}]}
 - {name: multi, type: wireguard, ip: 10.0.0.4, private-key: "ERERERERERERERERERERERERERERERERERERERERERE=", peers: [{server: 203.0.113.7, port: 51820}, {server: 203.0.113.8, port: 51820}]}`
	if err := p.Import("wg", "", []byte(data), "wg", 0, ""); err != nil {
		t.Fatal(err)
	}
	if err := p.Save(s.profile); err != nil {
		t.Fatal(err)
	}
	nodes := p.Sources[len(p.Sources)-1].Nodes
	edit := func(index int, server string) error {
		return s.changeProxy("edit-node", proxyInput{ID: "wg", NodeID: nodes[index].ID, Server: server, ServerPort: 51828}, nil)
	}
	if err := edit(0, "198.51.100.8"); err != nil {
		t.Fatal(err)
	}
	cfg := nodeConfig(t, s, "wg", "single")
	peer := cfg["peers"].([]any)[0].(map[string]any)
	if peer["server"] != "198.51.100.8" || fmt.Sprint(peer["port"]) != "51828" || cfg["server"] != nil || peer["public-key"] == nil || peer["allowed-ips"] == nil {
		t.Fatal("edit did not update just the active peer address")
	}
	if err := edit(0, "127.0.0.1"); err == nil {
		t.Error("local peer accepted")
	}
	if err := edit(1, "198.51.100.9"); err == nil {
		t.Error("reported success for ambiguous multi-peer edit")
	}
}
