package managedproxy

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miekg/dns"
	"go.yaml.in/yaml/v3"
)

const testDoHConfig = `dns:
  default-nameserver:
    - https://1.1.1.1/dns-query
    - https://223.5.5.5/dns-query
  proxy-server-nameserver:
    - https://1.1.1.1/dns-query
    - https://223.5.5.5/dns-query
`

func mockHostNetwork(t *testing.T, ifaces []hostInterface, route func(netip.Addr) (netip.Addr, bool)) {
	t.Helper()
	mockHostNetworkWithDNS(t, ifaces, route, func(string, []string, []string, bool) ([]netip.Addr, error) {
		return nil, errDNSNotFound
	})
}

func mockHostNetworkWithDNS(
	t *testing.T,
	ifaces []hostInterface,
	route func(netip.Addr) (netip.Addr, bool),
	lookup func(host string, servers, bootstrap []string, ipv6 bool) ([]netip.Addr, error),
) {
	t.Helper()
	oldIfaces, oldProbe, oldLookup, oldNow := listHostInterfaces, probeRouteSourceIP, lookupServerIPs, nowFunc
	serverDNS.reset()
	t.Cleanup(func() {
		listHostInterfaces = oldIfaces
		probeRouteSourceIP = oldProbe
		lookupServerIPs = oldLookup
		nowFunc = oldNow
		serverDNS.reset()
	})
	listHostInterfaces = func() ([]hostInterface, error) { return ifaces, nil }
	probeRouteSourceIP = route
	lookupServerIPs = lookup
}

func proxyMapByName(t *testing.T, data []byte) (map[string]any, map[string]map[string]any) {
	t.Helper()
	var cfg map[string]any
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	out := map[string]map[string]any{}
	if list, ok := cfg["proxies"].([]any); ok {
		for _, item := range list {
			node := item.(map[string]any)
			name, _ := node["name"].(string)
			out[name] = node
		}
	}
	return cfg, out
}

func TestBindInterfaceRoutesTailscaleAndPreservesPhysicalLoopAvoidance(t *testing.T) {
	// Windows host with WLAN 5 (physical), Tailscale Wintun, and a host Clash
	// TUN ("Meta") hijacking the default route.
	windowsIfaces := []hostInterface{
		{name: "WLAN 5", prefixes: []netip.Prefix{netip.MustParsePrefix("192.168.1.50/24")}},
		{name: "Tailscale", prefixes: []netip.Prefix{
			netip.MustParsePrefix("100.100.1.5/32"),
			netip.MustParsePrefix("fd7a:115c:a1e0::5/128"),
		}},
		{name: "Meta", prefixes: []netip.Prefix{netip.MustParsePrefix("198.18.0.1/16")}},
	}
	mockHostNetwork(t, windowsIfaces, func(dst netip.Addr) (netip.Addr, bool) {
		if tailscaleIPv4Prefix.Contains(dst) {
			return netip.MustParseAddr("100.100.1.5"), true
		}
		if tailscaleIPv6Prefix.Contains(dst) {
			return netip.MustParseAddr("fd7a:115c:a1e0::5"), true
		}
		// Simulate Clash TUN capturing every other destination via 0.0.0.0/0.
		return netip.MustParseAddr("198.18.0.1"), true
	})

	input := []byte(`proxies:
  - {name: ts-socks, type: socks5, server: 100.88.2.4, port: 1080}
  - {name: ts-v6, type: socks5, server: "[fd7a:115c:a1e0::88]", port: 1080}
  - {name: public-ip, type: socks5, server: 203.0.113.10, port: 1080}
  - {name: public-host, type: http, server: us-exit.example.com, port: 443}
  - {name: fake-ip, type: socks5, server: 198.18.0.5, port: 1080}
`)
	bound, err := BindInterface(input, "WLAN 5")
	if err != nil {
		t.Fatal(err)
	}
	cfg, nodes := proxyMapByName(t, bound)
	if cfg["interface-name"] != "WLAN 5" {
		t.Fatalf("top-level interface-name = %v, want WLAN 5", cfg["interface-name"])
	}
	if nodes["ts-socks"]["interface-name"] != "Tailscale" {
		t.Fatalf("ts-socks interface-name = %v, want Tailscale", nodes["ts-socks"]["interface-name"])
	}
	if nodes["ts-v6"]["interface-name"] != "Tailscale" {
		t.Fatalf("ts-v6 interface-name = %v, want Tailscale", nodes["ts-v6"]["interface-name"])
	}
	for _, stayed := range []string{"public-ip", "public-host", "fake-ip"} {
		if got, has := nodes[stayed]["interface-name"]; has {
			t.Fatalf("%s unexpectedly bound to %v instead of inheriting physical WLAN 5", stayed, got)
		}
	}

	// Without Tailscale (only host Clash TUN capturing 0/0), a 100.64.0.0/10
	// server must NOT be bound to the Clash TUN ("Meta").
	noTailscale := []hostInterface{
		{name: "WLAN 5", prefixes: []netip.Prefix{netip.MustParsePrefix("192.168.1.50/24")}},
		{name: "Meta", prefixes: []netip.Prefix{netip.MustParsePrefix("198.18.0.1/16")}},
	}
	mockHostNetwork(t, noTailscale, func(dst netip.Addr) (netip.Addr, bool) {
		return netip.MustParseAddr("198.18.0.1"), true
	})
	rebound, err := BindInterface(bound, "WLAN 5")
	if err != nil {
		t.Fatal(err)
	}
	_, nodesAfter := proxyMapByName(t, rebound)
	if nodesAfter["ts-socks"]["interface-name"] != "WLAN 5" {
		t.Fatalf("disconnected Tailscale node bound to %v, want physical fallback WLAN 5", nodesAfter["ts-socks"]["interface-name"])
	}
}

