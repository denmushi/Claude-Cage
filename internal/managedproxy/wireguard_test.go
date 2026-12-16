package managedproxy

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

const (
	wireGuardExampleKey    = "+v/v/v/v/v/v/v/v/v/v/v/v/v/v/v/v/v/v/v/v/v8="
	wireGuardExamplePublic = "ERERERERERERERERERERERERERERERERERERERERERE="
)

func wireGuardKey(fill byte) string {
	return base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{fill}, 32))
}

func TestWireGuardImportPreservesInlineKeyUDPAndAmneziaOptions(t *testing.T) {
	profile := t.TempDir()
	s, err := Load(profile)
	if err != nil {
		t.Fatal(err)
	}
	const data = `proxies:
 - name: awg-example
   type: wireguard
   server: 203.0.113.10
   port: 51822
   ip: 10.67.0.4
   private-key: "` + wireGuardExampleKey + `"
   public-key: "` + wireGuardExamplePublic + `"
   udp: true
   mtu: 1420
   persistent-keepalive: 25
   allowed-ips: ["0.0.0.0/0"]
   amnezia-wg-option:
     jc: 4
     jmin: 40
     jmax: 70
     s1: 50
     s2: 60
     h1: "1"
     h2: "2"
     h3: "3"
     h4: "4"
 - {name: socks, type: socks5, server: 203.0.113.11, port: 1080, udp: true}
`
	if err := s.Import("awg", "", []byte(data), "awg", 0, ""); err != nil {
		t.Fatal(err)
	}
	if s.Count() != 2 || len(s.Sources[0].Skipped) != 0 {
		t.Fatalf("import skipped a wireguard node: %+v", s.Sources[0].Skipped)
	}
	var wg, socks Node
	for _, n := range s.Sources[0].Nodes {
		switch n.Name {
		case "awg-example":
			wg = n
		case "socks":
			socks = n
		}
	}
	if wg.Type != "wireguard" || wg.Config["private-key"] != wireGuardExampleKey || wg.Config["udp"] != true {
		t.Fatalf("wireguard node was not kept with its inline key and udp: %+v", wg.Config)
	}
	if socks.Type != "socks5" || socks.Config["udp"] != false {
		t.Fatalf("non-wireguard udp was not forced off: %+v", socks.Config)
	}
	wantAmnezia := map[string]any{"jc": 4, "jmin": 40, "jmax": 70, "s1": 50, "s2": 60, "h1": "1", "h2": "2", "h3": "3", "h4": "4"}
	if !reflect.DeepEqual(wg.Config["amnezia-wg-option"], wantAmnezia) {
		t.Fatalf("amnezia-wg-option changed: %#v", wg.Config["amnezia-wg-option"])
	}
	s.Selected = wg.ID
	runtime, err := s.Runtime(profile)
	if err != nil {
		t.Fatal(err)
	}
	var generated struct {
		Proxies []map[string]any `yaml:"proxies"`
	}
	if err := yaml.Unmarshal(runtime, &generated); err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	for _, p := range generated.Proxies {
		if p["type"] == "wireguard" {
			got = p
		}
	}
	if got == nil {
		t.Fatal("runtime dropped the wireguard node")
	}
	if got["udp"] != true || got["private-key"] != wireGuardExampleKey || !reflect.DeepEqual(got["amnezia-wg-option"], wantAmnezia) {
		t.Fatalf("runtime did not pass the wireguard fields to the core: %#v", got)
	}
}

