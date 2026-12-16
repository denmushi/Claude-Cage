package managedproxy

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
	"golang.org/x/net/http/httpguts"
)

// NodeIssue contains display metadata only, never node credentials or field values.
type NodeIssue struct {
	Index  int    `json:"index"`
	Name   string `json:"name,omitempty"`
	Type   string `json:"type,omitempty"`
	Reason string `json:"reason"`
}

// clientOnlyTypes are node types that only a client's own modified core
// understands. The bundled Mihomo cannot parse them, so the skip reason names
// the client and the migration path instead of a generic unsupported protocol.
var clientOnlyTypes = map[string]string{
	"ninja": "Clash Verge Ninja 专用的 ninja 协议，Cage 随附的标准 Mihomo 核心无法解析，请向服务商获取同一出口的标准 Mihomo 节点后重新导入",
	"nexo":  "Clash Neo 专用的 nexo 协议，Cage 随附的标准 Mihomo 核心无法解析，请向服务商获取同一出口的标准 Mihomo 节点后重新导入",
}

// unsupportedCoreTypes are standard Mihomo types that Cage deliberately does
// not import. masque needs an inline ECDSA private-key, which the import
// boundary rejects as a possible local file reference, and runs its own
// userspace network stack.
var unsupportedCoreTypes = map[string]string{
	"masque": "MASQUE 节点暂不支持：Cage 目前不能导入 masque 协议节点，请向服务商获取同一出口的其他协议节点后重新导入",
}

// Parse enforces Cage's import boundaries. Call Validate before committing a
// candidate source; protocol parameters are interpreted by the bundled core.
// Store.Import also retains skipped-node details.
func Parse(data []byte, sourceID string) ([]Node, error) {
	nodes, _, err := parseNodes(data, sourceID)
	return nodes, err
}

// Node import keeps remote files from changing listeners, routes, or file paths.
// Store.Import separately adopts the bounded source-specific node resolver list.
func parseNodes(data []byte, sourceID string) ([]Node, []NodeIssue, error) {
	return parseSourceNodes(data, sourceID, map[string]*RelayGroup{})
}

