package managedproxy

import (
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
	"go.yaml.in/yaml/v3"
)

// The core accepts a local connection before it dials the node, so whatever
// stops it from reaching the node looks the same to the caller: a connection
// that closes or stays silent. The reason is only in the core's log. Each
// failed dial is classified by the step it stopped at, in the order the core
// takes them.
const (
	// Leaving this machine through the network interface the core is bound to.
	DialStageBind = "bind"
	// Finding the node's address.
	DialStageResolve = "resolve"
	// Reaching the node's port.
	DialStageConnect = "connect"
	// Being accepted by the node: TLS, REALITY or the protocol's own sign-in.
	DialStageHandshake = "handshake"
)

// The hop of the applied route a failure belongs to.
const (
	RouteHopSingle = "single"
	RouteHopRelay  = "relay"
	RouteHopExit   = "exit"
)

// DialFailure is why the core could not reach a node. Stage and Cause are
// fixed words, never text from the log; Hop is empty when the log does not
// name exactly one hop of the applied route. DomainServer means the core
// identified a domain as the node endpoint, including a failed peer lookup.
type DialFailure struct {
	Stage        string
	Cause        string
	Hop          string
	DomainServer bool
}

// DialFailureMarker prefixes the proxy log record that carries a classified
// failure. Only fixed words follow it, so it survives diagnostic redaction
// while node names and addresses do not.
const DialFailureMarker = "cage-dial-failure="

func (f DialFailure) marker() string {
	marker := DialFailureMarker + f.Stage + "/" + f.Cause
	if f.Hop != "" {
		marker += " hop=" + f.Hop
	}
	if f.DomainServer {
		marker += " server=domain"
	}
	return marker
}

// ParseDialFailure reads a record written by CoreLogStream.
func ParseDialFailure(message string) (DialFailure, bool) {
	rest, ok := strings.CutPrefix(message, DialFailureMarker)
	if !ok {
		return DialFailure{}, false
	}
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		return DialFailure{}, false
	}
	stage, cause, ok := strings.Cut(fields[0], "/")
	failure := DialFailure{Stage: stage, Cause: cause}
	for _, field := range fields[1:] {
		if hop, found := strings.CutPrefix(field, "hop="); found {
			failure.Hop = hop
		}
		failure.DomainServer = failure.DomainServer || field == "server=domain"
	}
	// Old streams also tagged DNS lookups for websites reached through the
	// tunnel. Only records with node-domain evidence can identify a failed peer.
	if stage == DialStageResolve && !failure.DomainServer {
		return DialFailure{}, false
	}
	return failure, ok
}

const realityFailure = `reality\b[\s:]*(?:authentication|auth|verification)\s+failed`

var (
	// "[TCP] dial <group> (match <rule>) <source> --> <target> error: <cause>".
	dialFailureLine = regexp.MustCompile(`\[(TCP|UDP)\] dial (\S+).*? error: (.*)$`)
	// Mihomo's outbounds wrap dial failures as "<server:port> connect error:
	// <cause>"; through dialer-proxy the relay's endpoint is the innermost one.
	dialFailureEndpoint = regexp.MustCompile(`^(\S+) connect error:\s*`)
	peerLookup          = regexp.MustCompile(`(?i)^resolve endpoint domain(?: for peer [0-9]+)?:`)
	realityFailureLine  = regexp.MustCompile(`(?i)\b` + realityFailure)
)