func TestBindInterfaceCrossPlatformMacOSAndLinuxSubnets(t *testing.T) {
	// macOS: Wi-Fi en0 + Tailscale utun4.
	macIfaces := []hostInterface{
		{name: "en0", prefixes: []netip.Prefix{netip.MustParsePrefix("192.168.1.20/24")}},
		{name: "utun4", prefixes: []netip.Prefix{netip.MustParsePrefix("100.64.9.10/32")}},
	}
	mockHostNetwork(t, macIfaces, func(dst netip.Addr) (netip.Addr, bool) {
		if tailscaleIPv4Prefix.Contains(dst) {
			return netip.MustParseAddr("100.64.9.10"), true
		}
		return netip.MustParseAddr("192.168.1.20"), true
	})
	macBound, err := BindInterface([]byte("proxies:\n  - {name: ts, type: socks5, server: 100.64.9.20, port: 1080}\n"), "en0")
	if err != nil {
		t.Fatal(err)
	}
	cfg, nodes := proxyMapByName(t, macBound)
	if cfg["interface-name"] != "en0" || nodes["ts"]["interface-name"] != "utun4" {
		t.Fatalf("macOS binding unexpected: top=%v node=%v", cfg["interface-name"], nodes["ts"]["interface-name"])
	}

	// Linux: eth0 physical, tailscale0 (policy table 52), wg0 directly attached
	// 10.8.0.0/24 subnet, and tun0 (172.19.0.1/30) default-route TUN.
	linuxIfaces := []hostInterface{
		{name: "eth0", prefixes: []netip.Prefix{netip.MustParsePrefix("192.168.1.30/24")}},
		{name: "tailscale0", prefixes: []netip.Prefix{netip.MustParsePrefix("100.100.2.3/32")}},
		{name: "wg0", prefixes: []netip.Prefix{netip.MustParsePrefix("10.8.0.2/24")}},
		{name: "tun0", prefixes: []netip.Prefix{netip.MustParsePrefix("172.19.0.1/30")}},
	}
	mockHostNetwork(t, linuxIfaces, func(dst netip.Addr) (netip.Addr, bool) {
		switch {
		case tailscaleIPv4Prefix.Contains(dst):
			return netip.MustParseAddr("100.100.2.3"), true
		case netip.MustParsePrefix("10.8.0.0/24").Contains(dst):
			return netip.MustParseAddr("10.8.0.2"), true
		default:
			// Simulate tun0 capturing 0.0.0.0/0 including unrelated RFC 1918 10.20.30.40.
			return netip.MustParseAddr("172.19.0.1"), true
		}
	})
	linuxInput := []byte(`proxies:
  - {name: ts, type: socks5, server: 100.100.2.99, port: 1080}
  - {name: wg-peer, type: socks5, server: 10.8.0.1, port: 1080}
  - {name: tun-captured-private, type: socks5, server: 10.20.30.40, port: 1080}
  - {name: same-physical-lan, type: socks5, server: 192.168.1.1, port: 1080}
`)
	linuxBound, err := BindInterface(linuxInput, "eth0")
	if err != nil {
		t.Fatal(err)
	}
	cfg, nodes = proxyMapByName(t, linuxBound)
	if cfg["interface-name"] != "eth0" {
		t.Fatalf("linux top-level = %v, want eth0", cfg["interface-name"])
	}
	if nodes["ts"]["interface-name"] != "tailscale0" {
		t.Fatalf("linux tailscale node = %v, want tailscale0", nodes["ts"]["interface-name"])
	}
	if nodes["wg-peer"]["interface-name"] != "wg0" {
		t.Fatalf("linux wg subnet node = %v, want wg0", nodes["wg-peer"]["interface-name"])
	}
	if got, has := nodes["tun-captured-private"]["interface-name"]; has {
		t.Fatalf("unrelated private IP captured by default TUN was bound to %v", got)
	}
	if got, has := nodes["same-physical-lan"]["interface-name"]; has {
		t.Fatalf("physical LAN node got unnecessary node override %v", got)
	}
}