func parseSourceNodes(data []byte, sourceID string, relays map[string]*RelayGroup) ([]Node, []NodeIssue, error) {
	if len(data) == 0 || len(data) > MaxImport {
		return nil, nil, errors.New("配置为空或超过 8 MiB")
	}
	var input struct {
		Proxies   []map[string]any `yaml:"proxies"`
		Payload   []map[string]any `yaml:"payload"`
		Groups    []map[string]any `yaml:"proxy-groups"`
		Providers yaml.Node        `yaml:"proxy-providers"`
	}
	yamlErr := UnmarshalClashConfig(data, &input)
	var proxies []map[string]any
	var presetReasons []string
	if yamlErr == nil {
		proxies = input.Proxies
		if len(proxies) == 0 {
			proxies = input.Payload
		}
		inline, inlineReasons := inlineProviderNodes(&input.Providers)
		presetReasons = make([]string, len(proxies), len(proxies)+len(inline))
		proxies = append(proxies, inline...)
		presetReasons = append(presetReasons, inlineReasons...)
	}
	if len(proxies) == 0 {
		// Share-link lists, plain or Base64, are a YAML scalar or an error.
		if links, reasons, ok := shareLinkNodes(data); ok {
			proxies, presetReasons, input.Groups = links, reasons, nil
		} else if yamlErr != nil {
			return nil, nil, errors.New("无法读取订阅内容：需要 Clash/Mihomo YAML、分享链接列表或其 Base64 编码")
		}
	}
	if len(proxies) == 0 || len(proxies) > 3000 {
		return nil, nil, errors.New("配置需要包含 1–3000 个 proxies 节点；仅含远程 provider 的配置请改为导入节点订阅链接")
	}
	types := map[string]bool{}
	// wireguard, including amnezia-wg-option, is parsed by the bundled core.
	// Surge's [WireGuard] section stays unsupported until that segment can be
	// converted into one of these inline nodes.
	for _, k := range strings.Fields("http socks5 ss ssr vmess vless trojan hysteria hysteria2 tuic anytls mieru ssh wireguard") {
		types[k] = true
	}
	counts := map[string]int{}
	keyErrors := make([]error, len(proxies))
	for i, p := range proxies {
		// Canonicalize only fields Cage reads or rewrites. Protocol parameters
		// and opaque maps such as HTTP headers belong to the bundled core.
		keyErrors[i] = normalizeImportKeys(p, "name", "type", "server", "port", "udp", "dialer-proxy")
		name, _ := p["name"].(string)
		counts[name]++
	}
	local := newLocalServers()
	localCount := 0
	issues := make([]NodeIssue, len(proxies))
	names := map[string]string{}
	indexes := map[string]int{}
	candidates := make([]Node, 0, len(proxies))
	for i, p := range proxies {
		name, _ := p["name"].(string)
		typ, _ := p["type"].(string)
		server, _ := p["server"].(string)
		notice := subscriptionNoticeLabel(name, server, p)
		var peerErr error
		if notice == "" && presetReasons[i] == "" && keyErrors[i] == nil {
			peerErr = normalizeWireGuardPeers(typ, p)
		}
		servers := nodeServers(p)
		issue := NodeIssue{Index: i + 1}
		if notice != "" {
			issue.Name = notice // Do not copy a subscription URL or token from the notice.
		} else if len(name) <= 240 {
			issue.Name = name
		}
		if types[typ] {
			issue.Type = typ
		}
		switch {
		case presetReasons[i] != "":
			issue.Reason = presetReasons[i]
		case keyErrors[i] != nil:
			issue.Reason = keyErrors[i].Error()
		case notice != "":
			issue.Reason = "订阅信息占位节点"
		case strings.TrimSpace(name) == "" || len(name) > 240:
			issue.Reason = "节点名称为空或过长"
		case counts[name] > 1:
			issue.Reason = "节点名称重复，无法确定代理链引用"
		case !types[typ]:
			issue.Reason = "节点协议暂不支持"
			// A known client-only type is a fixed name, safe to report.
			if known := strings.ToLower(typ); clientOnlyTypes[known] != "" {
				issue.Type, issue.Reason = known, clientOnlyTypes[known]
			} else if unsupportedCoreTypes[known] != "" {
				issue.Type, issue.Reason = known, unsupportedCoreTypes[known]
			}
		case peerErr != nil:
			issue.Reason = peerErr.Error()
		case len(server) > 253 || len(servers) == 0 || (typ != "wireguard" && server == ""):
			issue.Reason = "节点服务器缺失或过长"
		default:
			if err := normalizeProxyUserID(p); err != nil {
				issue.Reason = err.Error()
			} else if err := normalizeWebSocket(p); err != nil {
				issue.Reason = err.Error()
			} else if typ == "ssh" && sshPrivateKeyPath(p) {
				issue.Reason = "SSH 节点的 private-key 必须直接填写私钥内容，不能引用本机文件"
			} else if err := normalizeWireGuardPrivateKey(typ, p); err != nil {
				issue.Reason = err.Error()
			} else if unsafeOption(withoutProtocolPrivateKey(typ, p)) {
				issue.Reason = "节点不能引用本机文件、网络接口或额外路由"
			} else if err := checkECHOptions(p); err != nil {
				issue.Reason = err.Error()
			} else if typ == "hysteria2" {
				if err := normalizeHysteria2(p); err != nil {
					issue.Reason = err.Error()
				}
			}
			defaultRealityFingerprint(p)
		}
		if issue.Reason == "" {
			// Check local addresses after IDNA conversion. Keep checking an
			// inactive WireGuard top-level address as well as all its peers.
			if err := normalizeImportedEndpoints(p); err != nil {
				issue.Reason = err.Error()
			} else if local.containsNode(server, nodeServers(p)) {
				localCount++
				issue.Reason = ErrLocalProxyNode.Error()
			}
		}
		issues[i] = issue
		if issue.Reason != "" {
			continue
		}
		h := sha256.Sum256([]byte(sourceID + "\x00" + name))
		id := hex.EncodeToString(h[:12])
		names[name], indexes[id] = id, i
		candidates = append(candidates, Node{ID: id, Name: name, Type: typ, Config: p})
	}
	// Only direct candidates can form one automatic hop. Flattening a
	// candidate's own dialer would change the path to the exit.
	direct := map[string]bool{}
	for _, n := range candidates {
		_, chained := n.Config["dialer-proxy"]
		direct[n.ID] = !chained
	}
	groups := importDialerGroups(input.Groups, sourceID, names, direct, relays)
	byID := map[string]Node{}
	for _, n := range candidates {
		p := n.Config
		// udp selects forwarding inside the core. WireGuard's handshake is UDP,
		// so an explicit true on that type is kept. Every other protocol stays
		// TCP-only. Guest public UDP is still blocked by the gate.
		if n.Type != "wireguard" || p["udp"] != true {
			p["udp"] = false
		}
		p["name"] = n.ID
		if v, exists := p["dialer-proxy"]; exists {
			name, _ := v.(string)
			target := names[name]
			if target == "" {
				target = groups[name]
			}
			if target == "" {
				issues[indexes[n.ID]].Reason = "代理链必须引用同一来源中成功导入的具体节点，不能引用 DIRECT 或选择分组"
			} else {
				p["dialer-proxy"] = target
			}
		}
		byID[n.ID] = n
	}
	// Resolve every dependency before retaining nodes. Dropping a failed dialer
	// would silently remove a transit hop; its dependents must be skipped too.
	state := map[string]int{}
	var usable func(string) bool
	usable = func(id string) bool {
		i := indexes[id]
		if issues[i].Reason != "" {
			return false
		}
		if state[id] == 2 {
			return true
		}
		if state[id] == 1 {
			issues[i].Reason = "代理链存在循环"
			return false
		}
		state[id] = 1
		target, _ := byID[id].Config["dialer-proxy"].(string)
		if parent, ok := byID[target]; ok {
			if !usable(target) {
				if issues[i].Reason == "" {
					issues[i].Reason = "代理链依赖的中转节点不可用或存在循环"
				}
				return false
			}
			if parent.NeedsRelay() {
				byID[id].Config["dialer-proxy"] = pendingDialer
			}
		}
		state[id] = 2
		return true
	}
	out := make([]Node, 0, len(candidates))
	for _, n := range candidates {
		if usable(n.ID) {
			out = append(out, n)
		}
	}
	skipped := []NodeIssue{}
	for _, issue := range issues {
		if issue.Reason != "" {
			skipped = append(skipped, issue)
		}
	}
	if len(out) == 0 {
		if localCount == len(proxies) {
			return nil, skipped, ErrLocalProxyNode
		}
		var details []string
		for _, issue := range skipped[:min(3, len(skipped))] {
			details = append(details, fmt.Sprintf("第 %d 个节点 %q：%s", issue.Index, issue.Name, issue.Reason))
		}
		return nil, skipped, fmt.Errorf("没有可导入的节点，已跳过 %d 个；%s", len(skipped), strings.Join(details, "；"))
	}
	used := map[string]bool{}
	for _, n := range out {
		via, _ := n.Config["dialer-proxy"].(string)
		used[via] = true
	}
	for id := range relays {
		if !used[id] {
			delete(relays, id)
		}
	}
	return out, skipped, nil
}