// The first rule that matches the cause decides. The operating system's own
// words differ between platforms, and Windows gives them in the system's
// language when it has no English ones, so the frequent failures are listed
// in both and the system call that failed ("bind:") decides where it can.
var dialFailureRules = []struct {
	pattern      *regexp.Regexp
	stage, cause string
}{
	// HTTP CONNECT and wrapped outbounds report redirects differently.
	{regexp.MustCompile(`(?i)^(?:can not connect remote err code|unexpected status): 302\b`), DialStageHandshake, "http-302"},
	// A returned host key can contain ECH or EOF as part of its Base64.
	{regexp.MustCompile(`(?i)\b(?:host key mismatch|host key verification failed|no common algorithm for host key)\b`), DialStageHandshake, "host-key"},
	{realityFailureLine, DialStageHandshake, "reality"},
	// Go's TLS: "EncryptedClientHelloConfigList contains no valid configs",
	// "server rejected ECH" and other ECH failures.
	{regexp.MustCompile(`EncryptedClientHello|\bECH\b`), DialStageHandshake, "ech"},

	{regexp.MustCompile(`(?i)couldn't find ip|no such host`), DialStageResolve, "not-found"},
	{regexp.MustCompile(`(?i)dns resolve failed|all DNS requests failed`), DialStageResolve, "unavailable"},
	{peerLookup, DialStageResolve, "unavailable"},

	{regexp.MustCompile(`(?i)no such device|interface not found|no such network interface|addr not found`), DialStageBind, "interface-missing"},
	// Windows words the same refusal differently and also gives it for a
	// node name resolved to 0.0.0.0: InterfaceDialRefused reads that one.
	{regexp.MustCompile(`(?i)can(?:no|')t assign requested address`), DialStageBind, "address-unavailable"},
	{regexp.MustCompile(`\bbind: `), DialStageBind, "refused"},

	{regexp.MustCompile(`(?i)connection refused|actively refused|积极拒绝`), DialStageConnect, "refused"},
	{regexp.MustCompile(`(?i)network is unreachable|no route to host|unreachable network|unreachable host|无法连接的网络|无法连接的主机`), DialStageConnect, "unreachable"},
	{regexp.MustCompile(`(?i)i/o timeout|operation timed out|did not properly respond|没有正确答复`), DialStageConnect, "timeout"},
	{regexp.MustCompile(`(?i)connection reset|forcibly closed|强迫关闭`), DialStageConnect, "reset"},

	{regexp.MustCompile(`(?i)x509: |failed to verify certificate|bad certificate`), DialStageHandshake, "certificate"},
	{regexp.MustCompile(`(?i)first record does not look like a TLS handshake`), DialStageHandshake, "not-tls"},
	{regexp.MustCompile(`(?i)authentication failed|auth failed|unauthorized`), DialStageHandshake, "rejected"},
	{regexp.MustCompile(`(?i)\btls: |remote error: `), DialStageHandshake, "tls"},
	// The port answered, or the protocol has no connection to open first, and
	// the handshake then got no reply in time.
	{regexp.MustCompile(`(?i)context deadline exceeded`), DialStageHandshake, "timeout"},
	// The core may report a session failure without naming a hop. This
	// alone cannot distinguish authentication from a broken relay path.
	{regexp.MustCompile(`(?i)failed to create session: (?:use of closed network connection|EOF|write tcp .*: broken pipe)\b`), DialStageHandshake, "session-closed"},
	{regexp.MustCompile(`\bEOF\b`), DialStageHandshake, "closed"},
}

// ClassifyDialFailure reads one line of the core's log. It reports false for
// lines that are not a failed dial and for causes it does not know.
func ClassifyDialFailure(line string) (DialFailure, bool) {
	return dialRoute{}.classify(line)
}

// The stream uses the route that was applied when its core was started.
// Some protocols log a failed peer operation without its endpoint.
type dialRoute struct {
	hops         [][]string
	hysteriaTCP  map[string]string
	directAnyTLS string
}

func (route dialRoute) classify(line string) (DialFailure, bool) {
	cause, endpoint, tcpPeer := line, "", ""
	readingSession := false
	if match := dialFailureLine.FindStringSubmatch(line); match != nil {
		cause = match[3]
		for {
			wrapper := dialFailureEndpoint.FindStringSubmatch(cause)
			if wrapper == nil {
				break
			}
			endpoint = wrapper[1]
			cause = cause[len(wrapper[0]):]
		}
		// Hysteria2 TCP resolves the peer itself and passes the target
		// name to the server. A UDP lookup can also be for the target.
		if match[1] == "TCP" {
			tcpPeer = route.hysteriaTCP[match[2]]
			// A TCP read while creating an AnyTLS session is from the
			// peer, before the target request. With a relay we cannot
			// attribute it to a particular hop.
			readingSession = endpoint == "" && match[2] == Group && strings.HasPrefix(cause, "failed to create session: read tcp ")
		}
	} else if !realityFailureLine.MatchString(line) {
		// A REALITY failure is also recognized on its own, as older cores and
		// redacted records write it.
		return DialFailure{}, false
	}
	for _, rule := range dialFailureRules {
		if rule.pattern.MatchString(cause) {
			if rule.stage == DialStageResolve && endpoint == "" {
				endpoint = tcpPeer
			}
			if readingSession && rule.stage == DialStageConnect && rule.cause == "reset" {
				endpoint = route.directAnyTLS
			}
			failure := DialFailure{Stage: rule.stage, Cause: rule.cause, DomainServer: domainEndpoint(endpoint)}
			if rule.stage == DialStageResolve && peerLookup.MatchString(cause) {
				// WireGuard names the peer lookup explicitly. An outer
				// connect wrapper can describe a different hop.
				failure.DomainServer = true
				return failure, true
			}
			if failure.Stage == DialStageResolve && !failure.DomainServer {
				// A tunnel can resolve a website on behalf of the caller.
				// Do not reinterpret its timeout as a failed node handshake.
				return DialFailure{}, false
			}
			failure.Hop = route.failedHop(endpoint)
			return failure, true
		}
	}
	return DialFailure{}, false
}

