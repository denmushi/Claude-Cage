package cage

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/exitpolicy"
	"github.com/Lee-xeo/Claude-Cage/internal/host"
	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
	gvDNS "github.com/containers/gvisor-tap-vsock/pkg/services/dns"
	"github.com/miekg/dns"
)

func validNodeID(id string) bool {
	_, err := hex.DecodeString(id)
	return len(id) == 24 && err == nil && strings.ToLower(id) == id
}

// Only the local controller requests listeners. Each guest-facing Unix socket
// serves one immutable node and has no management operations or credentials.
type nodeListeners struct {
	mu              sync.Mutex
	dir, configPath string
	gate            *EgressGate
	routes          map[string]*nodeListener
	closed          bool
	verify          func(context.Context, *Egress, Config, string, exitpolicy.LookupOptions) error
}
type nodeListener struct {
	server   *http.Server
	revision string
	stop     context.CancelFunc
}

func (m *nodeListeners) prepare(id string) error {
	if !validNodeID(id) {
		return errors.New("代理节点标识无效")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return ErrGateClosed
	}
	cfg, err := Load(m.configPath)
	if err != nil {
		return err
	}
	profile := filepath.Dir(m.configPath)
	store, err := managedproxy.Applied(profile, cfg.ProxyURL, cfg.ProxyRevision)
	if err != nil {
		return err
	}
	fingerprint := cfg.Fingerprint()
	cfg.ProxyURL, err = store.NodeEndpoint(id)
	if err != nil {
		return err
	}
	if id != store.Selected {
		policy, saved := store.ExitPolicies[id]
		if !saved {
			policy = exitpolicy.Policy{Mode: cfg.ExitPolicy.Mode, Scope: cfg.ExitPolicy.Scope}.Normalized()
		}
		cfg.ExitPolicy = policy
	}
	revision := fingerprint + cfg.Fingerprint()
	if old := m.routes[id]; old != nil {
		if old.revision == revision {
			return nil
		}
		old.stop()
		old.server.Close()
		delete(m.routes, id)
	}
	raw, err := NewEgress(cfg)
	if err != nil {
		return err
	}
	socket := filepath.Join(m.dir, "n-"+id)
	listener, err := net.Listen("unix", socket)
	if err != nil {
		return err
	}
	if err := host.ProtectFile(socket); err != nil {
		listener.Close()
		return err
	}
	life, stop := context.WithCancel(context.Background())
	route := &nodeHandler{parent: m.gate, raw: raw, fingerprint: fingerprint, life: life, verify: func(ctx context.Context) error {
		return m.verify(ctx, raw, cfg, filepath.Join(managedproxy.Dir(profile), "account-policy", id+".json"), LocationLookupOptions(m.configPath))
	}}
	// Only DoH can pool connections. Exit verification uses its own fresh
	// transport and must continue to measure a new connection.
	transport := raw.client.Transport.(*http.Transport)
	transport.DialContext = route.dialDNS
	transport.IdleConnTimeout = nodeVerifyInterval
	server := &http.Server{Handler: route, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, IdleTimeout: 20 * time.Second, MaxHeaderBytes: 4096}
	if m.routes == nil {
		m.routes = map[string]*nodeListener{}
	}
	m.routes[id] = &nodeListener{server: server, revision: revision, stop: func() {
		stop()
		route.mu.Lock()
		route.revokeLocked()
		route.mu.Unlock()
	}}
	go server.Serve(listener)
	return nil
}
func (m *nodeListeners) refresh() {
	m.mu.Lock()
	ids := make([]string, 0, len(m.routes))
	for id := range m.routes {
		ids = append(ids, id)
	}
	m.mu.Unlock()
	for _, id := range ids {
		if err := m.prepare(id); err != nil {
			m.mu.Lock()
			if old := m.routes[id]; old != nil {
				old.stop()
				old.server.Close()
				delete(m.routes, id)
			}
			m.mu.Unlock()
		}
	}
}

func (m *nodeListeners) close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	for _, r := range m.routes {
		r.stop()
		r.server.Close()
	}
}

// Verify the actual outbound independently of the environment's selected node.
// Persist a first-use anchor only after the exit/country evidence passes.
// LocationLookupOptions reads the user's opt-in location fallbacks from the
// workbench preferences beside configPath at each check, so a change in
// settings reaches per-account node checks without restarting the gate. A
// missing or unreadable file keeps the default providers only.
func LocationLookupOptions(configPath string) exitpolicy.LookupOptions {
	var prefs struct {
		IPInfoFallback bool `json:"location_ipinfo_fallback"`
	}
	data, err := os.ReadFile(filepath.Join(filepath.Dir(configPath), "workbench.json"))
	if err != nil || len(data) > 1<<20 || json.Unmarshal(data, &prefs) != nil {
		return exitpolicy.LookupOptions{}
	}
	return exitpolicy.LookupOptions{IPInfoFallback: prefs.IPInfoFallback}
}