// defaultRealityFingerprint gives a REALITY node without client-fingerprint
// the Chrome ClientHello. The core otherwise sends Go's own ClientHello, which
// REALITY servers accept but never forward data for (#1260). Shadowrocket,
// Surge and Xray clients send a browser fingerprint by default, so their
// exports omit it. Every import path ends here, so the default is set once.
func defaultRealityFingerprint(p map[string]any) {
	if _, reality := p["reality-opts"]; !reality {
		return
	}
	if fp, _ := p["client-fingerprint"].(string); fp == "" {
		p["client-fingerprint"] = "chrome"
	}
}

// A pending node retains an explicit rejecting dialer in every generated
// config, including account routes and configurations read by older clients.
const pendingDialer = "REJECT"

var ErrRelayRequired = errors.New("请在代理链中为此节点配置中转")

func (n Node) NeedsRelay() bool { return n.Config["dialer-proxy"] == pendingDialer }

// importDialerGroups resolves singleton wrappers and the two automatic group
// strategies supported by Cage. Never forward provider URLs or probe options.
func importDialerGroups(groups []map[string]any, sourceID string, names map[string]string, direct map[string]bool, relays map[string]*RelayGroup) map[string]string {
	resolved := map[string]string{}
	aliases := map[string]string{}
	seen := map[string]bool{}
	for _, g := range groups {
		name, _ := g["name"].(string)
		if name == "" {
			continue
		}
		if seen[name] {
			delete(aliases, name)
			resolved[name] = ""
			continue
		}
		seen[name] = true
		raw, _ := g["proxies"].([]any)
		dynamic := false
		for key := range g {
			switch optionKey(key) {
			case "use", "include-all", "include-all-proxies", "include-all-providers", "filter", "exclude-filter", "exclude-type":
				dynamic = true
			}
		}
		if dynamic {
			resolved[name] = pendingDialer
			continue
		}
		if len(raw) == 1 {
			aliases[name], _ = raw[0].(string)
			continue
		}
		if len(raw) < 2 {
			continue
		}
		resolved[name] = pendingDialer
		strategy, _ := g["type"].(string)
		if !validRelayStrategy(strategy) || len(raw) > MaxRelayGroupNodes {
			continue
		}
		var ids []string
		members := map[string]bool{}
		for _, member := range raw {
			node, _ := member.(string)
			id := names[node]
			if !direct[id] || members[id] {
				break
			}
			members[id] = true
			ids = append(ids, id)
		}
		if len(ids) == len(raw) {
			hash := sha256.Sum256([]byte(sourceID + "\x00" + name))
			id := "relay-" + hex.EncodeToString(hash[:12])
			relays[id] = &RelayGroup{Strategy: strategy, NodeIDs: ids}
			resolved[name] = id
		}
	}
	for name := range aliases {
		target := name
		for range 8 {
			member := aliases[target]
			if id := names[member]; id != "" {
				resolved[name] = id
				break
			}
			if _, alias := aliases[member]; !alias {
				resolved[name] = resolved[member]
				break
			}
			target = member
		}
	}
	return resolved
}

