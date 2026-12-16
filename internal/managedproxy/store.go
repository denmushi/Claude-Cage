// Package managedproxy owns Cage's private proxy sources and generated core configuration.
package managedproxy

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/exitpolicy"
	"github.com/Lee-xeo/Claude-Cage/internal/host"
	"go.yaml.in/yaml/v3"
)

const Group = "CAGE"
const MaxImport = 8 << 20
const maxStoreSize = 32 << 20
const legacyDefaultPort = 17896

type Node struct {
	ID     string         `json:"id"`
	Name   string         `json:"name"`
	Type   string         `json:"type"`
	Config map[string]any `json:"config"`
	// Nil follows the current source. Never overwrite the imported option.
	RealityMLKEM *bool `json:"reality_mlkem,omitempty"`
}

func (n Node) SupportsRealityMLKEM() bool {
	options, _ := n.Config["reality-opts"].(map[string]any)
	key, _ := options["public-key"].(string)
	return n.Type == "vless" && key != ""
}

// A refresh preserves the choice only while the same source and named
// REALITY node exist. A removed node must not leave a preference behind.
func retainRealityOverrides(previous, next []Node) {
	overrides := make(map[string]*bool)
	for _, n := range previous {
		if n.RealityMLKEM != nil && n.SupportsRealityMLKEM() {
			overrides[n.ID] = n.RealityMLKEM
		}
	}
	for i := range next {
		if choice := overrides[next[i].ID]; choice != nil && next[i].SupportsRealityMLKEM() {
			next[i].RealityMLKEM = choice
		}
	}
}

type Source struct {
	ID        string                 `json:"id"`
	Name      string                 `json:"name"`
	URL       string                 `json:"url,omitempty"`
	Interval  int                    `json:"interval_hours"`
	Updated   time.Time              `json:"updated_at"`
	Attempted time.Time              `json:"attempted_at"`
	Error     string                 `json:"error,omitempty"`
	Usage     string                 `json:"usage,omitempty"`
	Nodes     []Node                 `json:"nodes"`
	Skipped   []NodeIssue            `json:"skipped,omitempty"`
	Relays    map[string]*RelayGroup `json:"relays,omitempty"`
	NodeDNS   []string               `json:"node_dns,omitempty"`
}
type Store struct {
	Version      int                          `json:"version"`
	Port         int                          `json:"port"`
	AutoPort     bool                         `json:"auto_port"`
	Auth         string                       `json:"auth"`
	Revision     string                       `json:"revision"`
	Selected     string                       `json:"selected"`
	Chain        []string                     `json:"chain,omitempty"`
	RouteHops    []RouteHop                   `json:"route_hops,omitempty"`
	Sources      []Source                     `json:"sources"`
	ExitPolicies map[string]exitpolicy.Policy `json:"exit_policies,omitempty"`
	// GuestDNS and BootstrapDNS copy the Cage DNS settings when a route is
	// applied, so a core restarted from this store keeps using them.
	GuestDNS     []string `json:"guest_dns,omitempty"`
	BootstrapDNS []string `json:"bootstrap_dns,omitempty"`

	validatePending bool
}

// NodeResolvers resolve proxy server names on the host network.
func (s Store) NodeResolvers() []string {
	if len(s.BootstrapDNS) > 0 {
		return append([]string(nil), s.BootstrapDNS...)
	}
	return BootstrapDNSURLs()
}

// CoreDNS is the DoH list the core resolves with through the selected route:
// the guest DNS endpoints copied when the route was applied.
func (s Store) CoreDNS() []string {
	if len(s.GuestDNS) == 0 {
		return []string{"https://1.1.1.1/dns-query"}
	}
	return append([]string(nil), s.GuestDNS...)
}

// coreNameservers are the core's own resolvers, queried through the selected
// route like guest DNS. They use the same endpoints as guest DNS.
func (s Store) coreNameservers() []string {
	list := s.CoreDNS()
	out := make([]string, 0, len(list))
	for _, endpoint := range list {
		out = append(out, endpoint+"#"+Group)
	}
	return out
}

func Token() string {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}
func Dir(profile string) string { return filepath.Join(profile, "proxy") }
func Socket(profile string) string {
	if runtime.GOOS == "windows" {
		if path, err := windowsSocket(profile, false); err == nil {
			return path
		}
		// No usable directory: starting the core reports WindowsSocket's cause.
		return filepath.Join(Dir(profile), "control.sock")
	}
	h := sha256.Sum256([]byte(filepath.Clean(profile)))
	return filepath.Join("/tmp", fmt.Sprintf("cage-proxy-%d-%x", os.Getuid(), h[:8]), "control.sock")
}