// NodeLocation records the last verified country and timezone observed for an
// account-bound proxy node so per-account Desktop/CLI sessions can align their
// locale and timezone with that node's exit region.
type NodeLocation struct {
	CountryCode string `json:"country_code,omitempty"`
	Timezone    string `json:"timezone,omitempty"`
}

func nodeLocationPath(policyFile string) string {
	return strings.TrimSuffix(policyFile, ".json") + ".location.json"
}

// LoadNodeLocation reads the last verified exit region recorded for node id.
func LoadNodeLocation(profile, id string) (NodeLocation, bool) {
	if !validNodeID(id) {
		return NodeLocation{}, false
	}
	file := nodeLocationPath(filepath.Join(managedproxy.Dir(profile), "account-policy", id+".json"))
	data, err := os.ReadFile(file)
	if err != nil || len(data) > 64<<10 {
		return NodeLocation{}, false
	}
	var loc NodeLocation
	if json.Unmarshal(data, &loc) != nil {
		return NodeLocation{}, false
	}
	loc.CountryCode = strings.ToUpper(strings.TrimSpace(loc.CountryCode))
	loc.Timezone = strings.TrimSpace(loc.Timezone)
	if loc.CountryCode == "" && loc.Timezone == "" {
		return NodeLocation{}, false
	}
	return loc, true
}

func saveNodeLocation(policyFile string, loc exitpolicy.Location) {
	record := NodeLocation{
		CountryCode: strings.ToUpper(strings.TrimSpace(loc.CountryCode)),
		Timezone:    strings.TrimSpace(loc.Timezone),
	}
	if record.CountryCode == "" && record.Timezone == "" {
		return
	}
	if data, err := json.Marshal(record); err == nil {
		_ = managedproxy.Write(nodeLocationPath(policyFile), data)
	}
}

func verifyNodeExit(ctx context.Context, raw *Egress, cfg Config, file string, options exitpolicy.LookupOptions) error {
	ip, err := probeExitIP(ctx, raw, exitProbeReachabilityURL)
	if err != nil {
		return err
	}
	transport := &http.Transport{DialContext: raw.DialContext, DisableKeepAlives: true}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("redirect refused") }}
	loc, err := exitpolicy.LookupWithOptions(ctx, client, net.ParseIP(ip), options)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	policy := cfg.ExitPolicy.Normalized()
	if policy.NeedsBinding() {
		var saved struct{ Requested, Bound exitpolicy.Policy }
		data, err := os.ReadFile(file)
		if err == nil {
			if json.Unmarshal(data, &saved) != nil || saved.Bound.Validate() != nil || saved.Bound.NeedsBinding() || saved.Bound.Mode != saved.Requested.Mode || saved.Bound.Scope != saved.Requested.Scope {
				return errors.New("账号出口绑定记录无效")
			}
			if saved.Requested == policy {
				policy = saved.Bound
			}
		} else if !os.IsNotExist(err) {
			return err
		}
		if policy.NeedsBinding() {
			bound := policy.BindMissing(loc)
			if state, _ := bound.Evaluate(ip, &loc); state != exitpolicy.Passed {
				return ErrGateClosed
			}
			saved.Requested, saved.Bound = policy, bound
			data, _ = json.Marshal(saved)
			if err := managedproxy.Write(file, data); err != nil {
				return err
			}
			policy = bound
		}
	}
	if result, _ := policy.Evaluate(ip, &loc); result != exitpolicy.Passed {
		return ErrGateClosed
	}
	saveNodeLocation(file, loc)
	return nil
}

type nodeHandler struct {
	life        context.Context
	parent      *EgressGate
	raw         *Egress
	fingerprint string
	verify      func(context.Context) error
	mu          sync.Mutex
	permit      context.Context
	revoke      context.CancelFunc
	checked     time.Time
	retryAt     time.Time
	epoch       uint64
	timer       *time.Timer
	verifyDone  chan struct{}
	monitoring  bool
	active      int
}

// A closed route can retry quickly. A timeout during a valid lease uses
// the monitor cadence without changing the time of the last success.
const nodeFailureRetryDelay = 2 * time.Second
const nodeVerifyInterval = 30 * time.Second
const nodeMonitorInterval = 15 * time.Second

// HTTP can complete a dial after the initiating request has gone away.
// Carry the original gate generation and node permit across that boundary.
type nodeDNSKey struct{}
type nodeDNSAuthorization struct {
	epoch  uint64
	permit context.Context
}

