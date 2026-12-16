package workbench

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
)

func TestMissingEgressNICIsRejectedWithoutSwitching(t *testing.T) {
	s := testServer(t)
	if err := os.MkdirAll(filepath.Join(s.profile, "proxy"), 0700); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(s.profile, "proxy", "config.yaml")
	if err := os.WriteFile(configPath, []byte("interface-name: Ethernet\n"), 0600); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(s.configPath)
	if err != nil {
		t.Fatal(err)
	}
	started := false
	prevStart := startProxyCore
	t.Cleanup(func() { startProxyCore = prevStart })
	startProxyCore = func(context.Context, string, managedproxy.Store) error {
		started = true
		return nil
	}

	old, err := cage.Load(s.configPath)
	if err != nil {
		t.Fatal(err)
	}
	next := settingsView(old, s.preferences)
	next.EgressInterface = "cage-missing-nic"
	cfg, prefs, err := proposedSettings(next, old, s.profile)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.apply(savedProfile{Config: cfg, Preferences: prefs}, false); err == nil || !strings.Contains(err.Error(), "不存在") || !strings.Contains(err.Error(), "不会改用其他网卡") {
		t.Fatalf("missing NIC was accepted: %v", err)
	}
	if started {
		t.Fatal("invalid egress NIC started or rebound the proxy")
	}
	after, err := os.ReadFile(s.configPath)
	if err != nil || string(after) != string(before) {
		t.Fatal("rejected NIC changed the saved configuration")
	}
	saved, err := os.ReadFile(filepath.Join(s.profile, "workbench.json"))
	if err == nil && strings.Contains(string(saved), "cage-missing-nic") {
		t.Fatalf("rejected NIC was stored: %s", saved)
	}
	data, err := os.ReadFile(configPath)
	if err != nil || strings.Contains(string(data), "interface-name:") && !strings.Contains(string(data), "interface-name: Ethernet") {
		t.Fatalf("binding was switched: %s %v", data, err)
	}
}