var windowsSockets sync.Map

// WindowsSocket is the core's control socket in a private ASCII directory
// outside AppData and Temp, where Windows AF_UNIX sockets could not be
// connected or removed (#484). The choice is stable for a profile. Starting
// the core creates the directory; other callers only look it up.
func WindowsSocket(profile string) (string, error) { return windowsSocket(profile, true) }

func windowsSocket(profile string, create bool) (string, error) {
	key := filepath.Clean(profile)
	if path, ok := windowsSockets.Load(key); ok && !create {
		return path.(string), nil
	}
	dir, err := host.PrivateSocketDir(key, len(`\proxy.sock`), create)
	if err != nil {
		return "", err
	}
	path := dir + `\proxy.sock`
	windowsSockets.Store(key, path)
	return path, nil
}

// legacyWindowsSocket is where versions before #484 placed the socket.
func legacyWindowsSocket(profile string) string {
	h := sha256.Sum256([]byte(filepath.Clean(profile)))
	return filepath.Join(os.TempDir(), fmt.Sprintf("cage-proxy-%x", h[:8]), "control.sock")
}
func Load(profile string) (Store, error) {
	b, missing, err := readStore(profile)
	if err != nil {
		return Store{}, err
	}
	return parseStore(b, missing)
}

// readStore returns the stored bytes; missing reports a store not yet created.
func readStore(profile string) (b []byte, missing bool, err error) {
	f, err := os.Open(filepath.Join(Dir(profile), "sources.json"))
	if os.IsNotExist(err) {
		return nil, true, nil
	}
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	b, err = io.ReadAll(io.LimitReader(f, maxStoreSize+1))
	return b, false, err
}