func TestBindInterfaceDialerProxyChainsAndAccountRouteClones(t *testing.T) {
	ifaces := []hostInterface{
		{name: "WLAN 5", prefixes: []netip.Prefix{netip.MustParsePrefix("192.168.1.50/24")}},
		{name: "Tailscale", prefixes: []netip.Prefix{netip.MustParsePrefix("100.100.1.5/32")}},
	}
	mockHostNetwork(t, ifaces, func(dst netip.Addr) (netip.Addr, bool) {
		if tailscaleIPv4Prefix.Contains(dst) {
			return netip.MustParseAddr("100.100.1.5"), true
		}
		return netip.MustParseAddr("192.168.1.50"), true
	})

	profile := t.TempDir()
	s, err := Load(profile)
	if err != nil {
		t.Fatal(err)
	}
	err = s.Import("mixed", "", []byte(`proxies:
  - {name: pub-entry, type: socks5, server: 203.0.113.1, port: 1080}
  - {name: ts-node, type: socks5, server: 100.88.2.4, port: 1080}
  - {name: pub-exit, type: http, server: 203.0.113.2, port: 443}
`), "mixed", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	pubEntry := s.Sources[0].Nodes[0].ID
	tsNode := s.Sources[0].Nodes[1].ID
	pubExit := s.Sources[0].Nodes[2].ID

	// Case 1: Explicit chain pub-entry -> ts-node.
	// The main ts-node entry has dialer-proxy: pub-entry (must NOT bind to host
	// Tailscale), while its direct account-route clone "route-"+tsNode has no
	// dialer-proxy (MUST bind to host Tailscale).
	s.Chain = []string{pubEntry, tsNode}
	s.Selected = tsNode
	raw, err := s.Runtime(profile)
	if err != nil {
		t.Fatal(err)
	}
	bound, err := BindInterface(raw, "WLAN 5")
	if err != nil {
		t.Fatal(err)
	}
	_, nodes := proxyMapByName(t, bound)
	if got, has := nodes[tsNode]["interface-name"]; has {
		t.Fatalf("chained remote Tailscale hop should not bind to host Tailscale: %v", got)
	}
	if nodes["route-"+tsNode]["interface-name"] != "Tailscale" {
		t.Fatalf("direct account-route clone = %v, want Tailscale", nodes["route-"+tsNode]["interface-name"])
	}

	// Case 2: Explicit chain ts-node -> pub-exit.
	// Direct entry ts-node binds to Tailscale; chained pub-exit has no override.
	s.Chain = []string{tsNode, pubExit}
	s.Selected = pubExit
	raw, err = s.Runtime(profile)
	if err != nil {
		t.Fatal(err)
	}
	bound, err = BindInterface(raw, "WLAN 5")
	if err != nil {
		t.Fatal(err)
	}
	_, nodes = proxyMapByName(t, bound)
	if nodes[tsNode]["interface-name"] != "Tailscale" {
		t.Fatalf("direct Tailscale chain entry = %v, want Tailscale", nodes[tsNode]["interface-name"])
	}
	if got, has := nodes[pubExit]["interface-name"]; has {
		t.Fatalf("chained public exit should not bind node interface-name: %v", got)
	}
}

func TestBindingMatchesDetectsTailscaleRouteChanges(t *testing.T) {
	tsUp := []hostInterface{
		{name: "WLAN 5", prefixes: []netip.Prefix{netip.MustParsePrefix("192.168.1.50/24")}},
		{name: "Tailscale", prefixes: []netip.Prefix{netip.MustParsePrefix("100.100.1.5/32")}},
	}
	tsRoute := func(dst netip.Addr) (netip.Addr, bool) {
		if tailscaleIPv4Prefix.Contains(dst) {
			return netip.MustParseAddr("100.100.1.5"), true
		}
		return netip.MustParseAddr("192.168.1.50"), true
	}
	mockHostNetwork(t, tsUp, tsRoute)

	path := filepath.Join(t.TempDir(), "config.yaml")
	bound, err := BindInterface([]byte("proxies:\n  - {name: ts, type: socks5, server: 100.88.2.4, port: 1080}\n"), "WLAN 5")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, bound, 0600); err != nil {
		t.Fatal(err)
	}
	if !BindingMatches(path, "WLAN 5") {
		t.Fatal("freshly bound Tailscale config did not match")
	}
	if BindingMatches(path, "Ethernet") {
		t.Fatal("physical interface change was not detected")
	}

	// Tailscale moves to a new interface name (e.g. utun4 -> utun5 or Tailscale 2).
	tsMoved := []hostInterface{
		{name: "WLAN 5", prefixes: []netip.Prefix{netip.MustParsePrefix("192.168.1.50/24")}},
		{name: "Tailscale 2", prefixes: []netip.Prefix{netip.MustParsePrefix("100.100.1.5/32")}},
	}
	mockHostNetwork(t, tsMoved, tsRoute)
	if BindingMatches(path, "WLAN 5") {
		t.Fatal("Tailscale interface rename was not detected")
	}

	// Tailscale disconnects completely.
	tsDown := []hostInterface{
		{name: "WLAN 5", prefixes: []netip.Prefix{netip.MustParsePrefix("192.168.1.50/24")}},
	}
	mockHostNetwork(t, tsDown, func(dst netip.Addr) (netip.Addr, bool) {
		return netip.MustParseAddr("192.168.1.50"), true
	})
	if BindingMatches(path, "WLAN 5") {
		t.Fatal("Tailscale disconnect was not detected")
	}

	// Rebinding while Tailscale is down matches until Tailscale comes back up.
	reboundDown, err := BindInterface(bound, "WLAN 5")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, reboundDown, 0600); err != nil {
		t.Fatal(err)
	}
	if !BindingMatches(path, "WLAN 5") {
		t.Fatal("rebound config while Tailscale down did not match")
	}
	mockHostNetwork(t, tsUp, tsRoute)
	if BindingMatches(path, "WLAN 5") {
		t.Fatal("Tailscale reconnect was not detected")
	}
}

