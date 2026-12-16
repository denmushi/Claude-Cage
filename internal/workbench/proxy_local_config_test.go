package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
	"github.com/Lee-xeo/Claude-Cage/internal/proxyimport"
)

func configImportRequest(s *Server, method, path, body string, trusted bool) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, s.origin+path, strings.NewReader(body))
	r.Header.Set("Origin", s.origin)
	r.Header.Set("Content-Type", "application/json")
	r.AddCookie(&http.Cookie{Name: s.cookieName(), Value: s.session})
	if trusted {
		r.AddCookie(&http.Cookie{Name: s.cookieName() + "-desktop", Value: trustedViewProof(s.token)})
	}
	w := httptest.NewRecorder()
	s.handler().ServeHTTP(w, r)
	return w
}

func TestImportLocalConfigTrustStalenessValidationAndIdempotency(t *testing.T) {
	s := testServer(t)
	cfg, _ := loadConfig(s.configPath)
	cfg.ProxyRevision = ""
	if err := writePrivate(s.configPath, cfg); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	file := filepath.Join(root, "config.yaml")
	data := []byte("proxies:\n  - {name: Independent, type: ss, server: independent.example, port: 443, cipher: aes-128-gcm, password: private-node-secret}\n")
	if err := os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	oldDiscover, oldValidate := discoverProxyConfigs, validateProxyCore
	t.Cleanup(func() { discoverProxyConfigs, validateProxyCore = oldDiscover, oldValidate })
	discoveryCalls, validationCalls := 0, 0
	discoverProxyConfigs = func(key []byte) ([]proxyimport.Config, error) {
		discoveryCalls++
		return proxyimport.Scan([]proxyimport.Location{{Client: "Clash", Directory: root}}, key), nil
	}
	failValidation := false
	validateProxyCore = func(_ context.Context, profile string, p managedproxy.Store) error {
		validationCalls++
		if failValidation {
			return errors.New("节点校验失败")
		}
		_, err := p.Runtime(profile)
		return err
	}
	for _, endpoint := range []struct{ method, path, body string }{{"GET", "/api/proxy/local-configs", ""}, {"POST", "/api/proxy/import-local", `{"id":"anything"}`}} {
		if w := configImportRequest(s, endpoint.method, endpoint.path, endpoint.body, false); w.Code != 403 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	if discoveryCalls != 0 {
		t.Fatal("untrusted request read local configurations")
	}
	w := configImportRequest(s, "GET", "/api/proxy/local-configs", "", true)
	if w.Code != 200 || strings.Contains(w.Body.String(), "private-node-secret") || strings.Contains(w.Body.String(), root) {
		t.Fatal(w.Code, w.Body.String())
	}
	var result struct {
		Configs []proxyimport.Config `json:"configs"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || len(result.Configs) != 1 {
		t.Fatal(err, w.Body.String())
	}
	body := `{"id":"` + result.Configs[0].ID + `","url":"https://unwanted.example","content":"ignored","name":"ignored"}`
	before, _ := managedproxy.Load(s.profile)
	// The content changed after the preview; never import a different snapshot.
	if err := os.WriteFile(file, append(data, []byte("# comment\n")...), 0600); err != nil {
		t.Fatal(err)
	}
	// Normalization ignores comments; change a node field to invalidate the handle.
	if err := os.WriteFile(file, []byte(strings.ReplaceAll(string(data), "private-node-secret", "changed")), 0600); err != nil {
		t.Fatal(err)
	}
	configImportRequest(s, "POST", "/api/proxy/import-local", body, true)
	if job := awaitJobIdle(t, &s.jobs); !strings.Contains(job.Error, "重新检测") {
		t.Fatal(job)
	}
	after, _ := managedproxy.Load(s.profile)
	if !reflect.DeepEqual(before, after) || validationCalls != 0 {
		t.Fatal("stale import modified store")
	}
	if err := os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	failValidation = true
	configImportRequest(s, "POST", "/api/proxy/import-local", body, true)
	if job := awaitJobIdle(t, &s.jobs); job.Error == "" {
		t.Fatal("failed core validation accepted")
	}
	after, _ = managedproxy.Load(s.profile)
	if !reflect.DeepEqual(before, after) {
		t.Fatal("failed import modified store")
	}
	failValidation = false
	for i := 0; i < 2; i++ {
		if w := configImportRequest(s, "POST", "/api/proxy/import-local", body, true); w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
		if job := awaitJobIdle(t, &s.jobs); job.Error != "" {
			t.Fatal(job)
		}
	}
	after, _ = managedproxy.Load(s.profile)
	if len(after.Sources) != len(before.Sources)+1 || after.Selected != before.Selected {
		t.Fatal("duplicate import or unexpected selection")
	}
	source := after.Sources[len(after.Sources)-1]
	if source.URL != "" || source.Name != "Clash · config.yaml" || source.Nodes[0].Config["server"] != "independent.example" || source.Nodes[0].Config["password"] != "private-node-secret" {
		t.Fatal("did not import independent node credentials")
	}
	original, _ := os.ReadFile(file)
	if string(original) != string(data) {
		t.Fatal("modified original client configuration")
	}
}

func TestImportLocalConfigSurfacesAndRejectsEncryptedClient(t *testing.T) {
	s := testServer(t)
	oixRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(oixRoot, "profiles"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oixRoot, "config.yaml"), []byte("mixed-port: 7890\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oixRoot, "profiles", "enc.yaml"), []byte("age-encryption.org/v1\n-> X25519 secret-ciphertext\n"), 0600); err != nil {
		t.Fatal(err)
	}
	oldDiscover := discoverProxyConfigs
	t.Cleanup(func() { discoverProxyConfigs = oldDiscover })
	discoverProxyConfigs = func(key []byte) ([]proxyimport.Config, error) {
		return proxyimport.Scan([]proxyimport.Location{{Client: "FlClash for oixCloud", Directory: oixRoot, Layout: proxyimport.OixCloud}}, key), nil
	}
	w := configImportRequest(s, "GET", "/api/proxy/local-configs", "", true)
	if w.Code != 200 || strings.Contains(w.Body.String(), oixRoot) || strings.Contains(w.Body.String(), "secret-ciphertext") {
		t.Fatal(w.Code, w.Body.String())
	}
	var result struct {
		Configs []proxyimport.Config `json:"configs"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || len(result.Configs) != 1 {
		t.Fatal(err, w.Body.String())
	}
	entry := result.Configs[0]
	if entry.Client != "FlClash for oixCloud" || entry.Nodes != 0 || !strings.Contains(entry.Error, "age") {
		t.Fatalf("unexpected local config entry: %+v", entry)
	}
	before, _ := managedproxy.Load(s.profile)
	configImportRequest(s, "POST", "/api/proxy/import-local", `{"id":"`+entry.ID+`"}`, true)
	if job := awaitJobIdle(t, &s.jobs); !strings.Contains(job.Error, "age") {
		t.Fatalf("expected encrypted rejection error, got %+v", job)
	}
	after, _ := managedproxy.Load(s.profile)
	if !reflect.DeepEqual(before, after) {
		t.Fatal("encrypted local config import modified store")
	}
}

// #1574: re-importing a local configuration whose only node was renamed must
// not dead-end. The rejection is reported on the source in proxy.status, and
// the user can confirm the update from the same import entry.
func TestImportLocalRenamedExitIsVisibleAndConfirmable(t *testing.T) {
	s := testServer(t)
	root := t.TempDir()
	file := filepath.Join(root, "config.yaml")
	write := func(name, server string) {
		t.Helper()
		data := "proxies:\n  - {name: " + name + ", type: ss, server: " + server + ", port: 443, cipher: aes-128-gcm, password: same-secret}\n"
		if err := os.WriteFile(file, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("HK-Old", "203.0.113.10")
	oldDiscover, oldValidate, oldStart := discoverProxyConfigs, validateProxyCore, startProxyCore
	t.Cleanup(func() { discoverProxyConfigs, validateProxyCore, startProxyCore = oldDiscover, oldValidate, oldStart })
	discoverProxyConfigs = func(key []byte) ([]proxyimport.Config, error) {
		return proxyimport.Scan([]proxyimport.Location{{Client: "Clash", Directory: root}}, key), nil
	}
	validateProxyCore = func(_ context.Context, profile string, p managedproxy.Store) error {
		_, err := p.Runtime(profile)
		return err
	}
	startProxyCore = func(context.Context, string, managedproxy.Store) error { return nil }
	localID := func() string {
		t.Helper()
		w := configImportRequest(s, "GET", "/api/proxy/local-configs", "", true)
		var result struct {
			Configs []proxyimport.Config `json:"configs"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || len(result.Configs) != 1 {
			t.Fatal(err, w.Body.String())
		}
		return result.Configs[0].ID
	}
	importLocal := func(body string) Job {
		t.Helper()
		if w := configImportRequest(s, "POST", "/api/proxy/import-local", body, true); w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
		return awaitJobIdle(t, &s.jobs)
	}
	if job := importLocal(`{"id":"` + localID() + `"}`); job.Error != "" {
		t.Fatal(job.Error)
	}
	p, _ := managedproxy.Load(s.profile)
	source := p.Sources[len(p.Sources)-1]
	old := source.Nodes[0].ID
	if err := s.changeProxy("select", proxyInput{NodeID: old}, nil); err != nil {
		t.Fatal(err)
	}
	write("HK-New", "203.0.113.20")
	id := localID()
	rejected := importLocal(`{"id":"` + id + `"}`)
	if rejected.Recovery != "proxy-route-removed" || !strings.Contains(rejected.Error, "原配置已保留") {
		t.Fatalf("renamed exit was accepted: %+v", rejected)
	}
	var status struct {
		Selected string `json:"selected"`
		Sources  []struct {
			ID    string `json:"id"`
			Error string `json:"error"`
			Nodes []struct {
				Name string `json:"name"`
			} `json:"nodes"`
		} `json:"sources"`
	}
	readStatus := func() {
		t.Helper()
		status.Sources = nil
		w := request(s, "GET", "/api/proxy", s.origin, "", true)
		if err := json.Unmarshal(w.Body.Bytes(), &status); err != nil {
			t.Fatal(err, w.Body.String())
		}
	}
	readStatus()
	last := status.Sources[len(status.Sources)-1]
	if status.Selected != old || last.ID != source.ID || !strings.Contains(last.Error, `"HK-Old"`) || !strings.Contains(last.Error, "原配置已保留") {
		t.Fatalf("proxy.status does not report the rejected update on its source: %+v", status)
	}
	// A normal refresh has no trusted-window proof or content-bound handle.
	if job := refreshProxyJob(t, s, proxyInput{ID: source.ID, ConfirmRefresh: rejected.ID}); job.Error == "" {
		t.Fatal("ordinary refresh confirmed a local import")
	}
	write("HK-Later", "203.0.113.21")
	if job := importLocal(`{"id":"` + localID() + `","confirm_refresh":"` + rejected.ID + `"}`); job.Error == "" {
		t.Fatal("a different local snapshot confirmed the pending import")
	}
	write("HK-New", "203.0.113.20")
	confirmed := importLocal(`{"id":"` + id + `","confirm_refresh":"` + rejected.ID + `"}`)
	if confirmed.Error != "" {
		t.Fatalf("confirmed local update was rejected: %s", confirmed.Error)
	}
	readStatus()
	last = status.Sources[len(status.Sources)-1]
	if status.Selected != "" || last.ID != source.ID || last.Error != "" || len(last.Nodes) != 1 || last.Nodes[0].Name != "HK-New" {
		t.Fatalf("confirmed update did not replace the source: %+v", status)
	}
}
