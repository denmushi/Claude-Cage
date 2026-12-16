package managedproxy

import (
	"errors"
	"net/netip"
	"strconv"
	"strings"

	"golang.org/x/net/idna"
)

var (
	errNodeHost = errors.New("服务器地址无效，请填写 IP 地址或域名")
	errNodePort = errors.New("节点端口应为 1–65535")
)

// Check the address syntax without resolving anything on the host. DNS and
// reachability depend on the user's route, which may not be configured yet.
func normalizeNodeHost(server string) (string, error) {
	host := strings.TrimSpace(server)
	if ip, err := netip.ParseAddr(host); err == nil && ip.Zone() == "" {
		return host, nil
	}
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		if ip, err := netip.ParseAddr(host[1 : len(host)-1]); err == nil && ip.Is6() && ip.Zone() == "" {
			return ip.String(), nil
		}
		return "", errNodeHost
	}
	if strings.IndexFunc(host, func(r rune) bool { return r > 127 }) >= 0 {
		ascii, err := idna.Lookup.ToASCII(host)
		if err != nil {
			return "", errNodeHost
		}
		host = ascii
	}
	name := strings.TrimSuffix(strings.ToLower(host), ".")
	if !exactDNSHost(name) || strings.Count(name, ".") == 3 && strings.Trim(name, "0123456789.") == "" && !legacyIPv4(name).IsValid() {
		return "", errNodeHost
	}
	for _, label := range strings.Split(name, ".") {
		if strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return "", errNodeHost
		}
	}
	return host, nil
}

// NormalizeNodeAddress validates the same single endpoint in the editor and
// in imported configurations. Port ranges are handled by their own protocol.
func NormalizeNodeAddress(server string, port int) (string, error) {
	if port < 1 || port > 65535 {
		return "", errNodePort
	}
	return normalizeNodeHost(server)
}

func normalizeImportedEndpoints(p map[string]any) error {
	for _, endpoint := range dialEndpoints(p) {
		server, _ := endpoint["server"].(string)
		var port int
		switch v := endpoint["port"].(type) {
		case int:
			port = v
		case string:
			n, err := strconv.Atoi(strings.TrimSpace(v))
			if err != nil {
				return errNodePort
			}
			port = n
		case nil:
		default:
			return errNodePort
		}
		var ranges string
		switch p["type"] {
		case "hysteria", "hysteria2":
			ranges, _ = endpointOption(p, "ports").(string)
		case "mieru":
			ranges, _ = endpointOption(p, "port-range").(string)
		}
		var err error
		if port == 0 && strings.TrimSpace(ranges) != "" {
			server, err = normalizeNodeHost(server)
		} else {
			server, err = NormalizeNodeAddress(server, port)
			endpoint["port"] = port
		}
		if err != nil {
			return err
		}
		endpoint["server"] = server
	}
	return nil
}

// Older imports retained Mihomo's case-insensitive spelling of peer fields.
func endpointOption(p map[string]any, key string) any {
	if v, ok := p[key]; ok {
		return v
	}
	for k, v := range p {
		if strings.EqualFold(k, key) {
			return v
		}
	}
	return nil
}

func wireGuardPeers(p map[string]any) ([]map[string]any, error) {
	switch list := endpointOption(p, "peers").(type) {
	case nil:
		return nil, nil
	case []map[string]any:
		return list, nil
	case []any:
		items := make([]map[string]any, 0, len(list))
		for _, entry := range list {
			peer, ok := entry.(map[string]any)
			if !ok {
				return nil, errors.New("WireGuard 节点的 peers 项必须为对象")
			}
			items = append(items, peer)
		}
		return items, nil
	default:
		return nil, errors.New("WireGuard 节点的 peers 必须为列表")
	}
}

// Mihomo uses the peers instead of the top-level endpoint whenever peers
// is non-empty. All peers of a node share a single outbound dialer.
func dialEndpoints(p map[string]any) []map[string]any {
	if p["type"] == "wireguard" {
		if peers, err := wireGuardPeers(p); err != nil || len(peers) > 0 {
			return peers
		}
	}
	return []map[string]any{p}
}

func nodeServers(p map[string]any) []string {
	endpoints := dialEndpoints(p)
	servers := make([]string, 0, len(endpoints))
	for _, endpoint := range endpoints {
		host, _ := endpointOption(endpoint, "server").(string)
		if host = strings.TrimSpace(host); host != "" {
			servers = append(servers, host)
		}
	}
	return servers
}

// SingleAddress is the endpoint the local node editor can change without
// guessing which peer the user intended. Never return the configuration map.
func (n Node) SingleAddress() (string, any, bool) {
	endpoints := dialEndpoints(n.Config)
	if len(endpoints) != 1 {
		return "", nil, false
	}
	endpoint := endpoints[0]
	server, _ := endpointOption(endpoint, "server").(string)
	return server, endpointOption(endpoint, "port"), true
}

// SetAddress updates only the address of an already loaded local node.
func (n Node) SetAddress(server string, port int) error {
	endpoints := dialEndpoints(n.Config)
	if len(endpoints) != 1 || endpoints[0] == nil {
		return errors.New("多个 WireGuard 对端需要通过 YAML 更新地址")
	}
	server, err := NormalizeNodeAddress(server, port)
	if err != nil {
		return err
	}
	local := newLocalServers()
	if local.contains(server) {
		return ErrLocalProxyNode
	}
	endpoint := endpoints[0]
	if err := normalizeImportKeys(endpoint, "server", "port"); err != nil {
		return err
	}
	endpoint["server"], endpoint["port"] = server, port
	return nil
}