func TestBindInterfaceRoutesDomainWithCoreDoHPolicyIPv6AndCrossCallCache(t *testing.T) {
	macIfaces := []hostInterface{
		{name: "en0", prefixes: []netip.Prefix{netip.MustParsePrefix("192.168.1.20/24")}},
		{name: "utun4", prefixes: []netip.Prefix{netip.MustParsePrefix("100.64.9.10/32")}},
		{name: "wg0", prefixes: []netip.Prefix{netip.MustParsePrefix("10.8.0.2/24")}},
		{name: "docker0", prefixes: []netip.Prefix{netip.MustParsePrefix("172.17.0.1/16")}},
		{name: "utun9", prefixes: []netip.Prefix{
			netip.MustParsePrefix("198.18.0.1/30"),
			netip.MustParsePrefix("fdfe:dcba:9876::1/126"),
		}},
	}
	route := func(dst netip.Addr) (netip.Addr, bool) {
		switch {
		case tailscaleIPv4Prefix.Contains(dst):
			return netip.MustParseAddr("100.64.9.10"), true
		case tailscaleIPv6Prefix.Contains(dst):
			return netip.Addr{}, false
		case netip.MustParsePrefix("10.8.0.0/24").Contains(dst):
			return netip.MustParseAddr("10.8.0.2"), true
		case netip.MustParsePrefix("172.17.0.0/16").Contains(dst):
			return netip.MustParseAddr("172.17.0.1"), true
		case dst.IsPrivate() && netip.MustParsePrefix("192.168.1.0/24").Contains(dst):
			return netip.MustParseAddr("192.168.1.20"), true
		default:
			return netip.MustParseAddr("198.18.0.1"), true
		}
	}
	dnsRecords := map[string][]netip.Addr{
		"usproxy.internal.example.cn": {netip.MustParseAddr("100.78.102.7")},
		"policy.internal.example.cn":  {netip.MustParseAddr("100.78.102.9")},
		"wg-node.internal":            {netip.MustParseAddr("10.8.0.5")},
		"docker-node.internal":        {netip.MustParseAddr("172.17.0.2")},
		"public.example.com":          {netip.MustParseAddr("203.0.113.42")},
		"fakeip.example.com":          {netip.MustParseAddr("198.18.0.42")},
		"mixed.example.com":           {netip.MustParseAddr("100.78.102.7"), netip.MustParseAddr("203.0.113.42")},
		"conflict.example.com":        {netip.MustParseAddr("100.78.102.7"), netip.MustParseAddr("10.8.0.5")},
		"lan-ts.example.com":          {netip.MustParseAddr("100.78.102.7"), netip.MustParseAddr("192.168.1.5")},
	}
	var mu sync.Mutex
	lookups := map[string]int{}
	seenServers := map[string][]string{}
	seenIPv6 := map[string]bool{}
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	mockHostNetworkWithDNS(t, macIfaces, route, func(host string, servers, _ []string, ipv6 bool) ([]netip.Addr, error) {
		mu.Lock()
		lookups[host]++
		seenServers[host] = slices.Clone(servers)
		seenIPv6[host] = ipv6
		addrs := dnsRecords[host]
		mu.Unlock()
		if len(addrs) == 0 {
			return nil, errDNSNotFound
		}
		return addrs, nil
	})
	nowFunc = func() time.Time { return now }

	input := []byte(`ipv6: false
dns:
  default-nameserver:
    - https://1.1.1.1/dns-query
    - https://223.5.5.5/dns-query
  proxy-server-nameserver:
    - https://1.1.1.1/dns-query
    - https://223.5.5.5/dns-query
  proxy-server-nameserver-policy:
    policy.internal.example.cn:
      - https://doh.custom.example.test/dns-query
proxies:
  - {name: ts-domain, type: http, server: USProxy.Internal.Example.CN., port: 8080}
  - {name: ts-domain-dup, type: socks5, server: usproxy.internal.example.cn, port: 1080}
  - {name: policy-domain, type: http, server: policy.internal.example.cn, port: 8080}
  - {name: wg-domain, type: socks5, server: wg-node.internal, port: 1080}
  - {name: docker-domain, type: socks5, server: docker-node.internal, port: 1080}
  - {name: chained-ts, type: http, server: usproxy.internal.example.cn, port: 8080, dialer-proxy: pub-domain}
  - {name: pub-domain, type: http, server: public.example.com, port: 443}
  - {name: fakeip-domain, type: http, server: fakeip.example.com, port: 443}
  - {name: mixed-domain, type: http, server: mixed.example.com, port: 443}
  - {name: conflict-domain, type: http, server: conflict.example.com, port: 443}
  - {name: lan-ts-domain, type: http, server: lan-ts.example.com, port: 443}
`)
	bound, err := BindInterface(input, "en0")
	if err != nil {
		t.Fatal(err)
	}
	cfg, nodes := proxyMapByName(t, bound)
	if cfg["interface-name"] != "en0" {
		t.Fatalf("top-level interface-name = %v, want en0", cfg["interface-name"])
	}
	for _, wantUTun := range []string{"ts-domain", "ts-domain-dup", "policy-domain"} {
		if nodes[wantUTun]["interface-name"] != "utun4" {
			t.Fatalf("%s interface-name = %v, want utun4", wantUTun, nodes[wantUTun]["interface-name"])
		}
	}
	if nodes["wg-domain"]["interface-name"] != "wg0" {
		t.Fatalf("wg-domain interface-name = %v, want wg0", nodes["wg-domain"]["interface-name"])
	}
	for _, stayed := range []string{"docker-domain", "chained-ts", "pub-domain", "fakeip-domain", "mixed-domain", "conflict-domain", "lan-ts-domain"} {
		if got, has := nodes[stayed]["interface-name"]; has {
			t.Fatalf("%s unexpectedly bound to %v instead of inheriting physical en0", stayed, got)
		}
	}
	mu.Lock()
	if !slices.Equal(seenServers["policy.internal.example.cn"], []string{"https://doh.custom.example.test/dns-query"}) {
		t.Fatalf("policy host used servers %v, want custom policy DoH", seenServers["policy.internal.example.cn"])
	}
	if !slices.Equal(seenServers["usproxy.internal.example.cn"], []string{"https://1.1.1.1/dns-query", "https://223.5.5.5/dns-query"}) {
		t.Fatalf("default host used servers %v", seenServers["usproxy.internal.example.cn"])
	}
	if seenIPv6["usproxy.internal.example.cn"] {
		t.Fatal("expected ipv6=false when runtime config has ipv6: false")
	}
	mu.Unlock()

	// Repeated BindingMatches calls within TTL must reuse cached DoH results
	// across calls (0 extra lookups per monitor tick).
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, bound, 0600); err != nil {
		t.Fatal(err)
	}
	for range 5 {
		now = now.Add(5 * time.Second)
		if !BindingMatches(path, "en0") {
			t.Fatal("freshly bound domain config did not match within cache TTL")
		}
	}
	mu.Lock()
	tsCount, pubCount := lookups["usproxy.internal.example.cn"], lookups["public.example.com"]
	mu.Unlock()
	if tsCount != 1 || pubCount != 1 {
		t.Fatalf("expected 1 cached lookup each across BindInterface + 5 BindingMatches calls, got ts=%d pub=%d", tsCount, pubCount)
	}

	// Interface rename (utun4 -> utun7) is still detected immediately while DoH
	// cache is warm, with 0 extra lookups.
	macMoved := []hostInterface{
		{name: "en0", prefixes: []netip.Prefix{netip.MustParsePrefix("192.168.1.20/24")}},
		{name: "utun7", prefixes: []netip.Prefix{netip.MustParsePrefix("100.64.9.10/32")}},
		{name: "wg0", prefixes: []netip.Prefix{netip.MustParsePrefix("10.8.0.2/24")}},
	}
	listHostInterfaces = func() ([]hostInterface, error) { return macMoved, nil }
	if BindingMatches(path, "en0") {
		t.Fatal("Tailscale interface rename for domain node was not detected with warm DNS cache")
	}
	mu.Lock()
	tsCountAfterMove := lookups["usproxy.internal.example.cn"]
	mu.Unlock()
	if tsCountAfterMove != 1 {
		t.Fatalf("expected 0 extra DNS lookups during interface-rename detection, got total=%d", tsCountAfterMove)
	}

	// Restore utun4, then advance past TTL and migrate usproxy to a public IP:
	// BindingMatches refreshes and detects the real DNS route change.
	listHostInterfaces = func() ([]hostInterface, error) { return macIfaces, nil }
	mu.Lock()
	dnsRecords["usproxy.internal.example.cn"] = []netip.Addr{netip.MustParseAddr("203.0.113.99")}
	mu.Unlock()
	now = now.Add(serverDNSCacheTTL + time.Second)
	if BindingMatches(path, "en0") {
		t.Fatal("domain migration from Tailscale IP to public IP was not detected after TTL")
	}
}