// CoreLogStream records the core's output under the "proxy" source. Before
// redaction it classifies each failed dial and maps the failed endpoint to
// its role in the applied route, so a later probe can name the step and the
// hop without the address.
func CoreLogStream(store *diagnostics.Store, profile, level string) *diagnostics.Stream {
	route := readDialRoute(filepath.Join(Dir(profile), "config.yaml"))
	return diagnostics.NewStreamWithConsumer(store, "proxy", level, nil, func(line string) bool {
		if failure, ok := route.classify(line); ok {
			_ = store.Record("warn", "proxy", failure.marker())
		}
		return false
	})
}

func domainEndpoint(endpoint string) bool {
	host, _, err := net.SplitHostPort(endpoint)
	if err != nil || host == "" {
		return false
	}
	_, err = netip.ParseAddr(host)
	return err != nil
}

// failedHop returns "" unless the failed endpoint belongs to exactly one hop
// of the selected route.
func (route dialRoute) failedHop(endpoint string) string {
	if endpoint == "" {
		return ""
	}
	hops := route.hops
	failed, found := -1, 0
	for i, candidates := range hops {
		for _, hop := range candidates {
			if strings.EqualFold(hop, endpoint) {
				failed, found = i, found+1
				break
			}
		}
	}
	switch {
	case found != 1:
		return ""
	case len(hops) == 1:
		return RouteHopSingle
	case failed == len(hops)-1:
		return RouteHopExit
	default:
		return RouteHopRelay
	}
}

// readDialRoute lists the candidate server endpoints for each hop from entry
// to exit of the group's selected node, following dialer-proxy across both
// individual nodes and relay proxy-groups (such as CAGE-RELAY-*).
func readDialRoute(path string) dialRoute {
	data, err := os.ReadFile(path)
	if err != nil {
		return dialRoute{}
	}
	var config struct {
		Proxies []map[string]any `yaml:"proxies"`
		Groups  []struct {
			Name    string   `yaml:"name"`
			Proxies []string `yaml:"proxies"`
		} `yaml:"proxy-groups"`
	}
	if yaml.Unmarshal(data, &config) != nil {
		return dialRoute{}
	}
	type proxyInfo struct {
		endpoints []string
		dialer    string
		anyTLS    bool
	}
	proxies := make(map[string]proxyInfo, len(config.Proxies))
	direct := make(map[string]string)
	for _, p := range config.Proxies {
		name, _ := p["name"].(string)
		typ, _ := p["type"].(string)
		dialer, _ := p["dialer-proxy"].(string)
		var endpoints []string
		for _, entry := range dialEndpoints(p) {
			host, _ := endpointOption(entry, "server").(string)
			if host = strings.TrimSpace(host); host != "" {
				endpoints = append(endpoints, net.JoinHostPort(strings.Trim(host, "[]"), fmt.Sprint(endpointOption(entry, "port"))))
			}
		}
		proxies[name] = proxyInfo{endpoints: endpoints, dialer: dialer, anyTLS: typ == "anytls"}
		if typ == "hysteria2" && dialer == "" && len(endpoints) > 0 {
			direct[name] = endpoints[0]
		}
	}
	groups := make(map[string][]string, len(config.Groups))
	selected := ""
	for _, group := range config.Groups {
		groups[group.Name] = group.Proxies
		if group.Name == Group && len(group.Proxies) == 1 {
			selected = group.Proxies[0]
		}
	}
	if endpoint, ok := direct[selected]; ok {
		direct[Group] = endpoint
	}
	var reversed [][]string
	seen := map[string]bool{}
	for name := selected; name != "" && !seen[name]; {
		seen[name] = true
		if p, ok := proxies[name]; ok {
			if len(p.endpoints) > 0 {
				reversed = append(reversed, p.endpoints)
			}
			name = p.dialer
			continue
		}
		members, ok := groups[name]
		if !ok {
			break
		}
		var hopEndpoints []string
		next := ""
		haveNext, sameNext := false, true
		for _, member := range members {
			p, ok := proxies[member]
			if !ok {
				continue
			}
			hopEndpoints = append(hopEndpoints, p.endpoints...)
			if !haveNext {
				next, haveNext = p.dialer, true
			} else if p.dialer != next {
				sameNext = false
			}
		}
		if len(hopEndpoints) == 0 {
			break
		}
		reversed = append(reversed, hopEndpoints)
		if sameNext {
			name = next
		} else {
			name = ""
		}
	}
	hops := make([][]string, len(reversed))
	for i, candidates := range reversed {
		hops[len(reversed)-1-i] = candidates
	}
	route := dialRoute{hops: hops, hysteriaTCP: direct}
	if p := proxies[selected]; p.anyTLS && p.dialer == "" && len(p.endpoints) > 0 {
		route.directAnyTLS = p.endpoints[0]
	}
	return route
}