func TestWireGuardUDPStaysOnOnlyForExplicitTrue(t *testing.T) {
	key := wireGuardKey(1)
	data := `proxies:
 - {name: on, type: wireguard, server: 203.0.113.10, port: 51820, ip: 10.0.0.2, private-key: "` + key + `", udp: true}
 - {name: off, type: wireguard, server: 203.0.113.11, port: 51820, ip: 10.0.0.3, private-key: "` + key + `", udp: false}
 - {name: omit, type: wireguard, server: 203.0.113.12, port: 51820, ip: 10.0.0.4, private-key: "` + key + `"}
 - {name: upper, type: wireguard, server: 203.0.113.13, port: 51820, ip: 10.0.0.5, private-key: "` + key + `", UDP: true}
 - {name: http, type: http, server: 203.0.113.14, port: 8080, udp: true}
 - {name: vless, type: vless, server: 203.0.113.15, port: 443, uuid: 00000000-0000-4000-8000-000000000000, udp: true}
`
	s, _ := Load(t.TempDir())
	if err := s.Import("udp", "", []byte(data), "udp", 0, ""); err != nil || s.Count() != 6 {
		t.Fatalf("count=%d err=%v skipped=%+v", s.Count(), err, s.Sources[0].Skipped)
	}
	want := map[string]any{"on": true, "off": false, "omit": false, "upper": true, "http": false, "vless": false}
	for _, n := range s.Sources[0].Nodes {
		if n.Config["udp"] != want[n.Name] || n.Config["UDP"] != nil {
			t.Fatalf("%s udp=%v UDP=%v, want %v", n.Name, n.Config["udp"], n.Config["UDP"], want[n.Name])
		}
	}
}

func TestUnsafeFieldRejectsEveryPrivateKey(t *testing.T) {
	key := wireGuardExampleKey
	leading := wireGuardKey(0xFF)
	if !strings.HasPrefix(leading, "/") || !inlineWireGuardPrivateKey(key) || !inlineWireGuardPrivateKey(leading) {
		t.Fatal("canonical 32-byte key was rejected")
	}
	// The shared check stays closed. Import accepts a WireGuard key only after
	// removing that one field from the map unsafeField walks.
	for _, value := range []any{
		key,
		leading,
		"/etc/wireguard/private.key",
		"./private.key",
		"~/wg.key",
		`C:\keys\wg.key`,
		"keys/wg",
		"id_rsa",
		"private.key",
		base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0}, 31)),
		base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0}, 33)),
		base64.RawStdEncoding.EncodeToString(bytes.Repeat([]byte{0}, 32)),
		strings.NewReplacer("+", "-", "/", "_").Replace(key),
		" " + key,
		"",
		map[string]any{"path": "/tmp/k"},
	} {
		if !unsafeField("private-key", value) || !unsafeField("PRIVATE_KEY", value) {
			t.Fatalf("shared check accepted private-key %#v", value)
		}
	}
	if inlineWireGuardPrivateKey("/etc/wireguard/private.key") || inlineWireGuardPrivateKey("id_rsa") || inlineWireGuardPrivateKey(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0}, 16))) {
		t.Fatal("path or wrong-length value passed the WireGuard key check")
	}
	if !unsafeField("ca", key) || !unsafeField("certificate", key) || !unsafeField("interface-name", "en0") {
		t.Fatal("non-key file reference was accepted")
	}
}