func TestBindInterfaceFailedDomainsQueriedOncePerHost(t *testing.T) {
	ifaces := []hostInterface{
		{name: "en0", prefixes: []netip.Prefix{netip.MustParsePrefix("192.168.1.20/24")}},
		{name: "utun4", prefixes: []netip.Prefix{netip.MustParsePrefix("100.64.9.10/32")}},
	}
	var mu sync.Mutex
	lookups := map[string]int{}
	mockHostNetworkWithDNS(t, ifaces, func(dst netip.Addr) (netip.Addr, bool) {
		return netip.MustParseAddr("192.168.1.20"), true
	}, func(host string, _, _ []string, _ bool) ([]netip.Addr, error) {
		mu.Lock()
		lookups[host]++
		mu.Unlock()
		return nil, context.DeadlineExceeded
	})

	// 6 nodes referencing 3 distinct failing domains: each failing domain must
	// be queried exactly once (not re-queried by the per-node loop after prefetch).
	input := []byte(testDoHConfig + `proxies:
  - {name: f1a, type: http, server: fail1.example.cn, port: 8080}
  - {name: f1b, type: socks5, server: fail1.example.cn, port: 1080}
  - {name: f2a, type: http, server: fail2.example.cn, port: 8080}
  - {name: f2b, type: socks5, server: fail2.example.cn, port: 1080}
  - {name: f3a, type: http, server: fail3.example.cn, port: 8080}
  - {name: f3b, type: socks5, server: fail3.example.cn, port: 1080}
`)
	if _, err := BindInterface(input, "en0"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	total := 0
	for host, count := range lookups {
		total += count
		if count != 1 {
			t.Fatalf("failing host %s queried %d times, want 1", host, count)
		}
	}
	if total != 3 {
		t.Fatalf("total lookup count for 3 failing hosts across 6 nodes = %d, want 3", total)
	}
}

func TestBindingMatchesPreservesTransientFailureUpToMaxAgeAndDropsNXDOMAIN(t *testing.T) {
	ifaces := []hostInterface{
		{name: "en0", prefixes: []netip.Prefix{netip.MustParsePrefix("192.168.1.20/24")}},
		{name: "utun4", prefixes: []netip.Prefix{netip.MustParsePrefix("100.64.9.10/32")}},
	}
	route := func(dst netip.Addr) (netip.Addr, bool) {
		if tailscaleIPv4Prefix.Contains(dst) {
			return netip.MustParseAddr("100.64.9.10"), true
		}
		return netip.MustParseAddr("192.168.1.20"), true
	}
	var mu sync.Mutex
	var lookupErr error
	lookupCalls := 0
	resolvedIP := netip.MustParseAddr("100.78.102.7")
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

	mockHostNetworkWithDNS(t, ifaces, route, func(host string, _, _ []string, _ bool) ([]netip.Addr, error) {
		mu.Lock()
		defer mu.Unlock()
		lookupCalls++
		if lookupErr != nil {
			return nil, lookupErr
		}
		return []netip.Addr{resolvedIP}, nil
	})
	nowFunc = func() time.Time { return now }

	raw := []byte(testDoHConfig + "proxies:\n  - {name: ts, type: http, server: usproxy.internal.example.cn, port: 8080}\n")
	bound, err := BindInterface(raw, "en0")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, bound, 0600); err != nil {
		t.Fatal(err)
	}

	// Expire cache and simulate transient timeout: BindingMatches preserves
	// previous 100.78.102.7 within serverDNSStaleMaxAge.
	mu.Lock()
	lookupErr = context.DeadlineExceeded
	mu.Unlock()
	now = now.Add(serverDNSCacheTTL + time.Second)
	if !BindingMatches(path, "en0") {
		t.Fatal("transient timeout within stale window caused BindingMatches to fail")
	}
	// Within failure retry backoff, monitor ticks must not hammer DoH.
	now = now.Add(2 * time.Second)
	if !BindingMatches(path, "en0") {
		t.Fatal("BindingMatches failed during failure backoff window")
	}
	mu.Lock()
	if lookupCalls != 2 {
		t.Fatalf("expected exactly 2 DoH calls (initial + 1 expired retry), got %d", lookupCalls)
	}
	mu.Unlock()

	// Even while DoH is timing out within stale window, a real Tailscale rename
	// is still detected using the preserved IP resolution.
	moved := []hostInterface{
		{name: "en0", prefixes: []netip.Prefix{netip.MustParsePrefix("192.168.1.20/24")}},
		{name: "utun7", prefixes: []netip.Prefix{netip.MustParsePrefix("100.64.9.10/32")}},
	}
	listHostInterfaces = func() ([]hostInterface, error) { return moved, nil }
	if BindingMatches(path, "en0") {
		t.Fatal("interface rename was not detected while DoH was timing out")
	}
	listHostInterfaces = func() ([]hostInterface, error) { return ifaces, nil }

	// Once serverDNSStaleMaxAge elapses since the last successful resolution,
	// stale IPs are no longer renewed (cache entry drops to hasResult=false).
	now = now.Add(serverDNSStaleMaxAge)
	if !BindingMatches(path, "en0") {
		t.Fatal("active utun4 binding should still be preserved on inconclusive timeout")
	}
	key := dnsCacheKey("usproxy.internal.example.cn", []string{"https://1.1.1.1/dns-query", "https://223.5.5.5/dns-query"}, false)
	serverDNS.mu.Lock()
	entry := serverDNS.entries[key]
	serverDNS.mu.Unlock()
	if entry.hasResult || len(entry.addrs) != 0 {
		t.Fatalf("expected stale IPs to expire after serverDNSStaleMaxAge, got %+v", entry)
	}

	// Re-populate warm cache, then simulate authoritative NXDOMAIN: must NOT
	// renew stale IPs — BindingMatches immediately returns false.
	mu.Lock()
	lookupErr = nil
	mu.Unlock()
	now = now.Add(serverDNSFailRetryInterval + time.Second)
	if !BindingMatches(path, "en0") {
		t.Fatal("expected match after DoH recovery")
	}
	mu.Lock()
	lookupErr = errDNSNotFound
	mu.Unlock()
	now = now.Add(serverDNSCacheTTL + time.Second)
	if BindingMatches(path, "en0") {
		t.Fatal("authoritative NXDOMAIN must not keep renewing stale Tailscale IPs")
	}
}

