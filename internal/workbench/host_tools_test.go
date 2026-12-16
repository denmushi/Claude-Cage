package workbench

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/hostbridge"
	"github.com/Lee-xeo/Claude-Cage/internal/version"
)

func TestHostToolDirsListsTheCurrentProjectFirst(t *testing.T) {
	s := &Server{projectShares: map[string]*projectShare{"/p/b": {}, "/p/a": {}, "/p/c": {}}}
	s.preferences.Workspace = "/p/b"
	if got, want := s.hostToolDirs(), []string{"/p/b", "/p/a", "/p/c"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	s.preferences.Workspace = "/p/unshared"
	if got, want := s.hostToolDirs(), []string{"/p/a", "/p/b", "/p/c"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestHostToolsTokenIsKeptAcrossStarts(t *testing.T) {
	s := &Server{profile: t.TempDir()}
	first, err := s.hostToolsToken()
	if err != nil || len(first) < 32 {
		t.Fatalf("token %q: %v", first, err)
	}
	second, err := s.hostToolsToken()
	if err != nil || second != first {
		t.Fatalf("second token %q, first %q: %v", second, first, err)
	}
	if info, err := os.Stat(filepath.Join(s.profile, "host-tools.token")); err != nil || info.Mode().Perm()&0o077 != 0 && os.PathSeparator == '/' {
		t.Fatalf("token file: %v %v", info, err)
	}
}

// The script receives the entry on stdin and writes it into the profile of
// whichever home it runs in.
func TestHostToolsConfigInputWritesTheEntry(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is unavailable")
	}
	home := t.TempDir()
	cmd := exec.Command(python, "-", "computer", "add")
	// Python finds the home folder through USERPROFILE on Windows.
	cmd.Env = append(os.Environ(), "HOME="+home, "USERPROFILE="+home)
	cmd.Stdin = strings.NewReader(hostToolsConfigInput([]byte(`{"type":"http","url":"http://127.0.0.1:18962/","headers":{"Authorization":"Bearer \"q\\"}}`)))
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	written, err := os.ReadFile(filepath.Join(home, ".claude.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"computer"`, `"http://127.0.0.1:18962/"`, `Bearer \"q\\`} {
		if !strings.Contains(string(written), want) {
			t.Fatalf("%s is missing from %s", want, written)
		}
	}
}

// The relay is what the desktop app starts: messages written to its stdin
// must reach the tools and the answers must come back on its stdout.
func TestHostToolsRelayCarriesAToolCall(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is unavailable")
	}
	dir := t.TempDir()
	token, err := hostbridge.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	bridge, err := hostbridge.Start(token, hostbridge.Command{Dirs: func() []string { return []string{dir} }})
	if err != nil {
		t.Fatal(err)
	}
	defer bridge.Close()
	relay := filepath.Join(dir, "relay.py")
	endpoint := filepath.Join(dir, "endpoint.json")
	settings, _ := json.Marshal(map[string]any{"url": "http://" + bridge.Addr() + "/", "headers": map[string]string{"Authorization": "Bearer " + token}})
	if err = os.WriteFile(relay, []byte(hostToolsRelayScript), 0o600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(endpoint, settings, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(python, relay, endpoint)
	stdin, _ := cmd.StdinPipe()
	stdout, _ := cmd.StdoutPipe()
	cmd.Stderr = os.Stderr
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stdin.Close(); _ = cmd.Wait() }()
	timer := time.AfterFunc(30*time.Second, func() { _ = cmd.Process.Kill() })
	defer timer.Stop()
	replies := bufio.NewReader(stdout)
	exchange := func(message string, id float64) map[string]any {
		t.Helper()
		if _, err := stdin.Write([]byte(message + "\n")); err != nil {
			t.Fatal(err)
		}
		for {
			line, err := replies.ReadBytes('\n')
			if err != nil {
				t.Fatalf("no reply to %s: %v", message, err)
			}
			var reply map[string]any
			if json.Unmarshal(line, &reply) == nil && reply["id"] == id {
				return reply
			}
		}
	}
	initialized := exchange(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`, 1)
	if initialized["result"] == nil {
		t.Fatalf("initialize: %v", initialized)
	}
	if _, err = stdin.Write([]byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n")); err != nil {
		t.Fatal(err)
	}
	listed, _ := json.Marshal(exchange(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, 2))
	if !strings.Contains(string(listed), `"run_command"`) {
		t.Fatalf("tools: %s", listed)
	}
	called, _ := json.Marshal(exchange(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"run_command","arguments":{"command":"echo relayed"}}}`, 3))
	if !strings.Contains(string(called), "relayed") {
		t.Fatalf("call: %s", called)
	}
	promptsListed, _ := json.Marshal(exchange(`{"jsonrpc":"2.0","id":4,"method":"prompts/list"}`, 4))
	if !strings.Contains(string(promptsListed), `"commands"`) {
		t.Fatalf("prompts: %s", promptsListed)
	}
	promptGot, _ := json.Marshal(exchange(`{"jsonrpc":"2.0","id":5,"method":"prompts/get","params":{"name":"commands","arguments":{"request":"check pwd"}}}`, 5))
	if !strings.Contains(string(promptGot), "run_command") || !strings.Contains(string(promptGot), "check pwd") {
		t.Fatalf("prompt get: %s", promptGot)
	}
}

// With the server gone the client gets an error for its request rather
// than silence.
func TestHostToolsRelayAnswersWhenTheServerIsGone(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is unavailable")
	}
	dir := t.TempDir()
	relay := filepath.Join(dir, "relay.py")
	endpoint := filepath.Join(dir, "endpoint.json")
	_ = os.WriteFile(relay, []byte(hostToolsRelayScript), 0o600)
	_ = os.WriteFile(endpoint, []byte(`{"url":"http://127.0.0.1:1/"}`), 0o600)
	cmd := exec.Command(python, relay, endpoint)
	cmd.Stdin = strings.NewReader(`{"jsonrpc":"2.0","id":7,"method":"tools/list"}` + "\n")
	output, err := cmd.Output()
	if err != nil || !strings.Contains(string(output), `"id":7`) || !strings.Contains(string(output), `"error"`) {
		t.Fatalf("output %q: %v", output, err)
	}
}

func TestHostToolsViewListsPluginFolders(t *testing.T) {
	s := &Server{profile: t.TempDir()}
	write := func(name, manifest string) {
		dir := filepath.Join(s.hostPluginDir(), name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if manifest != "" {
			if err := os.WriteFile(filepath.Join(dir, hostbridge.ManifestFile), []byte(manifest), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	write("clock", `{"name":"clock","version":"1.0.0","description":"Tells the time","permissions":[],"command":["python3","server.py"]}`)
	write("broken", `{"name":"broken"}`)
	write("renamed", `{"name":"other","version":"1","description":"A plugin.","permissions":["files"],"command":["x"]}`)
	write("notes", "")
	view := s.hostToolsView()
	if view.Enabled || view.Running || !view.Available || view.Folders == nil {
		t.Fatalf("view %+v", view)
	}
	var names []string
	byName := map[string]hostPluginView{}
	for _, plugin := range view.Plugins {
		names = append(names, plugin.Name)
		byName[plugin.Name] = plugin
	}
	if want := []string{"commands", "broken", "clock", "renamed"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("plugins %v, want %v", names, want)
	}
	if clock := byName["clock"]; clock.Loaded || !clock.Supported || clock.Problem != "" || clock.Version != "1.0.0" || clock.Permissions == nil {
		t.Fatalf("clock %+v", clock)
	}
	if !byName["clock"].Enabled || !byName["commands"].Enabled {
		t.Fatalf("plugins start turned on: %+v", view.Plugins)
	}
	if err := s.setHostPluginOn("clock", false); err != nil {
		t.Fatal(err)
	}
	if err := s.setHostPluginOn("commands", false); err != nil {
		t.Fatal(err)
	}
	if s.setHostPluginOn("missing", false) == nil || s.setHostPluginOn("../clock", false) == nil {
		t.Fatal("turned off a plugin that is not there")
	}
	saved, _ := os.ReadFile(filepath.Join(s.profile, "workbench.json"))
	if !strings.Contains(string(saved), `"host_plugins_off"`) || s.preferences.HostPluginsOff != "clock,commands" {
		t.Fatalf("saved %s, off %v", saved, s.preferences.HostPluginsOff)
	}
	for _, plugin := range s.hostToolsView().Plugins {
		if (plugin.Name == "clock" || plugin.Name == "commands") && plugin.Enabled {
			t.Fatalf("%s still shown as on", plugin.Name)
		}
	}
	if err := s.setHostPluginOn("clock", true); err != nil || s.preferences.HostPluginsOff != "commands" {
		t.Fatalf("off %v: %v", s.preferences.HostPluginsOff, err)
	}
	if view.Catalog == nil || len(view.Catalog) != 0 {
		t.Fatalf("catalog %+v", view.Catalog)
	}
	if err := s.removeHostPlugin("clock"); err != nil {
		t.Fatal(err)
	}
	if aside, _ := filepath.Glob(filepath.Join(s.profile, "plugins-removed", "clock-*", hostbridge.ManifestFile)); len(aside) != 1 {
		t.Fatalf("removed plugin was not kept: %v", aside)
	}
	if s.removeHostPlugin("../x") == nil || s.removeHostPlugin("clock") == nil {
		t.Fatal("removed something that is not an installed plugin")
	}
	if byName["broken"].Problem == "" || byName["renamed"].Problem == "" || !byName["commands"].BuiltIn {
		t.Fatalf("plugins %+v", view.Plugins)
	}
	if len(byName["commands"].Prompts) != 1 || byName["commands"].Prompts[0].Name != "commands" {
		t.Fatalf("commands prompts %+v", byName["commands"].Prompts)
	}
}

// A newer version replaces the installed one, which is kept aside; when the
// new one cannot be installed the old one is put back.
func TestMarketViewKeepsListingAttribution(t *testing.T) {
	s := &Server{profile: t.TempDir()}
	s.hostMarket.fetched = time.Now()
	s.hostMarket.entries = []hostbridge.MarketEntry{
		{
			Name:   "official",
			Author: &hostbridge.MarketAuthor{Name: "Lee-xeo", Official: true},
			I18n:   map[string]hostbridge.LocalizedText{"zh-CN": {DisplayName: "官方插件", Description: "官方说明"}},
		},
		{Name: "community", Author: &hostbridge.MarketAuthor{Name: "Lin"}},
		{Name: "legacy"},
	}
	s.hostMarketStats.fetched = time.Now()
	s.hostMarketStats.counts = map[string]int64{"official": 42, "community": 7}
	recorder := httptest.NewRecorder()
	s.getHostMarket(recorder, httptest.NewRequest(http.MethodGet, "/api/host-tools/market", nil))
	var view struct {
		Entries []struct {
			Author    *hostbridge.MarketAuthor            `json:"author"`
			I18n      map[string]hostbridge.LocalizedText `json:"i18n"`
			Downloads int64                               `json:"downloads"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &view); err != nil || len(view.Entries) != len(s.hostMarket.entries) {
		t.Fatalf("unexpected market response: %s", recorder.Body.String())
	}
	wantDownloads := []int64{42, 7, 0}
	for i, entry := range view.Entries {
		if !reflect.DeepEqual(entry.Author, s.hostMarket.entries[i].Author) {
			t.Errorf("%s: got author %+v, want %+v", s.hostMarket.entries[i].Name, entry.Author, s.hostMarket.entries[i].Author)
		}
		if !reflect.DeepEqual(entry.I18n, s.hostMarket.entries[i].I18n) {
			t.Errorf("%s: got i18n %+v, want %+v", s.hostMarket.entries[i].Name, entry.I18n, s.hostMarket.entries[i].I18n)
		}
		if entry.Downloads != wantDownloads[i] {
			t.Errorf("%s: got downloads %d, want %d", s.hostMarket.entries[i].Name, entry.Downloads, wantDownloads[i])
		}
	}
}

func TestInstallFromMarketReplacesAndRestores(t *testing.T) {
	manifest := func(version string) string {
		return `{"name":"notes","version":"` + version + `","description":"Notes.","permissions":[],"command":["python3","server.py"]}`
	}
	pack := func(version string) []byte {
		var packed bytes.Buffer
		compressed := gzip.NewWriter(&packed)
		archive := tar.NewWriter(compressed)
		body := manifest(version)
		_ = archive.WriteHeader(&tar.Header{Name: "notes/plugin.json", Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(body))})
		_, _ = archive.Write([]byte(body))
		_ = archive.Close()
		_ = compressed.Close()
		return packed.Bytes()
	}
	good := pack("2.0.0")
	digest := sha256.Sum256(good)
	served := good
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(served) }))
	defer server.Close()
	previous := hostbridge.CommunityMarket
	hostbridge.CommunityMarket = hostbridge.Market{IndexURL: server.URL + "/index.json", ArchivePrefix: server.URL + "/dist/"}
	defer func() { hostbridge.CommunityMarket = previous }()

	s := &Server{profile: t.TempDir()}
	s.hostMarket.fetched = time.Now()
	s.hostMarket.entries = []hostbridge.MarketEntry{{Name: "notes", Version: "2.0.0", Permissions: []string{},
		Archive: server.URL + "/dist/notes-2.0.0.tar.gz", SHA256: hex.EncodeToString(digest[:]), Bytes: int64(len(good))}}
	installed := filepath.Join(s.hostPluginDir(), "notes")
	if err := os.MkdirAll(installed, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(installed, hostbridge.ManifestFile), []byte(manifest("1.0.0")), 0o644); err != nil {
		t.Fatal(err)
	}
	version := func() string {
		m, err := hostbridge.LoadManifest(installed)
		if err != nil {
			t.Fatal(err)
		}
		return m.Version
	}
	if err := s.installFromMarket(context.Background(), "notes", false); err == nil || version() != "1.0.0" {
		t.Fatalf("replaced without being asked: %v", err)
	}
	served = pack("3.0.0") // not what the list's digest is for
	if err := s.installFromMarket(context.Background(), "notes", true); err == nil || version() != "1.0.0" {
		t.Fatalf("a failed update did not put the old version back: %v", err)
	}
	if kept, _ := filepath.Glob(filepath.Join(s.profile, "plugins-removed", "*")); len(kept) != 0 {
		t.Fatalf("old version left aside after being restored: %v", kept)
	}
	served = good
	if err := s.installFromMarket(context.Background(), "notes", true); err != nil || version() != "2.0.0" {
		t.Fatalf("update: %v", err)
	}
	if kept, _ := filepath.Glob(filepath.Join(s.profile, "plugins-removed", "notes-*", hostbridge.ManifestFile)); len(kept) != 1 {
		t.Fatalf("old version was not kept: %v", kept)
	}
	if err := s.installFromMarket(context.Background(), "missing", false); err == nil {
		t.Fatal("installed a plugin the list does not have")
	}
}

func TestMissingProgramMessageAndProjectPlaceholderHelpers(t *testing.T) {
	for program, want := range map[string]string{
		"uv":      "https://docs.astral.sh/uv/",
		"uvx":     "https://docs.astral.sh/uv/",
		"npx":     "https://nodejs.org/",
		"node":    "https://nodejs.org/",
		"python3": "https://www.python.org/",
		"custom":  "custom",
	} {
		msg := missingProgramMessage(program)
		if !strings.Contains(msg, want) {
			t.Errorf("missingProgramMessage(%q) = %q, want %q", program, msg, want)
		}
	}

	s := &Server{
		profile:       t.TempDir(),
		preferences:   Preferences{HostTools: true, Workspace: "/p/main"},
		projectShares: map[string]*projectShare{"/p/main": {}, "/p/other": {}},
		hostTools: &hostTools{
			serving:         true,
			pluginProblems:  map[string]string{"blender": missingProgramMessage("uv")},
			missingPrograms: map[string]string{"blender": "uv"},
		},
	}
	if got := s.hostActiveProjectDir(); got != "/p/main" {
		t.Fatalf("hostActiveProjectDir = %q, want /p/main", got)
	}
	if got := s.guestActiveProjectDir(); got == "" {
		t.Fatal("guestActiveProjectDir returned empty")
	}
	// The current workspace is not shared: no other shared folder stands in.
	s.preferences.Workspace = "/env/default"
	if got := s.hostActiveProjectDir(); got != "" {
		t.Fatalf("hostActiveProjectDir for an unshared workspace = %q, want empty", got)
	}
	if got := s.guestActiveProjectDir(); got != "" {
		t.Fatalf("guestActiveProjectDir for an unshared workspace = %q, want empty", got)
	}
	s.preferences.Workspace = "/p/main"
	s.clientWorkspace = "/mnt/client/demo"
	if host, guest := s.hostActiveProjectDir(), s.guestActiveProjectDir(); host != "" || guest != "/mnt/client/demo" {
		t.Fatalf("client workspace: host %q guest %q", host, guest)
	}
	s.clientWorkspace = ""
	blenderDir := filepath.Join(s.hostPluginDir(), "blender")
	if err := os.MkdirAll(blenderDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(blenderDir, hostbridge.ManifestFile), []byte(
		`{"name":"blender","version":"0.1.0","description":"Blender","permissions":["files"],"command":["uv","run","--with","blender-mcp==1.3.1","python","server.py","--root","${PROJECT_DIR}"]}`,
	), 0o644); err != nil {
		t.Fatal(err)
	}
	view := s.hostToolsView()
	found := false
	for _, p := range view.Plugins {
		if p.Name == "blender" {
			found = true
			if p.MissingProgram != "uv" || !strings.Contains(p.Problem, "https://docs.astral.sh/uv/") {
				t.Fatalf("blender plugin view: %+v", p)
			}
		}
	}
	if !found {
		t.Fatal("blender not found in hostToolsView")
	}
}

func TestMarketFloatingViewFloorRejectsUpdateBeforeDownload(t *testing.T) {
	prevVersion := version.Version
	version.Version = "0.2.0"
	defer func() { version.Version = prevVersion }()

	downloaded := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		downloaded = true
		http.Error(w, "unexpected download", http.StatusInternalServerError)
	}))
	defer server.Close()
	previous := hostbridge.CommunityMarket
	hostbridge.CommunityMarket = hostbridge.Market{IndexURL: server.URL + "/index.json", ArchivePrefix: server.URL + "/dist/"}
	defer func() { hostbridge.CommunityMarket = previous }()

	s := &Server{profile: t.TempDir()}
	s.hostMarket.fetched = time.Now()
	s.hostMarket.entries = []hostbridge.MarketEntry{{
		Name:        "system-status",
		Version:     "0.2.0",
		Kind:        hostbridge.KindGuest,
		Permissions: []string{},
		Engines:     &hostbridge.Engines{Cage: ">=0.2.0"},
		Contributes: &hostbridge.Contributes{
			Views: []hostbridge.View{{
				ID:           "status",
				Title:        "System Status",
				Entry:        "view/index.html",
				Presentation: hostbridge.ViewPresentationFloating,
				Width:        316,
				Height:       286,
			}},
		},
		Archive: server.URL + "/dist/system-status-0.2.0.tar.gz",
		SHA256:  strings.Repeat("a", 64),
		Bytes:   128,
	}}
	installed := filepath.Join(s.hostPluginDir(), "system-status")
	if err := os.MkdirAll(installed, 0o755); err != nil {
		t.Fatal(err)
	}
	oldManifest := `{"name":"system-status","version":"0.1.0","description":"Status.","permissions":[],"engines":{"cage":">=0.1.9"},"kind":"guest","contributes":{"mcpServers":[{"id":"status","command":["python3","server.py"]}]}}`
	if err := os.WriteFile(filepath.Join(installed, hostbridge.ManifestFile), []byte(oldManifest), 0o644); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	s.getHostMarket(rec, httptest.NewRequest(http.MethodGet, "/api/host-tools/market", nil))
	var view struct {
		Entries []hostMarketEntryView `json:"entries"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil || len(view.Entries) != 1 {
		t.Fatalf("unexpected market response: %s", rec.Body.String())
	}
	if view.Entries[0].Supported || !view.Entries[0].Update || view.Entries[0].Problem == "" {
		t.Fatalf("expected unsupported floating update on 0.2.0, got %+v", view.Entries[0])
	}
	if err := s.installFromMarket(context.Background(), "system-status", true); err == nil {
		t.Fatal("expected installFromMarket to reject floating view on 0.2.0")
	}
	if downloaded {
		t.Fatal("installFromMarket downloaded archive before checking feature engine floor")
	}
	if m, err := hostbridge.LoadManifest(installed); err != nil || m.Version != "0.1.0" {
		t.Fatalf("existing plugin was disturbed: %+v %v", m, err)
	}
}

func TestMarketStatsDecoupledFromMarketList(t *testing.T) {
	statsGate := make(chan struct{})
	statsStarted := make(chan struct{})
	statsStatus := http.StatusOK
	statsBody := `{"version":1,"downloads":{"clock":77}}`
	releaseOnce := true

	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/index.json":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"version": 1,
				"plugins": []hostbridge.MarketEntry{{
					Name:        "clock",
					Version:     "0.1.4",
					Description: "Tells time.",
					Permissions: []string{},
					Archive:     server.URL + "/dist/clock-0.1.4.tar.gz",
					SHA256:      strings.Repeat("a", 64),
					Bytes:       128,
				}},
			})
		case "/stats.json":
			if releaseOnce {
				releaseOnce = false
				close(statsStarted)
				select {
				case <-statsGate:
				case <-r.Context().Done():
					return
				}
			}
			w.WriteHeader(statsStatus)
			_, _ = w.Write([]byte(statsBody))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	previous := hostbridge.CommunityMarket
	hostbridge.CommunityMarket = hostbridge.Market{
		IndexURL:      server.URL + "/index.json",
		ArchivePrefix: server.URL + "/dist/",
		StatsURL:      server.URL + "/stats.json",
	}
	defer func() { hostbridge.CommunityMarket = previous }()

	s := &Server{profile: t.TempDir()}

	// Start slow stats fetch in parallel while requesting the market list.
	statsDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		s.getHostMarketStats(rec, httptest.NewRequest(http.MethodGet, "/api/host-tools/market/stats", nil))
		statsDone <- rec
	}()
	select {
	case <-statsStarted:
	case rec := <-statsDone:
		close(statsGate)
		t.Fatalf("stats request finished before reaching /stats.json: status=%d body=%s", rec.Code, rec.Body.String())
	case <-time.After(5 * time.Second):
		close(statsGate)
		t.Fatal("timed out waiting for /stats.json request")
	}

	// Market list must return immediately even while stats.json is still blocked.
	start := time.Now()
	listRec := httptest.NewRecorder()
	s.getHostMarket(listRec, httptest.NewRequest(http.MethodGet, "/api/host-tools/market", nil))
	if elapsed := time.Since(start); elapsed >= time.Second {
		close(statsGate)
		t.Fatalf("getHostMarket waited %v for blocked stats fetch", elapsed)
	}
	var listView struct {
		Error   string                `json:"error"`
		Entries []hostMarketEntryView `json:"entries"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listView); err != nil || listView.Error != "" || len(listView.Entries) != 1 {
		close(statsGate)
		t.Fatalf("unexpected initial market response: %s (%v)", listRec.Body.String(), err)
	}
	if listView.Entries[0].Downloads != 0 {
		close(statsGate)
		t.Fatalf("expected 0 downloads before stats finished, got %d", listView.Entries[0].Downloads)
	}

	// Unblock stats and confirm stats response arrives cleanly.
	close(statsGate)
	statsRec := <-statsDone
	if statsRec.Code != http.StatusOK {
		t.Fatalf("stats status=%d, body=%s", statsRec.Code, statsRec.Body.String())
	}
	var statsView struct {
		Downloads map[string]int64 `json:"downloads"`
	}
	if err := json.Unmarshal(statsRec.Body.Bytes(), &statsView); err != nil || statsView.Downloads["clock"] != 77 {
		t.Fatalf("unexpected stats response: %s (%v)", statsRec.Body.String(), err)
	}

	// Subsequent warm list reads reuse cached stats without extra waiting.
	warmRec := httptest.NewRecorder()
	s.getHostMarket(warmRec, httptest.NewRequest(http.MethodGet, "/api/host-tools/market", nil))
	if err := json.Unmarshal(warmRec.Body.Bytes(), &listView); err != nil || listView.Entries[0].Downloads != 77 {
		t.Fatalf("expected warm cached downloads=77, got %s (%v)", warmRec.Body.String(), err)
	}

	// Stats source failure returns 200 empty/stale gracefully and leaves market error empty.
	statsStatus = http.StatusInternalServerError
	errRec := httptest.NewRecorder()
	s.getHostMarketStats(errRec, httptest.NewRequest(http.MethodGet, "/api/host-tools/market/stats?refresh=1", nil))
	if errRec.Code != http.StatusOK {
		t.Fatalf("stats refresh failure status=%d, want 200", errRec.Code)
	}
}

// A page that asks for the download counts and goes away must not leave the
// shared cache holding its cancellation for the next five minutes.
func TestHostMarketStatsSurviveACanceledRequest(t *testing.T) {
	started, gate := make(chan struct{}), make(chan struct{})
	first := true
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if first {
			first = false
			close(started)
			select {
			case <-gate:
			case <-r.Context().Done():
				return
			}
		}
		_, _ = w.Write([]byte(`{"version":1,"downloads":{"clock":77}}`))
	}))
	defer server.Close()
	previous := hostbridge.CommunityMarket
	hostbridge.CommunityMarket = hostbridge.Market{StatsURL: server.URL + "/stats.json"}
	defer func() { hostbridge.CommunityMarket = previous }()

	s := &Server{profile: t.TempDir()}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.getHostMarketStats(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/host-tools/market/stats", nil).WithContext(ctx))
	}()
	<-started
	cancel()
	// Give a cancellation that reaches the download time to end it.
	time.Sleep(100 * time.Millisecond)
	close(gate)
	<-done

	rec := httptest.NewRecorder()
	s.getHostMarketStats(rec, httptest.NewRequest(http.MethodGet, "/api/host-tools/market/stats", nil))
	var view struct {
		Downloads map[string]int64 `json:"downloads"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil || view.Downloads["clock"] != 77 {
		t.Fatalf("download counts after a canceled request: %s (%v)", rec.Body.String(), err)
	}
}