func TestManualEgressNICIsSavedAndRebindsTheCore(t *testing.T) {
	s := testServer(t)
	old, err := cage.Load(s.configPath)
	if err != nil {
		t.Fatal(err)
	}
	nics, err := managedproxy.ListHostNICs(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	name := ""
	for _, nic := range nics {
		if nic.Up && nic.IPv4 {
			name = nic.Name
			break
		}
	}
	if name == "" {
		t.Skip("this host has no up IPv4 NIC to save as a manual egress")
	}
	prevValidate, prevStart := validateProxyCore, startProxyCore
	t.Cleanup(func() {
		validateProxyCore, startProxyCore = prevValidate, prevStart
	})
	validateProxyCore = func(context.Context, string, managedproxy.Store) error { return nil }
	rebound := false
	startProxyCore = func(context.Context, string, managedproxy.Store) error {
		rebound = true
		return nil
	}
	next := settingsView(old, s.preferences)
	next.EgressInterface = name
	cfg, prefs, err := proposedSettings(next, old, s.profile)
	if err != nil || prefs.EgressInterface != name {
		t.Fatalf("prefs=%q err=%v", prefs.EgressInterface, err)
	}
	if err := s.apply(savedProfile{Config: cfg, Preferences: prefs}, false); err != nil {
		t.Fatal(err)
	}
	if !rebound {
		t.Fatal("saving a manual NIC did not rebind the proxy core")
	}
	if s.preferences.EgressInterface != name {
		t.Fatalf("memory preference = %q", s.preferences.EgressInterface)
	}
	raw, err := os.ReadFile(filepath.Join(s.profile, "workbench.json"))
	var saved Preferences
	if err != nil || json.Unmarshal(raw, &saved) != nil || saved.EgressInterface != name {
		t.Fatalf("preference not stored: %s %v", raw, err)
	}
}

func TestLegacySettingsClientKeepsEgressNIC(t *testing.T) {
	s := testServer(t)
	s.preferences.EgressInterface = "Wi-Fi 2"
	old, err := cage.Load(s.configPath)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(settingsView(old, Preferences{Keyboard: "mac"}))
	if err != nil {
		t.Fatal(err)
	}
	var legacy map[string]any
	if err := json.Unmarshal(body, &legacy); err != nil {
		t.Fatal(err)
	}
	delete(legacy, "egress_interface")
	body, err = json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/api/settings", strings.NewReader(string(body)))
	r.Header.Set("Content-Type", "application/json")
	v, ok := s.proposed(w, r)
	if !ok || v.Preferences.EgressInterface != "Wi-Fi 2" {
		t.Fatalf("legacy client erased the NIC: ok=%v nic=%q body=%s", ok, v.Preferences.EgressInterface, w.Body.String())
	}
}

func TestHostInterfaceListRequiresSession(t *testing.T) {
	s := testServer(t)
	if w := request(s, "GET", "/api/host/interfaces", "", "", false); w.Code != 401 {
		t.Fatalf("unauthenticated list: %d", w.Code)
	}
	w := request(s, "GET", "/api/host/interfaces", "", "", true)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"interfaces"`) {
		t.Fatalf("list status=%d body=%s", w.Code, w.Body.String())
	}
}

func TestInvalidManualNICClosesGateWithoutRebinding(t *testing.T) {
	s, gate := interfaceMonitorServer(t)
	grantTestGate(t, gate)
	before := gate.Status()
	s.preferences.EgressInterface = "cage-missing-nic"
	called := false
	prevPhysical := physicalProxyInterface
	t.Cleanup(func() { physicalProxyInterface = prevPhysical })
	physicalProxyInterface = func(context.Context) (string, error) {
		called = true
		return "Ethernet", nil
	}
	observed := s.observeProxyInterface(context.Background())
	s.op.Lock()
	s.applyProxyInterfaceObservation(observed)
	s.op.Unlock()
	after := gate.Status()
	if called {
		t.Fatal("invalid manual NIC fell back to automatic selection")
	}
	if after.Mode != cage.GateClosed || !strings.Contains(after.Reason, "不存在") || !strings.Contains(after.Reason, "不会改用其他网卡") || s.jobs.snapshot().Running {
		t.Fatalf("gate=%+v job=%+v", after, s.jobs.snapshot())
	}
	if after.Epoch <= before.Epoch {
		t.Fatal("closed gate did not advance")
	}
	data, err := os.ReadFile(filepath.Join(s.profile, "proxy", "config.yaml"))
	if err != nil || !strings.Contains(string(data), "interface-name: en0") {
		t.Fatalf("binding changed: %s %v", data, err)
	}
}

// #1595: the old NIC can be offline. A draft switching back to automatic
// must still be testable and must not pass based on the old core's exit.
func TestEgressChangeProbesCandidateBeforeSaving(t *testing.T) {
	s := testServer(t)
	s.preferences.EgressInterface = "offline-nic"
	old, err := loadConfig(s.configPath)
	if err != nil {
		t.Fatal(err)
	}
	next := settingsView(old, s.preferences)
	next.EgressInterface = ""
	next.ExitPolicy = cage.ExitPolicy{Mode: "static", IP: "8.8.8.8"}
	body, _ := json.Marshal(next)
	var preflights, probes int
	oldStart, oldProbe := startPreflightProxy, probeEnvironmentLocation
	t.Cleanup(func() { startPreflightProxy, probeEnvironmentLocation = oldStart, oldProbe })
	const endpoint = "socks5://candidate@127.0.0.1:9988"
	startPreflightProxy = func(_ context.Context, _ string, _ managedproxy.Store, selected string) (*managedproxy.PreflightProxy, error) {
		if selected != "" {
			t.Fatalf("candidate inherited stale NIC %q", selected)
		}
		preflights++
		return &managedproxy.PreflightProxy{Endpoint: endpoint}, nil
	}
	probeEnvironmentLocation = func(_ context.Context, cfg cage.Config, _ Preferences) (Location, error) {
		probes++
		if cfg.ProxyURL != endpoint {
			t.Error("draft validated against the previously bound core")
		}
		return Location{IP: "1.1.1.1", CountryCode: "US"}, nil
	}
	w := request(s, "POST", "/api/settings/probe", s.origin, string(body), true)
	if w.Code != 200 || preflights != 1 || probes != 1 {
		t.Errorf("candidate probe failed: %d %s", w.Code, w.Body.String())
	}
	oldDNS := checkDNSFunc
	t.Cleanup(func() { checkDNSFunc = oldDNS })
	checkedDNS := false
	checkDNSFunc = func(_ context.Context, cfg cage.Config) (cage.DNSCheckResult, error) {
		checkedDNS = cfg.ProxyURL == endpoint
		return cage.DNSCheckResult{}, nil
	}
	w = request(s, "POST", "/api/settings/dns-check", s.origin, string(body), true)
	if w.Code != 200 || !checkedDNS || preflights != 2 {
		t.Errorf("DNS check did not use candidate: %d %s", w.Code, w.Body.String())
	}
	cfg, prefs, err := proposedSettings(next, old, s.profile)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.apply(savedProfile{Config: cfg, Preferences: prefs}, true); err == nil || preflights != 3 || probes != 2 {
		t.Fatalf("wrong exit accepted or skipped candidate check: error=%v preflights=%d probes=%d", err, preflights, probes)
	}
	after, err := loadConfig(s.configPath)
	if err != nil || after != old || s.preferences.EgressInterface != "offline-nic" {
		t.Fatalf("failed candidate replaced old settings: %v", err)
	}
}

// Validation normally precedes gate revocation for a node change. For a
// saved NIC change even this early failure must retire the old permission.
func TestEgressChangeClosesGateBeforeCoreValidation(t *testing.T) {
	s, gate := interfaceMonitorServer(t)
	grantTestGate(t, gate)
	s.preferences.EgressInterface = "en0"
	cfg, err := loadConfig(s.configPath)
	if err != nil {
		t.Fatal(err)
	}
	prefs := s.preferences
	prefs.EgressInterface = ""
	prev := validateProxyCore
	t.Cleanup(func() { validateProxyCore = prev })
	validated := false
	validateProxyCore = func(context.Context, string, managedproxy.Store) error {
		validated = true
		if gate.Status().Mode != cage.GateClosed {
			t.Error("previous interface remains authorized during core validation")
		}
		return context.DeadlineExceeded
	}
	err = s.apply(savedProfile{Config: cfg, Preferences: prefs}, true)
	if !validated || err == nil || gate.Status().Mode != cage.GateClosed || s.proxyRebindFailures != 0 {
		t.Fatalf("validated=%v err=%v gate=%s retries=%d", validated, err, gate.Status().Mode, s.proxyRebindFailures)
	}
}