func TestDoHLookupServerIPsWireFormatAndIPv6Toggle(t *testing.T) {
	var mu sync.Mutex
	seenQTypes := []uint16{}
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/dns-message" || r.Header.Get("Accept") != "application/dns-message" {
			http.Error(w, "bad doh headers", http.StatusBadRequest)
			return
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "read error", http.StatusBadRequest)
			return
		}
		var req dns.Msg
		if err := req.Unpack(raw); err != nil || len(req.Question) != 1 {
			http.Error(w, "bad dns msg", http.StatusBadRequest)
			return
		}
		q := req.Question[0]
		mu.Lock()
		seenQTypes = append(seenQTypes, q.Qtype)
		mu.Unlock()
		resp := new(dns.Msg)
		resp.SetReply(&req)
		host := strings.ToLower(strings.TrimSuffix(q.Name, "."))
		switch host {
		case "ts-dual.internal.example.cn":
			if q.Qtype == dns.TypeA {
				resp.Answer = append(resp.Answer, &dns.A{
					Hdr: dns.RR_Header{Name: q.Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60},
					A:   net.ParseIP("100.78.102.7").To4(),
				})
			} else if q.Qtype == dns.TypeAAAA {
				resp.Answer = append(resp.Answer, &dns.AAAA{
					Hdr:  dns.RR_Header{Name: q.Name, Rrtype: dns.TypeAAAA, Class: dns.ClassINET, Ttl: 60},
					AAAA: net.ParseIP("fd7a:115c:a1e0::7"),
				})
			}
		case "missing.internal.example.cn":
			resp.Rcode = dns.RcodeNameError
		}
		wire, err := resp.Pack()
		if err != nil {
			http.Error(w, "pack error", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/dns-message")
		_, _ = w.Write(wire)
	}))
	t.Cleanup(ts.Close)

	oldTransport := dohTransport
	testTransport := ts.Client().Transport.(*http.Transport).Clone()
	dohTransport = testTransport
	t.Cleanup(func() {
		testTransport.CloseIdleConnections()
		dohTransport = oldTransport
	})

	// ipv6=false -> queries TypeA only (matches Mihomo default).
	addrs, err := dohLookupServerIPs("ts-dual.internal.example.cn", []string{ts.URL + "/dns-query"}, nil, false)
	if err != nil {
		t.Fatalf("ipv6=false DoH lookup failed: %v", err)
	}
	if !slices.Equal(addrs, []netip.Addr{netip.MustParseAddr("100.78.102.7")}) {
		t.Fatalf("ipv6=false addrs = %v, want [100.78.102.7]", addrs)
	}
	mu.Lock()
	if !slices.Equal(seenQTypes, []uint16{dns.TypeA}) {
		t.Fatalf("ipv6=false queried types %v, want [A]", seenQTypes)
	}
	seenQTypes = nil
	mu.Unlock()

	// ipv6=true -> queries TypeA and TypeAAAA.
	addrs, err = dohLookupServerIPs("ts-dual.internal.example.cn", []string{ts.URL + "/dns-query"}, nil, true)
	if err != nil {
		t.Fatalf("ipv6=true DoH lookup failed: %v", err)
	}
	if len(addrs) != 2 || !slices.Contains(addrs, netip.MustParseAddr("100.78.102.7")) || !slices.Contains(addrs, netip.MustParseAddr("fd7a:115c:a1e0::7")) {
		t.Fatalf("ipv6=true addrs = %v, want A + AAAA", addrs)
	}

	// NXDOMAIN returns errDNSNotFound.
	if _, err := dohLookupServerIPs("missing.internal.example.cn", []string{ts.URL + "/dns-query"}, nil, false); err != errDNSNotFound {
		t.Fatalf("NXDOMAIN err = %v, want errDNSNotFound", err)
	}
}