func TestWireGuardImportRejectsPathAndWrongLengthKeys(t *testing.T) {
	key := wireGuardKey(5)
	short := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0}, 16))
	nodes := []struct {
		name, fields, reason string
	}{
		{"path", `private-key: /etc/wireguard/private.key`, "32 字节标准 Base64"},
		{"relative", `private-key: ./private.key`, "32 字节标准 Base64"},
		{"home", `private-key: ~/wg.key`, "32 字节标准 Base64"},
		{"windows", `private-key: 'C:\keys\wg.key'`, "32 字节标准 Base64"},
		{"nested-file", `private-key: {path: /tmp/wg.key}`, "32 字节标准 Base64"},
		{"short", `private-key: "` + short + `"`, "32 字节标准 Base64"},
		{"missing", `public-key: "` + wireGuardExamplePublic + `"`, "32 字节标准 Base64"},
		{"duplicate", `private-key: "` + key + `", PRIVATE_KEY: "` + key + `"`, "重复写法"},
		{"iface", `private-key: "` + key + `", interface-name: wg0`, "本机文件"},
		{"nested", `private-key: "` + key + `", extra: {private-key: /tmp/other.key}`, "本机文件"},
	}
	for _, tc := range nodes {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := Load(t.TempDir())
			data := `proxies:
 - {name: good, type: http, server: 203.0.113.10, port: 8080}
 - {name: bad, type: wireguard, server: 203.0.113.11, port: 51820, ip: 10.0.0.2, ` + tc.fields + `}
`
			if err := s.Import("wg", "", []byte(data), "wg", 0, ""); err != nil || s.Count() != 1 || s.Sources[0].Nodes[0].Name != "good" {
				t.Fatalf("count=%d err=%v", s.Count(), err)
			}
			if len(s.Sources[0].Skipped) != 1 || !strings.Contains(s.Sources[0].Skipped[0].Reason, tc.reason) {
				t.Fatalf("reason=%q, want %q", s.Sources[0].Skipped[0].Reason, tc.reason)
			}
			report, _ := json.Marshal(s.Sources[0].Skipped)
			for _, secret := range []string{key, short, "/etc/wireguard", "/tmp/", `C:\keys`, "wg0"} {
				if strings.Contains(string(report), secret) {
					t.Fatalf("diagnosis leaked %q", secret)
				}
			}
		})
	}
}

func TestInlineWireGuardKeyStaysRejectedOnOtherProtocols(t *testing.T) {
	key := strconv.Quote(wireGuardKey(7))
	for _, node := range []string{
		`proxies: [{name: test, type: http, server: example.com, port: 80, private-key: ` + key + `}]`,
		`proxies: [{name: test, type: vmess, server: example.com, port: 443, uuid: 00000000-0000-4000-8000-000000000000, private-key: ` + key + `}]`,
		`proxies: [{name: test, type: ssh, server: example.com, port: 22, username: root, private-key: ` + key + `}]`,
	} {
		if _, err := Parse([]byte(node), "test"); err == nil {
			t.Fatalf("private-key accepted outside a wireguard node: %s", node)
		}
	}
	s, _ := Load(t.TempDir())
	data := `proxies:
 - {name: spelled, type: wireguard, server: 203.0.113.16, port: 51820, ip: 10.0.0.6, Private_Key: ` + key + `, udp: true}
`
	if err := s.Import("spelled", "", []byte(data), "spelled", 0, ""); err != nil || s.Count() != 1 {
		t.Fatal(err)
	}
	got := s.Sources[0].Nodes[0].Config
	if got["private-key"] != wireGuardKey(7) || got["Private_Key"] != nil || got["udp"] != true {
		t.Fatalf("private-key spelling was not canonicalized: %#v", got)
	}
}