func (n *nodeHandler) dialDNS(ctx context.Context, network, addr string) (net.Conn, error) {
	auth, ok := ctx.Value(nodeDNSKey{}).(nodeDNSAuthorization)
	if !ok || !n.current(auth.permit) {
		return nil, ErrGateClosed
	}
	ctx, done, epoch, err := n.parent.operation(ctx, false)
	if err != nil {
		return nil, err
	}
	defer done()
	if epoch != auth.epoch {
		return nil, ErrGateClosed
	}
	stop := context.AfterFunc(auth.permit, done)
	defer stop()
	c, err := n.raw.DialContext(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	return n.track(c, epoch, auth.permit)
}

func (n *nodeHandler) track(c net.Conn, epoch uint64, permit context.Context) (net.Conn, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if permit == nil || n.currentLocked(time.Now()) != permit {
		_ = c.Close()
		return nil, ErrGateClosed
	}
	return n.parent.trackWithAccount(c, epoch, &accountLease{
		node: n, permit: permit, until: n.checked.Add(GateLease),
	})
}

// Every permission belongs to one opening of the main gate. Reopening with
// the same configuration does not make an old result valid again.
func (n *nodeHandler) gateOpen(epoch uint64) bool {
	g := n.parent
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.validLocked(epoch) && g.state.Mode == GateOpen && g.state.Configuration == n.fingerprint
}

func (n *nodeHandler) revokeLocked() {
	if n.timer != nil {
		n.timer.Stop()
		n.timer = nil
	}
	if n.revoke != nil {
		n.revoke()
		n.permit, n.revoke = nil, nil
	}
	n.checked, n.retryAt = time.Time{}, time.Time{}
}

// A timer may have been delayed by suspend. Check both clocks on use and
// before accepting an in-flight result, even for a currently open socket.
func (n *nodeHandler) currentLocked(now time.Time) context.Context {
	if n.permit != nil {
		deadline := n.checked.Add(GateLease)
		if n.permit.Err() != nil || !leaseActive(now, deadline, deadline.Round(0)) {
			n.revokeLocked()
		}
	}
	return n.permit
}

func (n *nodeHandler) current(permit context.Context) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return permit != nil && n.currentLocked(time.Now()) == permit
}