func parseStore(b []byte, missing bool) (Store, error) {
	if missing {
		return Store{Version: 1, Port: legacyDefaultPort, AutoPort: true, Auth: Token(), Sources: []Source{}}, nil
	}
	var record struct {
		Store
		AutoPort *bool `json:"auto_port"`
	}
	if len(b) > maxStoreSize || json.Unmarshal(b, &record) != nil || record.Version != 1 || record.Port < 1024 || record.Port > 65535 || len(record.Auth) != 48 {
		return record.Store, errors.New("Cage 代理配置无效，请恢复私有配置备份")
	}
	// A legacy profile with the former default keeps it while free. Newer
	// records distinguish a manual selection of the same number from auto.
	record.Store.AutoPort = record.Port == legacyDefaultPort
	if record.AutoPort != nil {
		record.Store.AutoPort = *record.AutoPort
	}
	return record.Store, nil
}
func Write(path string, data []byte) error {
	if err := host.EnsurePrivateDir(filepath.Dir(path)); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".proxy-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = host.ProtectFile(f.Name()); err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
func (s Store) Save(profile string) error {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	if len(b) > maxStoreSize {
		return errors.New("代理来源配置总大小超过 32 MiB，请减少来源或节点；原配置已保留")
	}
	return Write(filepath.Join(Dir(profile), "sources.json"), b)
}
func (s Store) Endpoint() string { return fmt.Sprintf("socks5://cage:%s@127.0.0.1:%d", s.Auth, s.Port) }
func (s Store) Find(id string) (Node, bool) {
	for _, src := range s.Sources {
		for _, n := range src.Nodes {
			if n.ID == id {
				return n, true
			}
		}
	}
	return Node{}, false
}
func (s Store) Count() int {
	n := 0
	for _, src := range s.Sources {
		n += len(src.Nodes)
	}
	return n
}
func (s *Store) Import(name, rawURL string, data []byte, id string, interval int, usage string) error {
	_, err := s.ImportWithPruned(name, rawURL, data, id, interval, usage)
	return err
}

// RouteRemovedError reports a refresh that leaves the applied route without
// one of its hops. The store is unchanged when it is returned.
type RouteRemovedError struct{ Message string }

func (e *RouteRemovedError) Error() string { return e.Message }

// ImportWithPruned imports or refreshes a source. When refreshing a source that
// supplies nodes for a custom auto-switch relay pool, removed candidates are
// pruned automatically as long as at least one usable candidate remains; the
// pruned count is returned so the caller can inform the user.
func (s *Store) ImportWithPruned(name, rawURL string, data []byte, id string, interval int, usage string) (int, error) {
	return s.importSource(name, rawURL, data, id, interval, usage, false)
}

// ImportDroppingRoute refreshes a source the user accepted to disconnect for.
// A route that loses a hop is cleared as a whole rather than shortened, so
// traffic never moves to another exit until the user applies one.
func (s *Store) ImportDroppingRoute(name, rawURL string, data []byte, id string, interval int, usage string) (int, error) {
	return s.importSource(name, rawURL, data, id, interval, usage, true)
}

func (s *Store) clearRoute() {
	s.Selected, s.Chain, s.RouteHops = "", nil, nil
}

func (s *Store) importSource(name, rawURL string, data []byte, id string, interval int, usage string, dropRoute bool) (int, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 100 {
		return 0, errors.New("请填写 1–100 字节的来源名称")
	}
	if interval < 0 || interval > 168 {
		return 0, errors.New("更新间隔应为 0–168 小时，0 表示手动更新")
	}
	if id == "" {
		id = Token()[:16]
	}
	relays := map[string]*RelayGroup{}
	nodes, skipped, err := parseSourceNodes(data, id, relays)
	if err != nil {
		return 0, err
	}
	nodeDNS, err := subscriptionNodeDNS(data)
	if err != nil {
		return 0, err
	}
	src := Source{ID: id, Name: name, URL: rawURL, Interval: interval, Updated: time.Now(), Attempted: time.Now(), Nodes: nodes, Usage: usage, Skipped: skipped, NodeDNS: nodeDNS, Relays: relays}
	for i := range s.Sources {
		if s.Sources[i].ID == id {
			retainRealityOverrides(s.Sources[i].Nodes, src.Nodes)
			if len(s.RouteHops) > 0 {
				nextHops, pruned, err := s.refreshRouteHopsForSource(i, src)
				var removed *RouteRemovedError
				if dropRoute && errors.As(err, &removed) {
					s.Sources[i] = src
					s.clearRoute()
					return 0, nil
				}
				if err != nil {
					return 0, err
				}
				s.Sources[i] = src
				s.RouteHops = nextHops
				return pruned, nil
			}
			// Refresh must retain every hop of the saved route, including legacy
			// node-level dialers. A partial import cannot shorten a working chain.
			route, routeErr := s.Route()
			if s.Selected != "" && routeErr != nil && !errors.Is(routeErr, ErrLocalProxyNode) {
				return 0, routeErr
			}
			available := make(map[string]bool, len(nodes))
			for _, n := range nodes {
				available[n.ID] = true
			}
			required := make(map[string]bool, len(route))
			for _, hop := range route {
				required[hop] = true
			}
			for _, old := range s.Sources[i].Nodes {
				if required[old.ID] && !available[old.ID] {
					if dropRoute {
						s.Sources[i] = src
						s.clearRoute()
						return 0, nil
					}
					reason := "节点未包含在更新中"
					for _, issue := range skipped {
						if issue.Name == old.Name {
							reason = issue.Reason
							break
						}
					}
					return 0, &RouteRemovedError{fmt.Sprintf("订阅更新移除或跳过了当前出口或中转节点 %q：%s；原配置已保留，请先应用其他节点再更新", old.Name, reason)}
				}
			}
			entry := s.Selected
			if len(s.Chain) > 0 {
				entry = s.Chain[0]
			}
			for _, n := range nodes {
				if n.ID == entry && n.NeedsRelay() {
					if !dropRoute {
						return 0, &RouteRemovedError{ErrRelayRequired.Error()}
					}
					s.clearRoute()
					break
				}
			}
			s.Sources[i] = src
			return 0, nil
		}
	}
	s.Sources = append(s.Sources, src)
	return 0, nil
}

func unsafeOption(v any) bool {
	switch x := v.(type) {
	case map[string]any:
		for k, v := range x {
			if unsafeField(k, v) {
				return true
			}
		}
	case map[any]any:
		// YAML maps with a non-string key can still contain core option keys.
		for k, v := range x {
			key, _ := k.(string)
			if unsafeField(key, v) {
				return true
			}
		}
	case []any:
		for _, v := range x {
			if unsafeOption(v) {
				return true
			}
		}
	}
	return false
}

func unsafeField(key string, value any) bool {
	key = optionKey(key)
	if strings.Contains(key, "path") && key != "path" {
		return true
	}
	switch key {
	case "ca", "certificate", "private-key", "interface-name", "routing-mark":
		return true
	}
	return unsafeOption(value)
}

// inlineWireGuardPrivateKey reports whether value is an inline WireGuard
// private key: exactly 32 bytes of canonical standard Base64. The bundled
// core decodes private-key with base64.StdEncoding and does not read a file.
// A path, a wrong length, or any other encoding fails that check. The shared
// unsafeField still treats every private-key as a file reference; import
// removes a validated top-level WireGuard key before that walk.
func inlineWireGuardPrivateKey(value any) bool {
	key, ok := value.(string)
	return ok && canonicalWireGuardPrivateKey(key)
}

func canonicalWireGuardPrivateKey(key string) bool {
	raw, err := base64.StdEncoding.DecodeString(key)
	if err != nil || len(raw) != 32 {
		return false
	}
	return base64.StdEncoding.EncodeToString(raw) == key
}

// Route returns the actual hops from entry to exit. Explicit UI chains override
// dialers at runtime without modifying subscription nodes or their credentials.
func (s Store) Route() ([]string, error) {
	return s.route(s.BlockedNodes())
}

func (s Store) route(blocked map[string]string) ([]string, error) {
	if len(s.RouteHops) == 0 {
		return s.routeLegacy(blocked)
	}
	hops, err := s.resolveRoute(blocked, 1)
	if err != nil {
		return nil, err
	}
	out := make([]string, len(hops))
	for i, hop := range hops {
		out[i] = hop.targetName()
	}
	return out, nil
}

func (s Store) routeLegacy(blocked map[string]string) ([]string, error) {
	if _, ok := s.Find(s.Selected); !ok {
		return nil, errors.New("请先选择有效的最终出口")
	}
	if len(s.Chain) > 0 {
		if s.Chain[len(s.Chain)-1] != s.Selected {
			return nil, errors.New("代理链与最终出口不一致，请重新配置代理")
		}
		seen := map[string]bool{}
		for i, id := range s.Chain {
			n, ok := s.Find(id)
			if !ok {
				return nil, errors.New("代理链中的节点已被移除，请重新选择；原配置已保留")
			}
			if i == 0 && n.NeedsRelay() {
				return nil, ErrRelayRequired
			}
			if seen[id] {
				return nil, errors.New("代理链不能重复使用同一个节点")
			}
			seen[id] = true
		}
		return s.checkRouteNodes(append([]string(nil), s.Chain...), blocked)
	}
	var reversed []string
	seen := map[string]bool{}
	for id := s.Selected; id != ""; {
		if id == pendingDialer {
			if s.validatePending {
				break
			}
			return nil, ErrRelayRequired
		}
		if relay := s.importedRelay(id); relay != nil {
			reversed = append(reversed, id)
			break
		}
		n, ok := s.Find(id)
		if !ok || seen[id] {
			return nil, errors.New("导入的代理链存在循环或缺失节点，请检查来源配置")
		}
		seen[id] = true
		reversed = append(reversed, id)
		id, _ = n.Config["dialer-proxy"].(string)
	}
	for i, j := 0, len(reversed)-1; i < j; i, j = i+1, j-1 {
		reversed[i], reversed[j] = reversed[j], reversed[i]
	}
	return s.checkRouteNodes(reversed, blocked)
}

// ForNodeValidation picks an exit in a temporary core configuration. A
// pending node keeps its rejecting dialer while Mihomo checks its parameters.
func (s Store) ForNodeValidation(id string) Store {
	s.Selected, s.Chain, s.RouteHops = id, nil, nil
	s.validatePending = true
	return s
}

func (s Store) Runtime(profile string) ([]byte, error) {
	return s.runtimeWithSocket(Socket(profile))
}

func (s Store) runtimeWithSocket(socketPath string) ([]byte, error) {
	blocked := s.BlockedNodes()
	hops, err := s.resolveRoute(blocked, 1)
	if err != nil {
		return nil, err
	}
	dialers := hopDialers(hops, len(s.RouteHops) > 0 || len(s.Chain) > 0)
	proxies := []map[string]any{}
	originals := map[string]map[string]any{}
	for _, src := range s.Sources {
		for _, n := range src.Nodes {
			if blocked[n.ID] != "" {
				continue
			}
			config := make(map[string]any, len(n.Config))
			maps.Copy(config, n.Config)
			if n.RealityMLKEM != nil && n.SupportsRealityMLKEM() {
				options := maps.Clone(config["reality-opts"].(map[string]any))
				options[RealityMLKEMOption] = *n.RealityMLKEM
				config["reality-opts"] = options
			}
			// Older stores may contain legacy headers accepted before normalization.
			if err := normalizeWebSocket(config); err != nil {
				return nil, fmt.Errorf("节点 %q：%w", n.Name, err)
			}
			originals[n.ID] = config
			if via, overridden := dialers[n.ID]; overridden {
				config = maps.Clone(config)
				delete(config, "dialer-proxy")
				if via != "" {
					config["dialer-proxy"] = via
				}
			}
			proxies = append(proxies, config)
		}
	}
	// Infrastructure DNS bootstraps only the core's server domains. Guest DNS
	// remains behind Cage Egress, and there is no host-system resolver fallback.
	// Top-level ipv6 (mihomo v1.19.33: resolver.DisableIPv6 = !ipv6, global to
	// the core) also makes every proxy server domain resolve AAAA and dial over
	// IPv6. It is enabled only when a node on the selected route uses a
	// literal IPv6 server address, so the core can dial that hop; other loaded
	// nodes never turn it on. dns.ipv6 only controls AAAA answers of the core's
	// own DNS listener (none is configured) and stays false. Cage Egress keeps
	// blocking all guest IPv6 and enforcing IPv4 exits.
	dns := map[string]any{"enable": true, "ipv6": false, "use-hosts": false, "use-system-hosts": false, "default-nameserver": s.NodeResolvers(), "proxy-server-nameserver": s.NodeResolvers(), "nameserver": s.coreNameservers()}
	policies, err := s.sourceDNSPolicies(blocked)
	if err != nil {
		return nil, err
	}
	if len(policies) > 0 {
		dns["proxy-server-nameserver-policy"] = policies
	}
	config := map[string]any{"mixed-port": s.Port, "bind-address": "127.0.0.1", "allow-lan": false, "skip-auth-prefixes": []string{}, "mode": "rule", "ipv6": resolvedRouteHasIPv6Server(hops, originals), "log-level": "warning", "find-process-mode": "off", "external-controller-unix": socketPath, "tun": map[string]any{"enable": false}, "dns": dns, "geo-auto-update": false, "profile": map[string]any{"store-selected": false}}
	// An explicit environment chain can override imported dialers. Named
	// account routes retain the node's imported chain, including dependent hops.
	targets := map[string]string{}
	var accountTarget func(string) string
	accountTarget = func(id string) string {
		if target, ok := targets[id]; ok {
			return target
		}
		targets[id] = id
		original := originals[id]
		parent, _ := original["dialer-proxy"].(string)
		via := parent
		if parent != "" {
			via = accountTarget(parent)
		}
		applied, overridden := dialers[id]
		if via != parent || overridden && applied != parent {
			clone := maps.Clone(original)
			name := "route-" + id
			clone["name"] = name
			if via != "" {
				clone["dialer-proxy"] = via
			}
			proxies = append(proxies, clone)
			targets[id] = name
		}
		return targets[id]
	}
	auth := []string{"cage:" + s.Auth}
	rules := []string{"IN-USER,cage," + Group}
	for _, src := range s.Sources {
		for _, n := range src.Nodes {
			if blocked[n.ID] != "" || n.NeedsRelay() {
				continue
			}
			user := nodeUser(n.ID)
			auth = append(auth, user+":"+s.nodePassword(n.ID))
			rules = append(rules, "IN-USER,"+user+","+accountTarget(n.ID))
		}
	}
	config["proxy-groups"] = s.relayProxyGroups(hops, blocked, accountTarget)
	config["proxies"] = proxies
	config["authentication"] = auth
	config["rules"] = append(rules, "MATCH,REJECT")
	// Measure a request on the established connection rather than folding
	// protocol and TLS setup into the node's displayed HTTP latency.
	config["unified-delay"] = true
	return yaml.Marshal(config)
}

func routeHasIPv6Server(route []string, nodes map[string]map[string]any) bool {
	for _, id := range route {
		for _, server := range nodeServers(nodes[id]) {
			server = strings.TrimSpace(server)
			if strings.HasPrefix(server, "[") && strings.HasSuffix(server, "]") {
				server = server[1 : len(server)-1]
			}
			if addr, err := netip.ParseAddr(server); err == nil && addr.Is6() && !addr.Is4In6() {
				return true
			}
		}
	}
	return false
}