func TestWireGuardPeersValidationDNSAndIPv6(t *testing.T) {
	key := wireGuardExampleKey
	pub := wireGuardExamplePublic

	t.Run("rejects local peer server on import and in store", func(t *testing.T) {
		s, _ := Load(t.TempDir())
		data := `proxies:
 - name: wg-local-peer
   type: wireguard
   server: 203.0.113.10
   port: 51820
   ip: 10.0.0.2
   private-key: "` + key + `"
   udp: true
   peers:
     - server: 127.0.0.1
       port: 51820
       public-key: "` + pub + `"
`
		if err := s.Import("wg", "", []byte(data), "wg", 0, ""); err != ErrLocalProxyNode {
			t.Fatalf("expected ErrLocalProxyNode, got %v", err)
		}
		// Existing stored node carrying a local peer must also be flagged by BlockedNodes.
		s.Sources = []Source{{
			ID: "saved",
			Nodes: []Node{{
				ID:   "wg-node",
				Name: "wg-node",
				Type: "wireguard",
				Config: map[string]any{
					"type":   "wireguard",
					"server": "203.0.113.10",
					"peers":  []any{map[string]any{"server": "127.0.0.1"}},
				},
			}},
		}}
		if blocked := s.BlockedNodes(); blocked["wg-node"] == "" {
			t.Fatal("BlockedNodes missed local WireGuard peer server")
		}
	})

	t.Run("accepts peer-only endpoints and sets ipv6 and node DNS policies", func(t *testing.T) {
		profile := t.TempDir()
		s, err := Load(profile)
		if err != nil {
			t.Fatal(err)
		}
		const data = `proxies:
 - name: wg-multi-peer
   type: wireguard
   ip: 10.0.0.3
   private-key: "` + wireGuardExampleKey + `"
   udp: true
   peers:
     - server: peer-v4.example.com
       port: 51820
       public-key: "` + wireGuardExamplePublic + `"
       allowed-ips: ["0.0.0.0/1"]
     - server: "2001:db8::1"
       port: 51820
       public-key: "IiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiI="
       allowed-ips: ["128.0.0.0/1"]
`
		if err := s.Import("wg", "", []byte(data), "wg", 0, ""); err != nil {
			t.Fatalf("peer-only wireguard import failed: %v", err)
		}
		s.Sources[0].NodeDNS = []string{"https://1.1.1.1/dns-query"}
		s.Selected = s.Sources[0].Nodes[0].ID
		runtimeYAML, err := s.Runtime(profile)
		if err != nil {
			t.Fatalf("Runtime failed: %v", err)
		}
		var cfg struct {
			IPv6 bool `yaml:"ipv6"`
			DNS  struct {
				Policy map[string][]string `yaml:"proxy-server-nameserver-policy"`
			} `yaml:"dns"`
		}
		if err := yaml.Unmarshal(runtimeYAML, &cfg); err != nil {
			t.Fatal(err)
		}
		if core := findTestMihomo(t); core != "" {
			path := filepath.Join(profile, "runtime.yaml")
			if err := os.WriteFile(path, runtimeYAML, 0600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(t.Context(), core, "-t", "-d", profile, "-f", path)
			cmd.Env = coreEnvironment(profile)
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("Mihomo rejected peer-only node: %v, %s", err, output)
			}
		}
		if !cfg.IPv6 {
			t.Fatal("expected ipv6=true when WireGuard peer uses literal IPv6 server")
		}
		if len(cfg.DNS.Policy["peer-v4.example.com"]) != 1 {
			t.Fatalf("expected peer domain in proxy-server-nameserver-policy, got %#v", cfg.DNS.Policy)
		}
	})

	t.Run("accepts null peers and trims peer server whitespace", func(t *testing.T) {
		profile := t.TempDir()
		s, err := Load(profile)
		if err != nil {
			t.Fatal(err)
		}
		const data = `proxies:
 - name: wg-null-peers
   type: wireguard
   server: 203.0.113.10
   port: 51820
   ip: 10.0.0.4
   private-key: "` + wireGuardExampleKey + `"
   udp: true
   peers: null
 - name: wg-padded-peer
   type: wireguard
   ip: 10.0.0.5
   private-key: "` + wireGuardExampleKey + `"
   udp: true
   peers:
     - server: "  trimmed-peer.example.com  "
       port: 51820
       public-key: "` + wireGuardExamplePublic + `"
`
		if err := s.Import("wg", "", []byte(data), "wg", 0, ""); err != nil {
			t.Fatalf("import failed: %v", err)
		}
		if len(s.Sources[0].Nodes) != 2 {
			t.Fatalf("expected 2 imported nodes, got %d (%+v)", len(s.Sources[0].Nodes), s.Sources[0].Skipped)
		}
		s.Sources[0].NodeDNS = []string{"https://1.1.1.1/dns-query"}
		s.Selected = s.Sources[0].Nodes[1].ID
		runtimeYAML, err := s.Runtime(profile)
		if err != nil {
			t.Fatalf("Runtime failed for trimmed peer: %v", err)
		}
		var cfg struct {
			DNS struct {
				Policy map[string][]string `yaml:"proxy-server-nameserver-policy"`
			} `yaml:"dns"`
		}
		if err := yaml.Unmarshal(runtimeYAML, &cfg); err != nil {
			t.Fatal(err)
		}
		if len(cfg.DNS.Policy["trimmed-peer.example.com"]) != 1 {
			t.Fatalf("expected trimmed peer in DNS policy, got %#v", cfg.DNS.Policy)
		}
	})

	t.Run("routes peers in BindInterface, BoundInterface, BindingMatches and readDialRoute", func(t *testing.T) {
		ifaces := []hostInterface{
			{name: "WLAN", prefixes: []netip.Prefix{netip.MustParsePrefix("192.168.1.50/24")}},
			{name: "Tailscale", prefixes: []netip.Prefix{netip.MustParsePrefix("100.100.1.5/32")}},
		}
		mockHostNetwork(t, ifaces, func(dst netip.Addr) (netip.Addr, bool) {
			if tailscaleIPv4Prefix.Contains(dst) {
				return netip.MustParseAddr("100.100.1.5"), true
			}
			return netip.MustParseAddr("192.168.1.50"), true
		})

		raw := []byte(`interface-name: WLAN
proxies:
  - name: wg-ts-peer
    type: wireguard
    ip: 10.0.0.6
    private-key: "` + key + `"
    udp: true
    peers:
      - server: 100.88.2.4
        port: 51820
        public-key: "` + pub + `"
proxy-groups:
  - name: ` + Group + `
    type: select
    proxies:
      - wg-ts-peer
`)
		bound, err := BindInterface(raw, "WLAN")
		if err != nil {
			t.Fatalf("BindInterface failed: %v", err)
		}
		_, nodes := proxyMapByName(t, bound)
		if nodes["wg-ts-peer"]["interface-name"] != "Tailscale" {
			t.Fatalf("wg-ts-peer interface-name = %v, want Tailscale", nodes["wg-ts-peer"]["interface-name"])
		}

		runtimePath := filepath.Join(t.TempDir(), "runtime.yaml")
		if err := os.WriteFile(runtimePath, bound, 0o600); err != nil {
			t.Fatal(err)
		}
		iface, err := BoundInterface(runtimePath)
		if err != nil || iface != "WLAN" {
			t.Fatalf("BoundInterface = (%q, %v), want (WLAN, nil)", iface, err)
		}
		if !BindingMatches(runtimePath, "WLAN") {
			t.Fatal("BindingMatches returned false for matching WireGuard peer binding")
		}
		route := readDialRoute(runtimePath)
		if !reflect.DeepEqual(route.hops, [][]string{{"100.88.2.4:51820"}}) {
			t.Fatalf("readDialRoute hops = %#v, want [[100.88.2.4:51820]]", route.hops)
		}

		localPath := filepath.Join(t.TempDir(), "local-peer.yaml")
		localRuntime := strings.ReplaceAll(string(bound), "100.88.2.4", "127.0.0.1")
		if err := os.WriteFile(localPath, []byte(localRuntime), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := BoundInterface(localPath); err != ErrLocalProxyNode {
			t.Fatalf("BoundInterface on local peer = %v, want ErrLocalProxyNode", err)
		}
		if BindingMatches(localPath, "WLAN") {
			t.Fatal("BindingMatches must fail for local WireGuard peer")
		}
	})
}

func TestWireGuardPeerBindingRequiresOneCommonInterface(t *testing.T) {
	ifaces := []hostInterface{
		{name: "WLAN", prefixes: []netip.Prefix{netip.MustParsePrefix("192.168.1.50/24")}},
		{name: "LAN", prefixes: []netip.Prefix{netip.MustParsePrefix("192.168.5.1/24")}},
		{name: "Tailscale", prefixes: []netip.Prefix{netip.MustParsePrefix("100.100.1.5/32")}},
	}
	mockHostNetwork(t, ifaces, func(dst netip.Addr) (netip.Addr, bool) {
		if tailscaleIPv4Prefix.Contains(dst) {
			return netip.MustParseAddr("100.100.1.5"), true
		}
		return netip.MustParseAddr("192.168.5.1"), true
	})
	for _, tc := range []struct{ first, second, want string }{
		{"100.88.2.4", "100.88.2.5", "Tailscale"},
		{"100.88.2.4", "203.0.113.9", "WLAN"},
		{"203.0.113.9", "100.88.2.4", "WLAN"},
		{"192.168.5.6", "100.88.2.4", "WLAN"},
		{"203.0.113.9", "203.0.113.10", "WLAN"},
	} {
		t.Run(tc.first+"-"+tc.second, func(t *testing.T) {
			data := []byte("proxies:\n  - name: wg\n    type: wireguard\n    interface-name: stale\n    server: 192.168.5.9\n    port: 1234\n    peers:\n      - {server: " + tc.first + ", port: 51820}\n      - {server: " + tc.second + ", port: 51821}\nproxy-groups:\n  - {name: " + Group + ", proxies: [wg]}\n")
			bound, err := BindInterface(data, "WLAN")
			if err != nil {
				t.Fatal(err)
			}
			config, nodes := proxyMapByName(t, bound)
			if got := nodes["wg"]["interface-name"]; got != tc.want {
				t.Errorf("got %v, want %v", got, tc.want)
			}
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, bound, 0600); err != nil {
				t.Fatal(err)
			}
			if !BindingMatches(path, "WLAN") {
				t.Error("fresh binding was classified as stale")
			}
			nodes["wg"]["interface-name"] = "stale"
			stale, err := yaml.Marshal(config)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, stale, 0600); err != nil {
				t.Fatal(err)
			}
			if BindingMatches(path, "WLAN") {
				t.Error("reused stale WireGuard interface")
			}
			if got := readDialRoute(path).hops; !reflect.DeepEqual(got, [][]string{{tc.first + ":51820", tc.second + ":51821"}}) {
				t.Errorf("wrong dialed addresses %v", got)
			}
		})
	}
}