func (n *nodeHandler) check(ctx context.Context, epoch uint64, async bool) (context.Context, error) {
	for {
		n.mu.Lock()
		if n.life.Err() != nil || !n.gateOpen(epoch) {
			n.mu.Unlock()
			return nil, ErrGateClosed
		}
		if epoch != n.epoch {
			n.revokeLocked()
			n.verifyDone = nil
			n.epoch = epoch
		}
		now := time.Now()
		permit := n.currentLocked(now)
		due := n.retryAt
		if due.IsZero() && permit != nil {
			due = n.checked.Add(nodeVerifyInterval)
		}
		if now.Before(due) {
			n.mu.Unlock()
			if permit == nil {
				return nil, ErrGateClosed
			}
			return permit, nil
		}
		// Data may continue during a refresh only within the previous lease.
		// Initial requests and explicit readiness checks wait for the result.
		background := async && permit != nil
		if wait := n.verifyDone; wait != nil {
			n.mu.Unlock()
			if background {
				return permit, nil
			}
			select {
			case <-wait:
				continue
			case <-n.life.Done():
				return nil, ErrGateClosed
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		done := make(chan struct{})
		n.verifyDone = done
		n.mu.Unlock()
		if background {
			go n.refresh(epoch, permit, done)
			return permit, nil
		}
		return n.refresh(epoch, permit, done)
	}
}

func (n *nodeHandler) refresh(epoch uint64, previous context.Context, done chan struct{}) (context.Context, error) {
	// Closing the first requesting tab must not cancel a shared probe.
	probe, release, observed, err := n.parent.operation(n.life, false)
	if err == nil {
		if observed != epoch {
			err = ErrGateClosed
		} else {
			check, cancel := context.WithTimeout(probe, 20*time.Second)
			err = n.verify(check)
			if err == nil {
				err = check.Err()
			}
			cancel()
		}
		release()
	}

	n.mu.Lock()
	defer n.mu.Unlock()
	defer close(done)
	if n.verifyDone != done {
		return nil, ErrGateClosed
	}
	n.verifyDone = nil
	now := time.Now()
	if n.life.Err() != nil || !n.gateOpen(epoch) || n.currentLocked(now) != previous {
		n.revokeLocked()
		return nil, ErrGateClosed
	}
	if err != nil {
		if previous != nil && ExitProbeTransient(err) {
			n.retryAt = now.Add(nodeMonitorInterval)
			return previous, nil
		}
		n.revokeLocked()
		n.retryAt = now.Add(nodeFailureRetryDelay)
		return nil, ErrGateClosed
	}
	if previous == nil {
		permit, revoke, generation, err := n.parent.operation(n.life, false)
		if err != nil {
			return nil, err
		}
		if generation != epoch {
			revoke()
			return nil, ErrGateClosed
		}
		n.permit, n.revoke = permit, revoke
	}
	n.checked, n.retryAt = now, time.Time{}
	if previous != nil {
		n.parent.mu.Lock()
		n.parent.refreshAccountDeadlinesLocked(previous, now.Add(GateLease))
		n.parent.mu.Unlock()
	}
	if n.timer != nil {
		n.timer.Stop()
	}
	n.timer = time.AfterFunc(GateLease, func() {
		n.mu.Lock()
		defer n.mu.Unlock()
		n.currentLocked(time.Now())
	})
	return n.permit, nil
}

func (n *nodeHandler) monitor() {
	ticker := time.NewTicker(nodeMonitorInterval)
	defer ticker.Stop()
	for {
		select {
		case <-n.life.Done():
			return
		case <-ticker.C:
			n.mu.Lock()
			if n.active == 0 {
				n.monitoring = false
				n.mu.Unlock()
				return
			}
			n.mu.Unlock()
			ctx, done, epoch, err := n.parent.operation(n.life, false)
			if err == nil {
				n.check(ctx, epoch, true)
				done()
			}
		}
	}
}

func (n *nodeHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx, done, epoch, err := n.parent.operation(r.Context(), false)
	if err != nil {
		http.Error(w, "closed", 403)
		return
	}
	defer done()
	ready := r.Method == http.MethodHead && r.URL.Path == "/ready"
	permit, err := n.check(ctx, epoch, !ready)
	if err != nil || ctx.Err() != nil || !n.current(permit) || !n.gateOpen(epoch) {
		http.Error(w, "closed", 403)
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	end := context.AfterFunc(permit, cancel)
	defer end()
	if ready {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method == "POST" && r.URL.Path == "/dns" {
		b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 65535))
		var q dns.Msg
		if err != nil || q.Unpack(b) != nil || len(q.Question) != 1 {
			http.Error(w, "bad DNS", 400)
			return
		}
		ctx = context.WithValue(ctx, nodeDNSKey{}, nodeDNSAuthorization{epoch: epoch, permit: permit})
		ans, err := n.raw.ExchangeDNS(ctx, &q)
		if err != nil || ctx.Err() != nil || !n.current(permit) || !n.gateOpen(epoch) {
			http.Error(w, "DNS unavailable", 502)
			return
		}
		// Older relays did not distinguish UDP from TCP. They still need
		// a complete, compressed answer for TCP retries.
		gvDNS.FitReply(&q, ans, r.URL.Query().Get("udp") == "1")
		wire, err := ans.Pack()
		if err != nil {
			http.Error(w, "DNS unavailable", 502)
			return
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(wire)))
		w.Write(wire)
		return
	}
	dst, err := netip.ParseAddrPort(r.Host)
	if r.Method != "CONNECT" || err != nil || !n.raw.Allows("tcp", dst) {
		http.Error(w, "denied", 403)
		return
	}
	upstream, err := n.raw.DialContext(ctx, "tcp", dst.String())
	if err != nil {
		http.Error(w, "unavailable", 502)
		return
	}
	upstream, err = n.track(upstream, epoch, permit)
	if err != nil {
		http.Error(w, "closed", 403)
		return
	}
	defer upstream.Close()
	peer, buf, err := w.(http.Hijacker).Hijack()
	if err != nil {
		return
	}
	defer peer.Close()
	n.mu.Lock()
	n.active++
	if !n.monitoring {
		n.monitoring = true
		go n.monitor()
	}
	n.mu.Unlock()
	defer func() { n.mu.Lock(); n.active--; n.mu.Unlock() }()
	onClose := context.AfterFunc(ctx, func() { upstream.Close(); peer.Close() })
	defer onClose()
	peer.SetDeadline(time.Time{})
	if _, err = buf.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil || buf.Flush() != nil {
		return
	}
	go func() {
		_, err := io.Copy(upstream, buf.Reader)
		if err != nil || closeWrite(upstream) != nil {
			upstream.Close()
		}
	}()
	io.Copy(peer, upstream)
}

func (c *GateClient) PrepareAccountNode(ctx context.Context, id string) (string, error) {
	if !validNodeID(id) {
		return "", errors.New("代理节点标识无效")
	}
	_, err := c.request(ctx, &gateCommand{Action: "account-node", Node: id})
	return filepath.Join(filepath.Dir(c.record.Socket), "n-"+id), err
}

// CheckAccountNode runs the same policy check a connection through this node
// would run. It returns only readiness and does not select a different exit.
func (c *GateClient) CheckAccountNode(ctx context.Context, id string) error {
	socket, err := c.PrepareAccountNode(ctx, id)
	if err != nil {
		return err
	}
	transport := &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, "http://account-node/ready", nil)
	if err != nil {
		return err
	}
	response, err := (&http.Client{Transport: transport}).Do(req)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		return ErrGateClosed
	}
	return nil
}