// inlineProviderNodes reads nodes from inline proxy-providers in file order.
// Remote and file providers are not fetched. Only name decorations are safe
// to apply here, before duplicate detection and dialer resolution.
func inlineProviderNodes(node *yaml.Node) ([]map[string]any, []string) {
	if node.Kind != yaml.MappingNode {
		return nil, nil
	}
	var nodes []map[string]any
	var reasons []string
	for i := 0; i+1 < len(node.Content); i += 2 {
		var provider struct {
			Type    string           `yaml:"type"`
			Payload []map[string]any `yaml:"payload"`
			Rest    map[string]any   `yaml:",inline"`
		}
		if node.Content[i+1].Decode(&provider) != nil || !strings.EqualFold(provider.Type, "inline") {
			continue
		}
		prefix, suffix, ok := providerNameOverrides(provider.Rest)
		for _, p := range provider.Payload {
			if p == nil {
				p = map[string]any{}
			}
			reason := ""
			if !ok {
				reason = "inline provider 设置了 override 或过滤规则，暂不支持；请展开为顶层 proxies 后再导入"
			} else if (prefix != "" || suffix != "") && normalizeImportKeys(p, "name", "server") == nil {
				name, _ := p["name"].(string)
				server, _ := p["server"].(string)
				// Keep subscription notices recognizable for redaction, and bound
				// the expanded size even if one long prefix applies to every node.
				if strings.TrimSpace(name) != "" && subscriptionNoticeLabel(name, server, p) == "" {
					if len(prefix)+len(name)+len(suffix) > 240 {
						reason = "节点名称为空或过长"
					} else {
						p["name"] = prefix + name + suffix
					}
				}
			}
			nodes = append(nodes, p)
			reasons = append(reasons, reason)
		}
	}
	return nodes, reasons
}