func TestWireGuardPeersReplaceOnlyDialedServer(t *testing.T) {
	cfg := map[string]any{"type": "wireguard", "server": "2001:db8::5", "peers": []any{map[string]any{"server": "203.0.113.5"}}}
	if routeHasIPv6Server([]string{"wg"}, map[string]map[string]any{"wg": cfg}) {
		t.Error("unused top-level server activated IPv6")
	}
	profile := t.TempDir()
	s, _ := Load(profile)
	cfg["server"] = "unused.example.org"
	s.Sources = []Source{{ID: "wg", NodeDNS: []string{"https://1.1.1.1/dns-query"}, Nodes: []Node{{Type: "wireguard", ID: "wg", Config: cfg}}}}
	if policies, err := s.sourceDNSPolicies(nil); err != nil || len(policies) != 0 {
		t.Errorf("unused top-level host generated a DNS policy: %v, %v", policies, err)
	}
	cfg["server"] = "127.0.0.1"
	if s.BlockedNodes()["wg"] == "" {
		t.Fatal("local top-level server was not blocked")
	}
	cfg["server"] = "203.0.113.7"
	delete(cfg, "peers")
	cfg["Peers"] = []any{map[string]any{"Server": "127.0.0.1"}}
	if err := s.Save(profile); err != nil {
		t.Fatal(err)
	}
	s, err := Load(profile)
	if err != nil || s.BlockedNodes()["wg"] == "" {
		t.Errorf("legacy peer spelling was not blocked: %v", err)
	}
	path := filepath.Join(profile, "legacy.yaml")
	if err := os.WriteFile(path, []byte("interface-name: LAN\nproxies: [{type: wireguard, server: 203.0.113.7, Peers: [{Server: 127.0.0.1}]}]"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := BoundInterface(path); err != ErrLocalProxyNode || BindingMatches(path, "LAN") {
		t.Errorf("legacy runtime peer was not blocked: %v", err)
	}
}
