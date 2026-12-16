package workbench

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
)

func TestProxyImportAPIReportsPartialSuccessAndProtectsRefresh(t *testing.T) {
	s := testServer(t)
	cfg, _ := loadConfig(s.configPath)
	cfg.ProxyRevision = ""
	if err := writePrivate(s.configPath, cfg); err != nil {
		t.Fatal(err)
	}
	oldValidate, oldFetch := validateProxyCore, fetchProxySource
	t.Cleanup(func() { validateProxyCore, fetchProxySource = oldValidate, oldFetch })
	validateProxyCore = func(_ context.Context, profile string, p managedproxy.Store) error {
		_, err := p.Runtime(profile)
		return err
	}
	pin := strings.Repeat("ab", 32)
	content := `proxies:
 - {name: hopping, type: hysteria2, server: example.com, port: 35000, password: private-node-password, mport: 35000-39000, pinSHA256: "` + pin + `"}
 - {name: unsupported, type: socks5, server: example.com, port: 1080, INTERFACE_NAME: private-field-value}
 - {name: invalid, type: http, server: "https://private-endpoint/", port: 80}
`
	mutate := func(action string, input proxyInput) Job {
		t.Helper()
		body, _ := json.Marshal(input)
		w := request(s, "POST", "/api/proxy/"+action, s.origin, string(body), true)
		if w.Code != http.StatusOK {
			t.Fatal(w.Code, w.Body.String())
		}
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			job := s.jobs.snapshot()
			if !job.Running {
				return job
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("proxy import job did not finish")
		return Job{}
	}
	job := mutate("import", proxyInput{Name: "feedback", Content: content, Interval: 24})
	if job.Error != "" {
		t.Fatal(job.Error)
	}
	p, _ := managedproxy.Load(s.profile)
	src := p.Sources[1]
	wJob := request(s, "GET", "/api/agent/jobs/"+job.ID, s.origin, "", true)
	var result struct {
		Import struct {
			ID       string `json:"source_id"`
			Imported int    `json:"imported"`
			Skipped  int    `json:"skipped"`
		} `json:"proxy_import"`
	}
	if json.Unmarshal(wJob.Body.Bytes(), &result) != nil || result.Import.ID != src.ID || result.Import.Imported != 1 || result.Import.Skipped != 2 || !strings.Contains(job.Message, "已导入 1 个节点，跳过 2 个") || strings.Contains(wJob.Body.String(), "private-") {
		t.Fatalf("missing or unsafe import result: %s", wJob.Body.String())
	}
	if len(src.Nodes) != 1 || len(src.Skipped) != 2 || src.Nodes[0].Config["fingerprint"] != pin {
		t.Fatal("API import lost the valid node, certificate pin or skipped-node report")
	}
	w := request(s, "GET", "/api/proxy", s.origin, "", true)
	if w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	var view struct {
		Sources []struct {
			Skipped []managedproxy.NodeIssue `json:"skipped"`
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil || len(view.Sources[1].Skipped) != 2 || view.Sources[1].Skipped[0].Index != 2 || view.Sources[1].Skipped[1].Index != 3 {
		t.Fatal("status lost node import diagnostics", err, w.Body.String())
	}
	for _, secret := range []string{"private-node-password", "private-field-value", "private-endpoint", pin, p.Auth} {
		if strings.Contains(w.Body.String(), secret) {
			t.Fatal("status leaked subscription credentials or field values")
		}
	}
	// A later successful refresh replaces the report. An unsuccessful refresh
	// must keep that last successful source and its metadata.
	p.Sources[1].URL = "https://example.com/sub?token=private-subscription"
	p.Selected = src.Nodes[0].ID
	p.Chain = []string{p.Selected}
	if err := p.Save(s.profile); err != nil {
		t.Fatal(err)
	}
	response := strings.Split(content, " - {name: unsupported")[0]
	fetchProxySource = func(context.Context, *http.Client, string) ([]byte, string, error) {
		return []byte(response), "", nil
	}
	if job := mutate("refresh", proxyInput{ID: src.ID, HostDownload: true}); job.Error != "" {
		t.Fatal(job.Error)
	}
	before, _ := managedproxy.Load(s.profile)
	if len(before.Sources[1].Skipped) != 0 {
		t.Fatal("successful refresh retained stale skipped-node report")
	}
	response = strings.Replace(content, "mport: 35000-39000", "mport: invalid", 1) + " - {name: spare, type: http, server: example.com, port: 8080}\n"
	if job := mutate("refresh", proxyInput{ID: src.ID, HostDownload: true}); !strings.Contains(job.Error, "hopping") || !strings.Contains(job.Error, "mport") || strings.Contains(job.Error, "private-") {
		t.Fatal("refresh did not identify the skipped active exit safely", job.Error)
	}
	after, _ := managedproxy.Load(s.profile)
	if !reflect.DeepEqual(after.Sources[1].Nodes, before.Sources[1].Nodes) || after.Selected != before.Selected || !reflect.DeepEqual(after.Chain, before.Chain) || !after.Sources[1].Updated.Equal(before.Sources[1].Updated) || after.Sources[1].Error == "" {
		t.Fatal("failed refresh changed the last working nodes or route")
	}
}

func TestProxyImportAndRefreshUseBundledCoreValidation(t *testing.T) {
	if os.Getenv("CAGE_PROXY_INTEGRATION") != "1" {
		t.Skip("requires a test binary beside the bundled Mihomo")
	}
	s := testServer(t)
	cfg, _ := loadConfig(s.configPath)
	cfg.ProxyRevision = ""
	if err := writePrivate(s.configPath, cfg); err != nil {
		t.Fatal(err)
	}
	content := `proxies: [{name: feedback, type: vless, server: example.com, port: 443, uuid: 00000000-0000-4000-8000-000000000000, xudp: true, future-option: private-field-value}]`
	if err := s.changeProxy("import", proxyInput{Name: "feedback", Content: content}, nil); err != nil {
		t.Fatal(err)
	}
	before, err := managedproxy.Load(s.profile)
	if err != nil || len(before.Sources) != 2 || before.Sources[1].Nodes[0].Config["xudp"] != true {
		t.Fatal("core-compatible node was not saved", err)
	}
	src := &before.Sources[1]
	src.URL = "https://example.com/sub?token=private-subscription"
	before.Selected = src.Nodes[0].ID
	before.Chain = []string{before.Selected}
	if err := before.Save(s.profile); err != nil {
		t.Fatal(err)
	}
	oldFetch := fetchProxySource
	t.Cleanup(func() { fetchProxySource = oldFetch })
	fetchProxySource = func(context.Context, *http.Client, string) ([]byte, string, error) {
		return []byte(strings.Replace(content, "xudp: true", "xudp: {invalid: private-value}", 1)), "", nil
	}
	err = s.changeProxy("refresh", proxyInput{ID: src.ID, HostDownload: true}, nil)
	if err == nil || !strings.Contains(err.Error(), "Mihomo") || strings.Contains(err.Error(), "private-") {
		t.Fatal("core did not safely reject the invalid refresh", err)
	}
	after, err := managedproxy.Load(s.profile)
	if err != nil || !reflect.DeepEqual(after.Sources[1].Nodes, src.Nodes) || after.Selected != before.Selected || !reflect.DeepEqual(after.Chain, before.Chain) || !after.Sources[1].Updated.Equal(src.Updated) || after.Sources[1].Error == "" {
		t.Fatal("core rejection changed the last good source or active route", err)
	}
}

// #1097: the endpoint behind both the UI and the Agent's proxy.import hands a
// VLESS XHTTP node to core validation, and a core rejection saves nothing.
const xhttpImport = `proxies: [{name: xhttp, type: vless, server: example.com, port: 443, uuid: 00000000-0000-4000-8000-000000000000, tls: true, servername: example.com, network: xhttp, xhttp-opts: {mode: stream-one, path: /private-path%s}}]`

func TestProxyImportAPIValidatesVLESSXHTTPWithCore(t *testing.T) {
	s := testServer(t)
	cfg, _ := loadConfig(s.configPath)
	cfg.ProxyRevision = ""
	if err := writePrivate(s.configPath, cfg); err != nil {
		t.Fatal(err)
	}
	oldValidate := validateProxyCore
	t.Cleanup(func() { validateProxyCore = oldValidate })
	validated := 0
	validateProxyCore = func(_ context.Context, profile string, p managedproxy.Store) error {
		if _, err := p.Runtime(profile); err != nil {
			return err
		}
		var opts map[string]any
		for _, src := range p.Sources {
			for _, n := range src.Nodes {
				if n.Name == "xhttp" && n.Config["network"] == "xhttp" {
					opts, _ = n.Config["xhttp-opts"].(map[string]any)
				}
			}
		}
		if opts["mode"] != "stream-one" {
			// Runs inside the import job goroutine, so report without t.Fatal.
			t.Error("core validation did not receive the XHTTP node")
			return errors.New("missing XHTTP node")
		}
		validated++
		if _, invalid := opts["download-settings"]; invalid {
			return errors.New("随附的 Mihomo 核心未通过配置校验")
		}
		return nil
	}
	importJob := func(content string) Job {
		t.Helper()
		body, _ := json.Marshal(proxyInput{Name: "xhttp", Content: content})
		w := request(s, "POST", "/api/proxy/import", s.origin, string(body), true)
		if w.Code != http.StatusOK {
			t.Fatal(w.Code, w.Body.String())
		}
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if job := s.jobs.snapshot(); !job.Running {
				return job
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("proxy import job did not finish")
		return Job{}
	}
	before, _ := managedproxy.Load(s.profile)
	if job := importJob(fmt.Sprintf(xhttpImport, ", download-settings: {path: /private-download}")); !strings.Contains(job.Error, "Mihomo") || strings.Contains(job.Error, "private-") {
		t.Fatal("core rejection was not reported safely", job.Error)
	}
	if after, _ := managedproxy.Load(s.profile); len(after.Sources) != len(before.Sources) {
		t.Fatal("core-rejected XHTTP source was saved")
	}
	if job := importJob(fmt.Sprintf(xhttpImport, "")); job.Error != "" {
		t.Fatal(job.Error)
	}
	after, _ := managedproxy.Load(s.profile)
	src := after.Sources[len(after.Sources)-1]
	if validated != 2 || len(after.Sources) != len(before.Sources)+1 || len(src.Nodes) != 1 || len(src.Skipped) != 0 || src.Nodes[0].Config["network"] != "xhttp" {
		t.Fatal("valid XHTTP node was not saved after core validation", validated, src.Skipped)
	}
}

func TestProxyImportBundledCoreAcceptsValidAndRejectsInvalidXHTTP(t *testing.T) {
	if os.Getenv("CAGE_PROXY_INTEGRATION") != "1" {
		t.Skip("requires a test binary beside the bundled Mihomo")
	}
	s := testServer(t)
	cfg, _ := loadConfig(s.configPath)
	cfg.ProxyRevision = ""
	if err := writePrivate(s.configPath, cfg); err != nil {
		t.Fatal(err)
	}
	before, _ := managedproxy.Load(s.profile)
	err := s.changeProxy("import", proxyInput{Name: "xhttp", Content: fmt.Sprintf(xhttpImport, ", download-settings: {path: /private-download}")}, nil)
	if err == nil || !strings.Contains(err.Error(), "Mihomo") || strings.Contains(err.Error(), "private-") {
		t.Fatal("bundled core did not safely reject invalid XHTTP parameters", err)
	}
	if after, _ := managedproxy.Load(s.profile); !reflect.DeepEqual(after.Sources, before.Sources) {
		t.Fatal("core-rejected XHTTP import changed saved sources")
	}
	if err := s.changeProxy("import", proxyInput{Name: "xhttp", Content: fmt.Sprintf(xhttpImport, "")}, nil); err != nil {
		t.Fatal("bundled core rejected a valid XHTTP node", err)
	}
	after, _ := managedproxy.Load(s.profile)
	if len(after.Sources) != len(before.Sources)+1 || after.Sources[len(after.Sources)-1].Nodes[0].Config["network"] != "xhttp" {
		t.Fatal("valid XHTTP node was not saved")
	}
}

func TestProxySourceDNSRefreshAndConflictPreserveSavedConfiguration(t *testing.T) {
	s := testServer(t)
	cfg, _ := loadConfig(s.configPath)
	cfg.ProxyRevision = ""
	if err := writePrivate(s.configPath, cfg); err != nil {
		t.Fatal(err)
	}
	oldValidate, oldFetch := validateProxyCore, fetchProxySource
	t.Cleanup(func() { validateProxyCore, fetchProxySource = oldValidate, oldFetch })
	validateProxyCore = func(_ context.Context, profile string, p managedproxy.Store) error {
		_, err := p.Runtime(profile)
		return err
	}
	response := `proxies: [{name: dns-node, type: http, server: source-dns.example.test, port: 8080}]
dns:
  proxy-server-nameserver: [https://resolver.example.test/dns-query/private-dns-token]
`
	fetchProxySource = func(context.Context, *http.Client, string) ([]byte, string, error) { return []byte(response), "", nil }
	if err := s.changeProxy("import", proxyInput{Name: "dns", URL: "https://example.test/sub", HostDownload: true}, nil); err != nil {
		t.Fatal(err)
	}
	saved, _ := managedproxy.Load(s.profile)
	src := saved.Sources[len(saved.Sources)-1]
	if !reflect.DeepEqual(src.NodeDNS, []string{"https://resolver.example.test/dns-query/private-dns-token"}) {
		t.Fatal("subscription import lost node DNS")
	}
	w := request(s, "GET", "/api/proxy", s.origin, "", true)
	if strings.Contains(w.Body.String(), "private-dns-token") {
		t.Fatal("proxy status leaked private resolver URL")
	}
	// An overlapping source must fail validation without modifying the saved set.
	response = "proxies: [{name: collision, type: http, server: source-dns.example.test, port: 8081}]"
	if err := s.changeProxy("import", proxyInput{Name: "conflict", URL: "https://example.test/other", HostDownload: true}, nil); err == nil {
		t.Fatal("conflicting source DNS was accepted")
	}
	after, _ := managedproxy.Load(s.profile)
	if !reflect.DeepEqual(saved, after) {
		t.Fatal("failed conflicting import changed saved sources")
	}
	// Refreshing with a wildcard node server + custom DNS fails validation and preserves the saved configuration.
	response = `proxies: [{name: dns-node, type: http, server: '*.example.test', port: 8080}]
dns:
  proxy-server-nameserver: [https://replacement.example.test/dns-query]
`
	if err := s.changeProxy("refresh", proxyInput{ID: src.ID, HostDownload: true}, nil); err == nil {
		t.Fatal("wildcard source DNS refresh was accepted")
	}
	after, _ = managedproxy.Load(s.profile)
	current := after.Sources[len(after.Sources)-1]
	if !reflect.DeepEqual(src.NodeDNS, current.NodeDNS) || !reflect.DeepEqual(src.Nodes, current.Nodes) {
		t.Fatal("failed DNS refresh replaced working configuration")
	}
	// Refreshing with fragmented/unsafe Clash DoH entries ignores them instead of failing refresh.
	response = `proxies: [{name: dns-node, type: http, server: source-dns.example.test, port: 8080}]
dns:
  proxy-server-nameserver: ['https://resolver.example.test/dns-query#private-route', 'https://223.5.5.5/dns-query#skip-cert-verify=true']
`
	if err := s.changeProxy("refresh", proxyInput{ID: src.ID, HostDownload: true}, nil); err != nil {
		t.Fatalf("fragmented Clash DoH blocked refresh: %v", err)
	}
	after, _ = managedproxy.Load(s.profile)
	if len(after.Sources[len(after.Sources)-1].NodeDNS) != 0 {
		t.Fatalf("unsafe fragmented DNS was adopted: %v", after.Sources[len(after.Sources)-1].NodeDNS)
	}
	w = request(s, "GET", "/api/proxy", s.origin, "", true)
	if strings.Contains(w.Body.String(), "private-route") {
		t.Fatal("proxy status leaked ignored resolver fragment")
	}
	response = `proxies: [{name: dns-node, type: http, server: source-dns.example.test, port: 8080}]
dns:
  proxy-server-nameserver: [https://replacement.example.test:44443/dns-query]
`
	if err := s.changeProxy("refresh", proxyInput{ID: src.ID, HostDownload: true}, nil); err != nil {
		t.Fatal(err)
	}
	after, _ = managedproxy.Load(s.profile)
	if !reflect.DeepEqual(after.Sources[len(after.Sources)-1].NodeDNS, []string{"https://replacement.example.test:44443/dns-query"}) {
		t.Fatal("successful refresh retained stale source DNS")
	}
	response = strings.Split(response, "\ndns:")[0]
	if err := s.changeProxy("refresh", proxyInput{ID: src.ID, HostDownload: true}, nil); err != nil {
		t.Fatal(err)
	}
	after, _ = managedproxy.Load(s.profile)
	if len(after.Sources[len(after.Sources)-1].NodeDNS) != 0 {
		t.Fatal("refresh did not remove old source DNS")
	}
}

func TestProxyImportPendingGroupWithNoSelectedRoute(t *testing.T) {
	s := testServer(t)
	store, _ := managedproxy.Load(s.profile)
	store.Selected, store.Revision = "", ""
	if err := store.Save(s.profile); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("CAGE_PROXY_INTEGRATION") != "1" {
		old := validateProxyCore
		t.Cleanup(func() { validateProxyCore = old })
		validateProxyCore = func(_ context.Context, profile string, candidate managedproxy.Store) error {
			_, err := candidate.Runtime(profile)
			return err
		}
	}
	const content = `proxies:
  - {name: residential, type: http, server: 203.0.113.1, port: 8080, dialer-proxy: Dynamic}
proxy-groups:
  - {name: Dynamic, type: url-test, include-all: true, filter: private-filter}
`
	if err := s.changeProxy("import", proxyInput{Name: "dynamic", Content: content}, nil); err != nil {
		t.Fatal(err)
	}
	w := request(s, "GET", "/api/proxy", s.origin, "", true)
	var view struct {
		Selected string
		Sources  []struct {
			Nodes []struct {
				Name          string
				RelayRequired bool `json:"relay_required"`
			}
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusOK || view.Selected != "" || len(view.Sources) != 2 || len(view.Sources[1].Nodes) != 1 {
		t.Fatal("pending exit missing from status")
	}
	n := view.Sources[1].Nodes[0]
	if n.Name != "residential" || !n.RelayRequired || strings.Contains(w.Body.String(), "private-filter") {
		t.Fatal("incorrect pending status", n)
	}
}

// #1656: before any node is selected, a subscription url cannot be downloaded
// through the Cage proxy. The error names the host download instead of asking
// for a source, and a Base64 share-link list from the url then imports the
// same way as pasted content.
func TestProxyImportURLWithoutAppliedProxyAndBase64Subscription(t *testing.T) {
	s := testServer(t)
	p, _ := managedproxy.Load(s.profile)
	p.Selected, p.Revision = "", ""
	if err := p.Save(s.profile); err != nil {
		t.Fatal(err)
	}
	cfg, _ := loadConfig(s.configPath)
	cfg.ProxyRevision = ""
	if err := writePrivate(s.configPath, cfg); err != nil {
		t.Fatal(err)
	}
	links := strings.Join([]string{
		"anytls://any-pass@any.example.com:443?sni=any.example.com#AnyTLS",
		"trojan://secret@trojan.example.com:443?sni=trojan.example.com#Trojan",
		"hysteria2://auth-pass@hy.example.com:443/?sni=hy.example.com#HY2",
		"vless://0b6c5b04-4f45-4f63-9d2e-6a7d5f3a2c11@vless.example.com:443?security=tls&sni=vless.example.com&type=tcp#VLESS",
	}, "\n")
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(base64.StdEncoding.EncodeToString([]byte(links))))
	}))
	t.Cleanup(srv.Close)
	oldValidate, oldFetch := validateProxyCore, fetchProxySource
	t.Cleanup(func() { validateProxyCore, fetchProxySource = oldValidate, oldFetch })
	validateProxyCore = func(_ context.Context, profile string, p managedproxy.Store) error {
		_, err := p.Runtime(profile)
		return err
	}
	// The real download, against the local test server's certificate.
	fetchProxySource = func(ctx context.Context, _ *http.Client, rawURL string) ([]byte, string, error) {
		return managedproxy.Fetch(ctx, srv.Client(), rawURL)
	}
	importJob := func(input proxyInput) Job {
		t.Helper()
		body, _ := json.Marshal(input)
		w := request(s, "POST", "/api/proxy/import", s.origin, string(body), true)
		if w.Code != http.StatusOK {
			t.Fatal(w.Code, w.Body.String())
		}
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if job := s.jobs.snapshot(); !job.Running {
				return job
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("proxy import job did not finish")
		return Job{}
	}
	input := proxyInput{Name: "subscription", URL: srv.URL + "/sub", Interval: 24}
	job := importJob(input)
	if job.Error == "" || strings.Contains(job.Error, "尚未选择代理节点") || !strings.Contains(job.Error, "host_download") {
		t.Fatal("download without an applied proxy did not point to the host download", job.Error)
	}
	input.HostDownload = true
	if job = importJob(input); job.Error != "" {
		t.Fatal(job.Error)
	}
	p, _ = managedproxy.Load(s.profile)
	if len(p.Sources) != 2 || p.Sources[1].URL != input.URL || len(p.Sources[1].Nodes) != 4 {
		t.Fatal("Base64 subscription was not imported from its url", len(p.Sources))
	}
}