func providerNameOverrides(options map[string]any) (prefix, suffix string, ok bool) {
	if normalizeImportKeys(options, "override", "filter", "exclude-filter", "exclude-type") != nil {
		return "", "", false
	}
	for _, key := range []string{"filter", "exclude-filter", "exclude-type"} {
		if _, found := options[key]; found {
			return "", "", false
		}
	}
	raw, found := options["override"]
	if !found {
		return "", "", true
	}
	override, ok := raw.(map[string]any)
	if !ok || normalizeImportKeys(override, "additional-prefix", "additional-suffix") != nil {
		return "", "", false
	}
	for key, value := range override {
		text, ok := value.(string)
		if !ok {
			return "", "", false
		}
		switch key {
		case "additional-prefix":
			prefix = text
		case "additional-suffix":
			suffix = text
		default:
			return "", "", false
		}
	}
	return prefix, suffix, true
}

// Mihomo's decoder matches keys case-insensitively and treats '_' as '-'.
func optionKey(key string) string {
	return strings.ToLower(strings.ReplaceAll(key, "_", "-"))
}

// Some subscriptions encode notices as proxies at this exact endpoint.
// Require both signals; the endpoint and descriptive names are valid on their own.
func subscriptionNoticeLabel(name, server string, config map[string]any) string {
	if server != "8.8.8.8" {
		return ""
	}
	foundPort := false
	for key, value := range config {
		if !strings.EqualFold(key, "port") {
			continue
		}
		if foundPort || (value != 8 && value != "8") {
			return ""
		}
		foundPort = true
	}
	if !foundPort {
		return ""
	}
	name = strings.TrimSpace(name)
	if strings.HasPrefix(name, "强烈推荐使用官方客户端") {
		return "强烈推荐使用官方客户端"
	}
	if i := strings.IndexAny(name, ":："); i >= 0 {
		label := strings.TrimSpace(name[:i])
		switch label {
		case "剩余流量", "距离下次重置剩余", "套餐到期", "官网":
			return label
		}
	}
	return ""
}

// normalizeProxyUserID copies a VLESS or VMess user id stored as uid into
// uuid. Mihomo ignores the unknown uid field, so a missing uuid still passes
// a config test and fails only when the core dials. A uuid field that is
// already present, including another spelling of that key, is left as written.
func normalizeProxyUserID(p map[string]any) error {
	typ, _ := p["type"].(string)
	if typ != "vless" && typ != "vmess" {
		return nil
	}
	if len(importKeys(p, "uuid")) > 0 {
		return nil
	}
	keys := importKeys(p, "uid")
	if len(keys) == 0 {
		return nil
	}
	if len(keys) > 1 {
		return fmt.Errorf("节点字段 %s 存在重复写法，请仅保留一种", "uid")
	}
	raw, ok := p[keys[0]].(string)
	value := strings.TrimSpace(raw)
	if !ok || value == "" {
		return nil
	}
	p["uuid"] = value
	delete(p, keys[0])
	return nil
}

func importKeys(p map[string]any, canonical string) []string {
	keys := make([]string, 0, 1)
	for key := range p {
		if optionKey(key) == canonical {
			keys = append(keys, key)
		}
	}
	return keys
}

func normalizeImportKeys(p map[string]any, keys ...string) error {
	for _, canonical := range keys {
		found := ""
		for key := range p {
			if optionKey(key) != optionKey(canonical) {
				continue
			}
			if found != "" {
				return fmt.Errorf("节点字段 %s 存在重复写法，请仅保留一种", canonical)
			}
			found = key
		}
		if found != "" && found != canonical {
			p[canonical] = p[found]
			delete(p, found)
		}
	}
	return nil
}