func TestBindInterfaceSkipsDNSForLocalVirtualBridgesAndFakeIPTUN(t *testing.T) {
	// Developer host running Docker, libvirt, macOS VZ/OrbStack bridge,
	// Hyper-V/WSL virtual switches, localized Chinese & English Windows
	// hotspot adapters, VMware/VirtualBox host-only adapters, and a
	// Clash/Mihomo Fake-IP TUN carrying both 198.18.0.1/30 and ULA IPv6.
	localVirtualOnly := []hostInterface{
		{name: "en0", prefixes: []netip.Prefix{netip.MustParsePrefix("192.168.1.20/24")}},
		{name: "docker0", prefixes: []netip.Prefix{netip.MustParsePrefix("172.17.0.1/16")}},
		{name: "br-9f8e7d6c5b4a", prefixes: []netip.Prefix{netip.MustParsePrefix("172.18.0.1/16")}},
		{name: "virbr0", prefixes: []netip.Prefix{netip.MustParsePrefix("192.168.122.1/24")}},
		{name: "podman0", prefixes: []netip.Prefix{netip.MustParsePrefix("10.88.0.1/16")}},
		{name: "cni-podman0", prefixes: []netip.Prefix{netip.MustParsePrefix("10.89.0.1/24")}},
		{name: "bridge100", prefixes: []netip.Prefix{netip.MustParsePrefix("192.168.64.1/24")}},
		{name: "vmnet8", prefixes: []netip.Prefix{netip.MustParsePrefix("172.16.100.1/24")}},
		{name: "vboxnet0", prefixes: []netip.Prefix{netip.MustParsePrefix("192.168.56.1/24")}},
		{name: "vEthernet (WSL (Hyper-V firewall))", prefixes: []netip.Prefix{netip.MustParsePrefix("172.24.0.1/20")}},
		{name: "vEthernet (Default Switch)", prefixes: []netip.Prefix{netip.MustParsePrefix("172.29.16.1/20")}},
		{name: "Local Area Connection* 1", prefixes: []netip.Prefix{netip.MustParsePrefix("192.168.137.1/24")}},
		{name: "本地连接* 1", prefixes: []netip.Prefix{netip.MustParsePrefix("192.168.137.1/24")}},
		{name: "本地连接* 10", prefixes: []netip.Prefix{netip.MustParsePrefix("192.168.137.1/24")}},
		{name: "VMware Network Adapter VMnet1", prefixes: []netip.Prefix{netip.MustParsePrefix("192.168.153.1/24")}},
		{name: "VirtualBox Host-Only Network", prefixes: []netip.Prefix{netip.MustParsePrefix("192.168.56.1/24")}},
		{name: "custombr0", prefixes: []netip.Prefix{netip.MustParsePrefix("10.99.0.1/24")}, localVirtual: true},
		{name: "utun10", prefixes: []netip.Prefix{
			netip.MustParsePrefix("198.18.0.1/30"),
			netip.MustParsePrefix("fdfe:dcba:9876::1/126"),
		}},
	}
	var lookupCalls atomic.Int32
	mockHostNetworkWithDNS(t, localVirtualOnly, func(dst netip.Addr) (netip.Addr, bool) {
		return netip.MustParseAddr("192.168.1.20"), true
	}, func(host string, _, _ []string, _ bool) ([]netip.Addr, error) {
		lookupCalls.Add(1)
		return []netip.Addr{netip.MustParseAddr("100.78.102.7")}, nil
	})

	input := []byte(testDoHConfig + `proxies:
  - {name: n1, type: http, server: node1.example.com, port: 443}
  - {name: n2, type: http, server: node2.example.com, port: 443}
`)
	bound, err := BindInterface(input, "en0")
	if err != nil {
		t.Fatal(err)
	}
	if got := lookupCalls.Load(); got != 0 {
		t.Fatalf("expected 0 DoH lookups when only local virtual bridges / fake-IP TUN exist, got %d", got)
	}
	_, nodes := proxyMapByName(t, bound)
	for _, name := range []string{"n1", "n2"} {
		if got, has := nodes[name]["interface-name"]; has {
			t.Fatalf("%s unexpectedly bound to %v", name, got)
		}
	}
}

