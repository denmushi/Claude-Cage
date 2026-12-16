package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/guestprofile"
	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
)

func interfaceMonitorServer(t *testing.T) (*Server, *cage.EgressGate) {
	t.Helper()
	s := testServer(t)
	if _, err := guestprofile.Create(s.profile, guestprofile.Options{}); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	cfg, _ := loadConfig(s.configPath)
	p, _ := managedproxy.Load(s.profile)
	p.Port = listener.Addr().(*net.TCPAddr).Port
	if err = p.Save(s.profile); err != nil {
		t.Fatal(err)
	}
	cfg.ProxyURL = p.Endpoint()
	if err := writePrivate(s.configPath, cfg); err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err := os.MkdirAll(filepath.Join(s.profile, "proxy"), 0700); err != nil {
		t.Fatal(err)
	}
	data := []byte("interface-name: en0\nmixed-port: " + strconv.Itoa(port) + "\n")
	if err := os.WriteFile(filepath.Join(s.profile, "proxy", "config.yaml"), data, 0600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(s.profile, "state", "lima", cage.InstanceName(s.profile, s.environmentDir()))
	if err := writePrivate(filepath.Join(dir, "cage-running.json"), map[string]int{"pid": os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	gate, err := cage.NewEgressGate(cfg)
	if err != nil {
		t.Fatal(err)
	}
	stop, err := cage.StartGateControl(s.configPath, dir, gate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	if err := gate.BeginCheck(); err != nil {
		t.Fatal(err)
	}
	return s, gate
}

func TestInterfaceRecoveryRevokesGateAndPreservesManualPause(t *testing.T) {
	previous := physicalProxyInterface
	t.Cleanup(func() { physicalProxyInterface = previous })
	for _, tc := range []struct {
		name, next   string
		paused, lost bool
	}{
		{"Wi-Fi to Ethernet", "en7", false, false},
		{"Ethernet while paused", "en7", true, false},
		{"same interface after outage", "en0", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, gate := interfaceMonitorServer(t)
			s.networkPaused, s.proxyNetworkLost = tc.paused, tc.lost
			physicalProxyInterface = func(context.Context) (string, error) { return tc.next, nil }
			observed := s.observeProxyInterface(context.Background())
			// Keep the recovery queued: assert the synchronous revocation before
			// any core can restart, then cancel through the normal stop path.
			s.op.Lock()
			s.applyProxyInterfaceObservation(observed)
			s.mu.Lock()
			queued, paused := s.jobs.snapshot().Kind == "proxy-network" && s.jobs.snapshot().Running, s.networkPaused
			s.mu.Unlock()
			closed := gate.Status().Mode == cage.GateClosed
			finished := make(chan struct{})
			s.launch(httptest.NewRecorder(), "stop", func() error { close(finished); return nil })
			s.op.Unlock()
			select {
			case <-finished:
			case <-time.After(time.Second):
				t.Fatal("stop could not cancel network recovery")
			}
			s.op.Lock()
			s.op.Unlock()
			if !queued || !closed || paused != tc.paused {
				t.Fatalf("queued=%v closed=%v paused=%v; wanted pause=%v", queued, closed, paused, tc.paused)
			}
		})
	}
}

func TestMissingPhysicalInterfaceClosesGateWithoutUnboundFallback(t *testing.T) {
	s, gate := interfaceMonitorServer(t)
	grantTestGate(t, gate)
	before := gate.Status()
	destination := netip.MustParseAddrPort("8.8.8.8:443")
	if before.Mode != cage.GateOpen || !gate.Allows("tcp", destination) {
		t.Fatal("fixture did not grant public egress before the network failure")
	}
	previous := physicalProxyInterface
	t.Cleanup(func() { physicalProxyInterface = previous })
	const disconnected = "physical network unavailable"
	physicalProxyInterface = func(context.Context) (string, error) { return "", errors.New(disconnected) }
	observed := s.observeProxyInterface(context.Background())
	s.op.Lock()
	s.applyProxyInterfaceObservation(observed)
	s.op.Unlock()
	after := gate.Status()
	if after.Mode != cage.GateClosed || after.Reason != disconnected || after.Epoch <= before.Epoch ||
		gate.Allows("tcp", destination) || s.networkPaused || !s.proxyNetworkLost || s.jobs.snapshot().Running {
		t.Fatalf("physical network failure did not revoke public egress: %+v", after)
	}
	data, _ := os.ReadFile(filepath.Join(s.profile, "proxy", "config.yaml"))
	if !strings.Contains(string(data), "interface-name: en0") {
		t.Fatal("missing uplink removed the existing binding")
	}
}

func TestInterfaceRecoveryRetainsFailureForRetry(t *testing.T) {
	s, gate := interfaceMonitorServer(t)
	physical, validate := physicalProxyInterface, validateProxyCore
	t.Cleanup(func() { physicalProxyInterface, validateProxyCore = physical, validate })
	physicalProxyInterface = func(context.Context) (string, error) { return "en0", nil }
	validateProxyCore = func(context.Context, string, managedproxy.Store) error {
		return errors.New("代理配置验证失败")
	}
	s.proxyNetworkLost = true
	s.safety.monitorError = "old interface unavailable"
	s.applyProxyInterfaceObservation(s.observeProxyInterface(context.Background()))
	failed := awaitJobIdle(t, &s.jobs)
	s.op.Lock()
	if failed.Error == "" {
		t.Fatal("rebind failure did not finish", failed)
	}
	s.mu.Lock()
	if !s.proxyNetworkLost || !strings.Contains(s.safety.monitorError, "代理配置验证失败") || gate.Status().Mode != cage.GateClosed {
		t.Fatal("failed rebind lost its pending state or retained a stale error", s.proxyNetworkLost, s.safety.monitorError)
	}
	s.mu.Unlock()
	s.applyProxyInterfaceObservation(s.observeProxyInterface(context.Background()))
	if s.jobs.snapshot().ID != failed.ID {
		t.Fatal("recovery retried without waiting")
	}
	s.mu.Lock()
	s.proxyNetworkRetry = time.Now().Add(-time.Second)
	s.mu.Unlock()
	s.applyProxyInterfaceObservation(s.observeProxyInterface(context.Background()))
	s.op.Unlock()
	retried := awaitJobIdle(t, &s.jobs)
	if retried.ID == failed.ID || retried.Error == "" {
		t.Fatal("same interface was not retried after the failure", retried)
	}
	s.op.Lock()
	defer s.op.Unlock()
	path := filepath.Join(s.instanceDir(), "cage-running.json")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	s.proxyNetworkRetry = time.Time{}
	s.applyProxyInterfaceObservation(s.observeProxyInterface(context.Background()))
	if s.jobs.snapshot().ID != retried.ID {
		t.Fatal("stopped environment queued another rebind")
	}
}

func TestInterfaceRecoveryClearsPendingOnlyAfterSuccessfulApply(t *testing.T) {
	s, gate := interfaceMonitorServer(t)
	physical, validate, start := physicalProxyInterface, validateProxyCore, startProxyCore
	t.Cleanup(func() { physicalProxyInterface, validateProxyCore, startProxyCore = physical, validate, start })
	physicalProxyInterface = func(context.Context) (string, error) { return "en0", nil }
	validateProxyCore = func(context.Context, string, managedproxy.Store) error { return nil }
	startProxyCore = func(context.Context, string, managedproxy.Store) error { return nil }
	before := gate.Status()
	s.networkPaused, s.proxyNetworkLost = true, true
	s.safety.monitorError = "物理网卡暂时不可用"
	s.applyProxyInterfaceObservation(s.observeProxyInterface(context.Background()))
	job := awaitJobIdle(t, &s.jobs)
	s.op.Lock()
	defer s.op.Unlock()
	if job.Error != "" || s.proxyNetworkLost || !s.proxyNetworkRetry.IsZero() || s.safety.monitorError != "" {
		t.Fatal("successful rebind left outage pending", job)
	}
	cfg, err := loadConfig(s.configPath)
	if err != nil || gate.Status().Configuration != cfg.Fingerprint() || gate.Status().RunID != before.RunID || !s.vmRunning() {
		t.Fatal("rebind did not preserve the running environment", err)
	}
	if !s.networkPaused || gate.Status().Mode != cage.GateClosed {
		t.Fatal("rebind overrode the manual pause")
	}
}

func TestPhysicalInterfaceObservationIsDiscardedAfterNetworkChange(t *testing.T) {
	previous := physicalProxyInterface
	physicalProxyInterface = func(context.Context) (string, error) { return "", errors.New("old physical network unavailable") }
	t.Cleanup(func() { physicalProxyInterface = previous })
	for _, changed := range []string{"configuration", "job"} {
		t.Run(changed, func(t *testing.T) {
			s, gate := interfaceMonitorServer(t)
			grantTestGate(t, gate)
			observed := s.observeProxyInterface(context.Background())
			if changed == "configuration" {
				cfg, err := loadConfig(s.configPath)
				if err != nil {
					t.Fatal(err)
				}
				cfg.Timezone = "Etc/GMT+1"
				if err := writePrivate(s.configPath, cfg); err != nil {
					t.Fatal(err)
				}
			} else {
				s.setJobForTest(Job{ID: "completed-during-probe"})
			}
			s.op.Lock()
			s.applyProxyInterfaceObservation(observed)
			s.op.Unlock()
			if gate.Status().Mode != cage.GateOpen || s.proxyNetworkLost || s.safety.monitorError != "" {
				t.Fatal("a stale interface result revoked the current network state")
			}
		})
	}
}

// markTestVMRunning records this test process as the local VM's owner.
func markTestVMRunning(t *testing.T, s *Server) {
	t.Helper()
	if err := writePrivate(filepath.Join(s.instanceDir(), "cage-running.json"), map[string]int{"pid": os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	if !s.vmRunning() {
		t.Fatal("test VM record was not accepted")
	}
}

// A stopped local VM sends no traffic through the proxy, and starting it
// checks and rebinds the interface; the monitor does not read host routes.
func TestStoppedVMSkipsPhysicalInterfaceProbe(t *testing.T) {
	s := testServer(t)
	previous := physicalProxyInterface
	probes := 0
	physicalProxyInterface = func(context.Context) (string, error) { probes++; return "en0", nil }
	defer func() { physicalProxyInterface = previous }()
	if observed := s.observeProxyInterface(context.Background()); probes != 0 || observed.configuration != "" {
		t.Fatalf("stopped VM probed the host route: probes=%d observed=%+v", probes, observed)
	}
	markTestVMRunning(t, s)
	if s.observeProxyInterface(context.Background()); probes != 1 {
		t.Fatalf("running VM was not observed: probes=%d", probes)
	}
}

func TestNodeRouteInterfaceDriftRevokesGateAndRebinds(t *testing.T) {
	prevPhysical, prevMatches := physicalProxyInterface, proxyBindingMatches
	t.Cleanup(func() {
		physicalProxyInterface = prevPhysical
		proxyBindingMatches = prevMatches
	})
	s, gate := interfaceMonitorServer(t)
	grantTestGate(t, gate)
	// Physical interface stays en0, while the per-node route interface (e.g.
	// Tailscale) has drifted out of sync with config.yaml.
	physicalProxyInterface = func(context.Context) (string, error) { return "en0", nil }
	proxyBindingMatches = func(string, string) bool { return false }

	observed := s.observeProxyInterface(context.Background())
	s.op.Lock()
	s.applyProxyInterfaceObservation(observed)
	s.mu.Lock()
	queued := s.jobs.snapshot().Kind == "proxy-network" && s.jobs.snapshot().Running
	s.mu.Unlock()
	status := gate.Status()
	finished := make(chan struct{})
	s.launch(httptest.NewRecorder(), "stop", func() error { close(finished); return nil })
	s.op.Unlock()
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("stop could not cancel route-interface recovery")
	}
	s.op.Lock()
	s.op.Unlock()
	if !queued || status.Mode != cage.GateClosed || !strings.Contains(status.Reason, "路由接口") {
		t.Fatalf("queued=%v gate=%+v", queued, status)
	}
}

func TestStoppedVMDeadInterfaceAutoRebindsRunningCore(t *testing.T) {
	s, _ := interfaceMonitorServer(t)
	if err := os.Remove(filepath.Join(s.instanceDir(), "cage-running.json")); err != nil {
		t.Fatal(err)
	}
	prevPhysical, prevAvailable, prevRunning, prevValidate, prevStart :=
		physicalProxyInterface, proxyInterfaceAvailable, proxyInterfaceCoreRunning, validateProxyCore, startProxyCore
	t.Cleanup(func() {
		physicalProxyInterface, proxyInterfaceAvailable, proxyInterfaceCoreRunning, validateProxyCore, startProxyCore =
			prevPhysical, prevAvailable, prevRunning, prevValidate, prevStart
	})
	probes := 0
	physicalProxyInterface = func(context.Context) (string, error) { probes++; return "wlp4s0", nil }
	proxyInterfaceAvailable = func(name string) bool { return name == "en0" }
	proxyInterfaceCoreRunning = func(context.Context, string, managedproxy.Store) bool { return true }
	validateProxyCore = func(context.Context, string, managedproxy.Store) error { return nil }
	rebound := false
	startProxyCore = func(_ context.Context, profile string, _ managedproxy.Store) error {
		rebound = true
		return os.WriteFile(filepath.Join(profile, "proxy", "config.yaml"), []byte("interface-name: wlp4s0\n"), 0600)
	}

	// While en0 is still available, idle stopped-VM ticks skip physical probing.
	if observed := s.observeProxyInterface(context.Background()); probes != 0 || observed.configuration != "" {
		t.Fatalf("healthy stopped VM probed host route: probes=%d observed=%+v", probes, observed)
	}

	// Once en0 disappears while the core is running, the monitor detects the
	// replacement uplink and automatically rebinds the core.
	proxyInterfaceAvailable = func(string) bool { return false }
	observed := s.observeProxyInterface(context.Background())
	if probes != 1 || !observed.stoppedCoreDeadInterface || observed.name != "wlp4s0" {
		t.Fatalf("dead interface not observed: probes=%d observed=%+v", probes, observed)
	}
	s.op.Lock()
	s.applyProxyInterfaceObservation(observed)
	s.op.Unlock()
	job := awaitJobIdle(t, &s.jobs)
	if job.Error != "" || !rebound {
		t.Fatalf("stopped-VM dead interface did not rebind: rebound=%v job=%+v", rebound, job)
	}
	if bound, err := managedproxy.BoundInterface(filepath.Join(s.profile, "proxy", "config.yaml")); err != nil || bound != "wlp4s0" {
		t.Fatalf("bound interface after rebind = %q (%v), want wlp4s0", bound, err)
	}
}

func TestEnsureProxyInterfaceBeforeUseRebindsStoppedAndReportsRunningVM(t *testing.T) {
	s, _ := interfaceMonitorServer(t)
	prevPhysical, prevRunning, prevStart := physicalProxyInterface, proxyInterfaceCoreRunning, startProxyCore
	t.Cleanup(func() {
		physicalProxyInterface, proxyInterfaceCoreRunning, startProxyCore = prevPhysical, prevRunning, prevStart
	})
	physicalProxyInterface = func(context.Context) (string, error) { return "wlp4s0", nil }
	proxyInterfaceCoreRunning = func(context.Context, string, managedproxy.Store) bool { return true }
	restarts := 0
	startProxyCore = func(_ context.Context, profile string, _ managedproxy.Store) error {
		restarts++
		return os.WriteFile(filepath.Join(profile, "proxy", "config.yaml"), []byte("interface-name: wlp4s0\n"), 0600)
	}

	// While VM is running, do not restart behind the gate; return StaleInterfaceError.
	err := s.ensureProxyInterfaceBeforeUse(context.Background())
	var stale *managedproxy.StaleInterfaceError
	if !errors.As(err, &stale) || restarts != 0 {
		t.Fatalf("running VM got err=%v restarts=%d, want StaleInterfaceError and 0 restarts", err, restarts)
	}

	// /api/proxy/logs surfaces the stale-interface diagnostic clearly.
	w := request(s, "GET", "/api/proxy/logs", s.origin, "", true)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "en0") || !strings.Contains(w.Body.String(), "wlp4s0") {
		t.Fatalf("proxy logs missing stale-interface warning: %d %s", w.Code, w.Body.String())
	}

	// With VM stopped, explicit probe/delay use automatically rebinds the core.
	if err := os.Remove(filepath.Join(s.instanceDir(), "cage-running.json")); err != nil {
		t.Fatal(err)
	}
	if err := s.ensureProxyInterfaceBeforeUse(context.Background()); err != nil || restarts != 1 {
		t.Fatalf("stopped VM rebind failed: err=%v restarts=%d", err, restarts)
	}
	// Now bound to wlp4s0, subsequent checks are a fast-path no-op.
	if err := s.ensureProxyInterfaceBeforeUse(context.Background()); err != nil || restarts != 1 {
		t.Fatalf("already-rebound check restarted again: err=%v restarts=%d", err, restarts)
	}
}

func TestSettingsProbeRebindsActiveCoreOnlyWithoutBootstrapPreflight(t *testing.T) {
	s, _ := interfaceMonitorServer(t)
	if err := os.Remove(filepath.Join(s.instanceDir(), "cage-running.json")); err != nil {
		t.Fatal(err)
	}
	p, err := managedproxy.Load(s.profile)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Import("src", "", []byte(`proxies: [{name: node-a, type: socks5, server: node.example.com, port: 1080}]`), "src", 0, ""); err != nil {
		t.Fatal(err)
	}
	p.Selected = p.Sources[0].Nodes[0].ID
	p.Revision = managedproxy.Token()
	p.BootstrapDNS = []string{"https://1.1.1.1/dns-query"}
	p.GuestDNS = []string{"https://1.1.1.1/dns-query"}
	if err := p.Save(s.profile); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig(s.configPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ProxyURL = p.Endpoint()
	cfg.ProxyRevision = p.Revision
	cfg.DNS = cage.NewDNSOptions(nil, []string{"https://1.1.1.1/dns-query"}, false)
	if err := writePrivate(s.configPath, cfg); err != nil {
		t.Fatal(err)
	}
	if err := cage.SaveDNSOptions(s.configPath, cfg.DNS); err != nil {
		t.Fatal(err)
	}

	prevPhysical, prevRunning, prevStart := physicalProxyInterface, proxyInterfaceCoreRunning, startProxyCore
	prevPreflight, prevProbe := startPreflightProxy, probeEnvironmentLocation
	t.Cleanup(func() {
		physicalProxyInterface, proxyInterfaceCoreRunning, startProxyCore = prevPhysical, prevRunning, prevStart
		startPreflightProxy, probeEnvironmentLocation = prevPreflight, prevProbe
	})

	const preflightEndpoint = "socks5://cage:preflight@127.0.0.1:19877"
	restarts := 0
	preflights := 0
	activeProbes := 0
	physicalProxyInterface = func(context.Context) (string, error) { return "wlp4s0", nil }
	startProxyCore = func(_ context.Context, profile string, _ managedproxy.Store) error {
		restarts++
		return os.WriteFile(filepath.Join(profile, "proxy", "config.yaml"), []byte("interface-name: wlp4s0\n"), 0600)
	}
	startPreflightProxy = func(context.Context, string, managedproxy.Store, string) (*managedproxy.PreflightProxy, error) {
		preflights++
		return &managedproxy.PreflightProxy{Endpoint: preflightEndpoint}, nil
	}
	probeEnvironmentLocation = func(_ context.Context, c cage.Config, _ Preferences) (Location, error) {
		if c.ProxyURL == preflightEndpoint {
			return Location{IP: "8.8.8.8", CountryCode: "US", CheckedAt: time.Now()}, nil
		}
		activeProbes++
		return Location{IP: "1.1.1.1", CountryCode: "US", CheckedAt: time.Now()}, nil
	}

	// Candidate bootstrap DNS probe uses isolated preflight core without restarting the active core.
	candidateView := settingsView(cfg, s.preferences)
	candidateView.DNSBootstrapURLs = []string{"https://223.6.6.6/dns-query"}
	body, _ := json.Marshal(candidateView)
	w := request(s, "POST", "/api/settings/probe", s.origin, string(body), true)
	if w.Code != 200 || preflights != 1 || restarts != 0 {
		t.Fatalf("candidate preflight probe got code=%d preflights=%d restarts=%d body=%s", w.Code, preflights, restarts, w.Body.String())
	}

	// No managed core is listening. An ordinary probe should explain how to start it.
	ordinaryView := settingsView(cfg, s.preferences)
	body, _ = json.Marshal(ordinaryView)
	w = request(s, "POST", "/api/settings/probe", s.origin, string(body), true)
	if w.Code != 400 || !strings.Contains(w.Body.String(), "内置代理未就绪") || !strings.Contains(w.Body.String(), "请先启动环境") || activeProbes != 0 || restarts != 0 || preflights != 1 {
		t.Fatalf("stopped core probe got code=%d probes=%d preflights=%d restarts=%d body=%s", w.Code, activeProbes, preflights, restarts, w.Body.String())
	}
	// With the core running, rebind its stale interface before probing.
	proxyInterfaceCoreRunning = func(context.Context, string, managedproxy.Store) bool { return true }
	w = request(s, "POST", "/api/settings/probe", s.origin, string(body), true)
	if w.Code != 200 || preflights != 1 || restarts != 1 {
		t.Fatalf("ordinary probe got code=%d preflights=%d restarts=%d body=%s", w.Code, preflights, restarts, w.Body.String())
	}
}

// A missing uplink recorded while the VM is stopped is resolved by the same
// interface returning; errors from other causes are kept.
func TestStoppedVMClearsMissingUplinkWhenBoundInterfaceReturns(t *testing.T) {
	prevPhysical, prevAvailable, prevRunning := physicalProxyInterface, proxyInterfaceAvailable, proxyInterfaceCoreRunning
	t.Cleanup(func() {
		physicalProxyInterface, proxyInterfaceAvailable, proxyInterfaceCoreRunning = prevPhysical, prevAvailable, prevRunning
	})
	proxyInterfaceCoreRunning = func(context.Context, string, managedproxy.Store) bool { return true }
	const missing = "未找到可用的物理 IPv4 网卡"
	for _, tc := range []struct {
		name, other string
	}{{"own error", ""}, {"other error", "出口检测暂时超时，正在重试；现有联网许可未延长"}} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := interfaceMonitorServer(t)
			if err := os.Remove(filepath.Join(s.instanceDir(), "cage-running.json")); err != nil {
				t.Fatal(err)
			}
			probes := 0
			physicalProxyInterface = func(context.Context) (string, error) { probes++; return "", errors.New(missing) }
			proxyInterfaceAvailable = func(string) bool { return false }
			s.op.Lock()
			defer s.op.Unlock()
			s.applyProxyInterfaceObservation(s.observeProxyInterface(context.Background()))
			if !s.proxyNetworkLost || s.safety.monitorError != missing {
				t.Fatalf("missing uplink not recorded: lost=%v error=%q", s.proxyNetworkLost, s.safety.monitorError)
			}
			if tc.other != "" {
				s.safety.monitorError = tc.other
			}
			proxyInterfaceAvailable = func(name string) bool { return name == "en0" }
			probes = 0
			observed := s.observeProxyInterface(context.Background())
			s.applyProxyInterfaceObservation(observed)
			want := tc.other
			if probes != 0 || s.proxyNetworkLost || !s.proxyNetworkRetry.IsZero() || s.safety.monitorError != want || s.jobs.snapshot().ID != "" {
				t.Fatalf("probes=%d lost=%v error=%q job=%+v; want error %q", probes, s.proxyNetworkLost, s.safety.monitorError, s.jobs.snapshot(), want)
			}
		})
	}
	t.Run("other cause", func(t *testing.T) {
		s, _ := interfaceMonitorServer(t)
		if err := os.Remove(filepath.Join(s.instanceDir(), "cage-running.json")); err != nil {
			t.Fatal(err)
		}
		proxyInterfaceAvailable = func(string) bool { return true }
		s.proxyNetworkLost, s.safety.monitorError = true, "旧代理核心尚未停止"
		observed := s.observeProxyInterface(context.Background())
		s.op.Lock()
		s.applyProxyInterfaceObservation(observed)
		s.op.Unlock()
		if observed.configuration != "" || !s.proxyNetworkLost || s.safety.monitorError != "旧代理核心尚未停止" {
			t.Fatalf("cleared an outage owned by another cause: %+v lost=%v", observed, s.proxyNetworkLost)
		}
	})
}

func stubCountedPhysicalInterface(t *testing.T, name string) (*atomic.Int32, chan struct{}) {
	t.Helper()
	prevPhysical, prevAvailable, prevRunning := physicalProxyInterface, proxyInterfaceAvailable, proxyInterfaceCoreRunning
	t.Cleanup(func() {
		physicalProxyInterface, proxyInterfaceAvailable, proxyInterfaceCoreRunning = prevPhysical, prevAvailable, prevRunning
	})
	calls := new(atomic.Int32)
	release := make(chan struct{})
	physicalProxyInterface = func(context.Context) (string, error) {
		calls.Add(1)
		<-release
		return name, nil
	}
	proxyInterfaceAvailable = func(string) bool { return true }
	proxyInterfaceCoreRunning = func(context.Context, string, managedproxy.Store) bool { return true }
	return calls, release
}

func TestEnsureProxyInterfaceBeforeUseCoalescesConcurrentChecks(t *testing.T) {
	s, _ := interfaceMonitorServer(t)
	calls, release := stubCountedPhysicalInterface(t, "en0")
	const callers = 8
	errs := make(chan error, callers)
	for range callers {
		go func() { errs <- s.ensureProxyInterfaceBeforeUse(context.Background()) }()
	}
	time.Sleep(50 * time.Millisecond)
	close(release)
	for range callers {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if err := s.ensureProxyInterfaceBeforeUse(context.Background()); err != nil || calls.Load() != 1 {
		t.Fatalf("burst ran %d binding checks (err=%v), want 1", calls.Load(), err)
	}

	// A vanished bound interface, a rewritten core config and an explicit
	// invalidation each force a fresh check.
	proxyInterfaceAvailable = func(string) bool { return false }
	_ = s.ensureProxyInterfaceBeforeUse(context.Background())
	proxyInterfaceAvailable = func(string) bool { return true }
	if calls.Load() != 2 {
		t.Fatalf("vanished interface reused the cached pass: calls=%d", calls.Load())
	}
	path := filepath.Join(s.profile, "proxy", "config.yaml")
	data, _ := os.ReadFile(path)
	if err := os.WriteFile(path, append(data, "# rebound\n"...), 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.ensureProxyInterfaceBeforeUse(context.Background()); err != nil || calls.Load() != 3 {
		t.Fatalf("rewritten core config reused the cached pass: calls=%d err=%v", calls.Load(), err)
	}
	s.invalidateProxyBindingCheck()
	if err := s.ensureProxyInterfaceBeforeUse(context.Background()); err != nil || calls.Load() != 4 {
		t.Fatalf("invalidation reused the cached pass: calls=%d err=%v", calls.Load(), err)
	}
}

func TestProxyInterfaceRebindInvalidatesBindingCheck(t *testing.T) {
	s, _ := interfaceMonitorServer(t)
	if err := os.Remove(filepath.Join(s.instanceDir(), "cage-running.json")); err != nil {
		t.Fatal(err)
	}
	calls, release := stubCountedPhysicalInterface(t, "en0")
	close(release)
	prevValidate, prevStart := validateProxyCore, startProxyCore
	t.Cleanup(func() { validateProxyCore, startProxyCore = prevValidate, prevStart })
	validateProxyCore = func(context.Context, string, managedproxy.Store) error { return nil }
	// Leave config.yaml untouched so only the rebind itself drops the pass.
	startProxyCore = func(context.Context, string, managedproxy.Store) error { return nil }
	for range 2 {
		if err := s.ensureProxyInterfaceBeforeUse(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("calls=%d before rebind, want 1", calls.Load())
	}
	if _, err := s.submitJob("proxy-network", s.rebindProxyInterface); err != nil {
		t.Fatal(err)
	}
	if job := awaitJobIdle(t, &s.jobs); job.Error != "" {
		t.Fatal(job)
	}
	if err := s.ensureProxyInterfaceBeforeUse(context.Background()); err != nil || calls.Load() != 2 {
		t.Fatalf("rebind kept the cached pass: calls=%d err=%v", calls.Load(), err)
	}
}

// Siblings share the rebind; a cancelled request neither aborts the core
// restart nor makes the others fail.
func TestEnsureProxyInterfaceRebindIsSharedAndDetachedFromRequest(t *testing.T) {
	s, _ := interfaceMonitorServer(t)
	if err := os.Remove(filepath.Join(s.instanceDir(), "cage-running.json")); err != nil {
		t.Fatal(err)
	}
	prevPhysical, prevRunning, prevStart := physicalProxyInterface, proxyInterfaceCoreRunning, startProxyCore
	t.Cleanup(func() {
		physicalProxyInterface, proxyInterfaceCoreRunning, startProxyCore = prevPhysical, prevRunning, prevStart
	})
	physicalProxyInterface = func(context.Context) (string, error) { return "wlp4s0", nil }
	proxyInterfaceCoreRunning = func(context.Context, string, managedproxy.Store) bool { return true }
	var restarts atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	startErr := make(chan error, 1)
	startProxyCore = func(ctx context.Context, profile string, _ managedproxy.Store) error {
		restarts.Add(1)
		close(started)
		<-release
		if ctx.Err() != nil {
			startErr <- ctx.Err()
			return ctx.Err()
		}
		startErr <- nil
		return os.WriteFile(filepath.Join(profile, "proxy", "config.yaml"), []byte("interface-name: wlp4s0\n"), 0600)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancelled := make(chan error, 1)
	go func() { cancelled <- s.ensureProxyInterfaceBeforeUse(ctx) }()
	<-started
	sibling := make(chan error, 1)
	go func() { sibling <- s.ensureProxyInterfaceBeforeUse(context.Background()) }()
	cancel()
	if err := <-cancelled; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled request returned %v", err)
	}
	close(release)
	if err := <-startErr; err != nil {
		t.Fatalf("request cancellation reached the core restart: %v", err)
	}
	if err := <-sibling; err != nil || restarts.Load() != 1 {
		t.Fatalf("sibling err=%v restarts=%d, want shared rebind", err, restarts.Load())
	}
	if err := s.ensureProxyInterfaceBeforeUse(context.Background()); err != nil || restarts.Load() != 1 {
		t.Fatalf("rebound core restarted again: err=%v restarts=%d", err, restarts.Load())
	}
}

func TestSettingsProbeHTTPReportsTimeoutWithoutClosingGrant(t *testing.T) {
	s, gate := grantedToolUpdateServer(t)
	s.setJobForTest(Job{})
	cfg, err := loadConfig(s.configPath)
	if err != nil {
		t.Fatal(err)
	}
	before := gate.Status()
	s.publishGate(before)
	prevPhysical, prevProbe := physicalProxyInterface, probeEnvironmentLocation
	t.Cleanup(func() { physicalProxyInterface, probeEnvironmentLocation = prevPhysical, prevProbe })
	physicalProxyInterface = func(context.Context) (string, error) { return "en0", nil }
	probeEnvironmentLocation = func(context.Context, cage.Config, Preferences) (Location, error) {
		return Location{}, cage.ErrExitProbeTimeout
	}
	body, err := json.Marshal(settingsView(cfg, s.preferences))
	if err != nil {
		t.Fatal(err)
	}
	w := request(s, "POST", "/api/settings/probe", s.origin, string(body), true)
	after := gate.Status()
	if w.Code != 400 || !strings.Contains(w.Body.String(), transientExitProbeMessage) || after.Epoch != before.Epoch || !after.Until.Equal(before.Until) {
		t.Fatalf("probe response %d %s, gate %s -> %s", w.Code, w.Body.String(), before.Mode, after.Mode)
	}
}

// A successful process start is not a successful recovery. Exercise the path
// through applyProxy and its subsequent, failing safety check (#1612).
func TestInterfaceRecoveryBacksOffAfterCoreStartAndStops(t *testing.T) {
	s, gate := interfaceMonitorServer(t)
	physical, validate, start, stop := physicalProxyInterface, validateProxyCore, startProxyCore, stopProxyCore
	t.Cleanup(func() {
		physicalProxyInterface, validateProxyCore, startProxyCore, stopProxyCore = physical, validate, start, stop
	})
	nic := "en7"
	physicalProxyInterface = func(context.Context) (string, error) { return nic, nil }
	validateProxyCore = func(context.Context, string, managedproxy.Store) error { return nil }
	stopProxyCore = func(string) error { return nil }
	starts := 0
	startProxyCore = func(context.Context, string, managedproxy.Store) error {
		starts++
		s.mu.Lock()
		s.storageRecoveryError = "test: runtime unavailable"
		s.mu.Unlock()
		return nil
	}
	attempt := func() Job {
		t.Helper()
		s.op.Lock()
		s.mu.Lock()
		s.storageRecoveryError = ""
		s.mu.Unlock()
		s.applyProxyInterfaceObservation(s.observeProxyInterface(t.Context()))
		s.op.Unlock()
		job := awaitJobIdle(t, &s.jobs)
		s.op.Lock()
		s.op.Unlock()
		return job
	}
	var last Job
	for i, seconds := range []int{15, 30, 60, 120, 0} {
		before := time.Now()
		job := attempt()
		if job.ID == last.ID || job.Error == "" || starts != i+1 || gate.Status().Mode != cage.GateClosed {
			t.Fatalf("attempt %d: starts=%d job=%+v", i+1, starts, job)
		}
		last = job
		s.mu.Lock()
		retry, monitor := s.proxyNetworkRetry, s.safety.monitorError
		s.proxyNetworkRetry = time.Time{} // simulate expiry without sleeping
		s.mu.Unlock()
		if seconds > 0 && retry.Before(before.Add(time.Duration(seconds)*time.Second)) {
			t.Fatalf("attempt %d retried after %s, expected %ds", i+1, retry.Sub(before), seconds)
		}
		if seconds == 0 && (!retry.IsZero() || !strings.Contains(monitor, "自动重试已停止")) {
			t.Fatalf("stop not visible: %s, retry %v", monitor, retry)
		}
	}
	if job := attempt(); job.ID != last.ID || starts != 5 {
		t.Fatalf("retry cap ineffective: %d starts", starts)
	}
	nic = "en9"
	if job := attempt(); job.ID == last.ID || starts != 6 {
		t.Fatal("new interface did not retry")
	}
}