// normalizeWireGuardPrivateKey requires an inline 32-byte key and collapses
// case and underscore spellings of private-key. Other protocols are unchanged.
func normalizeWireGuardPrivateKey(typ string, p map[string]any) error {
	if typ != "wireguard" {
		return nil
	}
	if err := normalizeImportKeys(p, "private-key"); err != nil {
		return err
	}
	if !inlineWireGuardPrivateKey(p["private-key"]) {
		return errors.New("WireGuard 节点的 private-key 必须是内联的 32 字节标准 Base64，不能引用本机文件")
	}
	return nil
}

func normalizeWireGuardPeers(typ string, p map[string]any) error {
	if typ != "wireguard" {
		return nil
	}
	if err := normalizeImportKeys(p, "peers"); err != nil {
		return err
	}
	items, err := wireGuardPeers(p)
	if err != nil {
		return err
	}
	for _, peer := range items {
		if err := normalizeImportKeys(peer, "server", "port"); err != nil {
			return err
		}
		server, ok := peer["server"].(string)
		server = strings.TrimSpace(server)
		if !ok || server == "" || len(server) > 253 {
			return errors.New("WireGuard peer 的 server 缺失或过长")
		}
		peer["server"] = server
	}
	return nil
}

// The core reads private-key as a file path unless the value contains
// "PRIVATE KEY". Only inline key content keeps imports away from local files.
func sshPrivateKeyPath(p map[string]any) bool {
	if normalizeImportKeys(p, "private-key") != nil {
		return true
	}
	raw, exists := p["private-key"]
	if !exists {
		return false
	}
	key, ok := raw.(string)
	return !ok || !strings.Contains(key, "PRIVATE KEY")
}

// withoutProtocolPrivateKey exempts only the one inline key a protocol may
// carry: an SSH PEM, or a WireGuard 32-byte key, both at the top level.
// Nested keys and every other protocol keep the full checks. The core's TLS
// loader reads a non-PEM private-key as a file path, so a WireGuard-shaped
// value is still rejected on those protocols.
func withoutProtocolPrivateKey(typ string, p map[string]any) map[string]any {
	if typ != "ssh" && typ != "wireguard" {
		return p
	}
	if _, exists := p["private-key"]; !exists {
		return p
	}
	clone := maps.Clone(p)
	delete(clone, "private-key")
	return clone
}

func normalizeHysteria2(p map[string]any) error {
	if err := normalizeImportKeys(p, "mport", "ports", "pinSHA256", "fingerprint"); err != nil {
		return err
	}
	for _, alias := range []struct {
		from, to  string
		normalize func(any) (string, error)
	}{
		{"mport", "ports", hysteria2Ports},
		{"pinSHA256", "fingerprint", hysteria2Pin},
	} {
		raw, exists := p[alias.from]
		if !exists {
			continue
		}
		value, err := alias.normalize(raw)
		if err != nil {
			return fmt.Errorf("Hysteria2 字段 %s 无效，未忽略该字段", alias.from)
		}
		if current, exists := p[alias.to]; exists {
			canonical, err := alias.normalize(current)
			if err != nil || canonical != value {
				return fmt.Errorf("Hysteria2 字段 %s 与 %s 冲突", alias.from, alias.to)
			}
		}
		p[alias.to] = value
		delete(p, alias.from)
	}
	return nil
}