func TestPrefetchNodeHostsBoundsConcurrency(t *testing.T) {
	ifaces := []hostInterface{
		{name: "en0", prefixes: []netip.Prefix{netip.MustParsePrefix("192.168.1.20/24")}},
		{name: "utun4", prefixes: []netip.Prefix{netip.MustParsePrefix("100.64.9.10/32")}},
	}
	var active, maxActive atomic.Int32
	started := make(chan struct{}, 6)
	release := make(chan struct{})
	mockHostNetworkWithDNS(t, ifaces, func(dst netip.Addr) (netip.Addr, bool) {
		if tailscaleIPv4Prefix.Contains(dst) {
			return netip.MustParseAddr("100.64.9.10"), true
		}
		return netip.MustParseAddr("192.168.1.20"), true
	}, func(host string, _, _ []string, _ bool) ([]netip.Addr, error) {
		cur := active.Add(1)
		for {
			prev := maxActive.Load()
			if cur <= prev || maxActive.CompareAndSwap(prev, cur) {
				break
			}
		}
		started <- struct{}{}
		<-release
		active.Add(-1)
		return []netip.Addr{netip.MustParseAddr("100.78.102.7")}, nil
	})

	input := []byte(testDoHConfig + `proxies:
  - {name: n1, type: http, server: h1.internal.example.cn, port: 8080}
  - {name: n2, type: http, server: h2.internal.example.cn, port: 8080}
  - {name: n3, type: http, server: h3.internal.example.cn, port: 8080}
  - {name: n4, type: http, server: h4.internal.example.cn, port: 8080}
  - {name: n5, type: http, server: h5.internal.example.cn, port: 8080}
  - {name: n6, type: http, server: h6.internal.example.cn, port: 8080}
`)
	done := make(chan error, 1)
	go func() {
		_, err := BindInterface(input, "en0")
		done <- err
	}()
	for range serverDNSMaxConcurrency {
		<-started
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if peak := maxActive.Load(); peak < 2 || peak > serverDNSMaxConcurrency {
		t.Fatalf("expected concurrent DoH lookups between 2 and %d, got peak=%d", serverDNSMaxConcurrency, peak)
	}
}