// Legacy WebSocket fields are accepted by the core but ignored by its transport.
// Normalize only nodes carrying aliases, leaving other protocol options alone.
func normalizeWebSocket(p map[string]any) error {
	legacy := false
	for key := range p {
		if optionKey(key) == "ws-path" || optionKey(key) == "ws-headers" {
			legacy = true
		}
	}
	if !legacy {
		return nil
	}
	if err := normalizeImportKeys(p, "ws-path", "ws-headers", "ws-opts", "network"); err != nil {
		return err
	}
	if p["type"] != "vmess" && p["type"] != "vless" && p["type"] != "trojan" {
		return errors.New("旧 WebSocket 字段仅适用于 VMess、VLESS 或 Trojan 节点")
	}
	if p["network"] != "ws" {
		return errors.New("旧 WebSocket 字段需要显式设置 network: ws，请核对节点传输方式")
	}
	opts := map[string]any{}
	if raw, exists := p["ws-opts"]; exists {
		current, ok := raw.(map[string]any)
		if !ok {
			return errors.New("WebSocket 字段 ws-opts 无效，未忽略旧字段")
		}
		opts = maps.Clone(current)
	}
	if err := normalizeImportKeys(opts, "path", "headers"); err != nil {
		return err
	}
	if raw, exists := p["ws-path"]; exists {
		path, ok := raw.(string)
		if !ok {
			return errors.New("WebSocket 字段 ws-path 无效，未忽略该字段")
		}
		if current, exists := opts["path"]; exists && current != path {
			return errors.New("WebSocket 字段 ws-path 与 ws-opts.path 冲突")
		}
		opts["path"] = path
		delete(p, "ws-path")
	}
	if raw, exists := p["ws-headers"]; exists {
		headers, err := webSocketHeaders(raw)
		if err != nil {
			return err
		}
		if current, exists := opts["headers"]; exists {
			modern, err := webSocketHeaders(current)
			if err != nil {
				return err
			}
			for key, value := range modern {
				if previous, exists := headers[key]; exists && previous != value {
					return errors.New("WebSocket 字段 ws-headers 与 ws-opts.headers 冲突")
				}
				headers[key] = value
			}
		}
		opts["headers"] = headers
		delete(p, "ws-headers")
	}
	p["ws-opts"] = opts
	return nil
}

func webSocketHeaders(raw any) (map[string]any, error) {
	input, ok := raw.(map[string]any)
	if !ok {
		return nil, errors.New("WebSocket 请求头必须为字符串映射，未忽略该字段")
	}
	headers := make(map[string]any, len(input))
	for key, rawValue := range input {
		value, ok := rawValue.(string)
		if !ok || !httpguts.ValidHeaderFieldName(key) || !httpguts.ValidHeaderFieldValue(value) {
			return nil, errors.New("WebSocket 请求头无效，未忽略该字段")
		}
		key = http.CanonicalHeaderKey(key)
		if previous, exists := headers[key]; exists && previous != value {
			return nil, errors.New("WebSocket 请求头存在大小写不同的冲突写法")
		}
		headers[key] = value
	}
	return headers, nil
}

func hysteria2Ports(raw any) (string, error) {
	var ports string
	switch v := raw.(type) {
	case string:
		ports = strings.TrimSpace(v)
	case int:
		ports = strconv.Itoa(v)
	}
	parts := strings.Split(strings.ReplaceAll(ports, "/", ","), ",")
	if ports == "" || len(parts) > 28 {
		return "", errors.New("invalid ports")
	}
	for i, part := range parts {
		rangeParts := strings.Split(strings.TrimSpace(part), "-")
		if len(rangeParts) > 2 {
			return "", errors.New("invalid port range")
		}
		for j, port := range rangeParts {
			n, err := strconv.Atoi(strings.TrimSpace(port))
			if err != nil || n < 1 || n > 65535 {
				return "", errors.New("invalid port")
			}
			rangeParts[j] = strconv.Itoa(n)
		}
		parts[i] = strings.Join(rangeParts, "-")
	}
	return strings.Join(parts, ","), nil
}

func hysteria2Pin(raw any) (string, error) {
	value, ok := raw.(string)
	if !ok {
		return "", errors.New("invalid pin")
	}
	value = strings.TrimSpace(strings.ReplaceAll(value, ":", ""))
	pin, err := hex.DecodeString(value)
	if err != nil || len(pin) != sha256.Size {
		return "", errors.New("invalid pin")
	}
	return hex.EncodeToString(pin), nil
}
