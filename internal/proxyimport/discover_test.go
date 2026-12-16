package proxyimport

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
)

func writeConfig(t *testing.T, root, name, data string) {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

const testNode = `proxies:
  - {name: Example, type: ss, server: proxy.example, port: 443, cipher: aes-128-gcm, password: private-node-password}
`

func TestScanVergeRuntimeProfilesProvidersAndRedaction(t *testing.T) {
	root := t.TempDir()
	writeConfig(t, root, "clash-verge.yaml", testNode+`proxy-providers:
  local: {path: ./proxy_providers/list.yaml}
  missing: {path: ./not-cached.yaml}
rules: [MATCH,DIRECT]
mixed-port: 8080
secret: private-controller-secret
`)
	writeConfig(t, root, "proxy_providers/list.yaml", `proxies:
  - {name: Residential, type: socks5, server: residential.example, port: 1080, password: private-provider-password}
`)
	writeConfig(t, root, "profiles.yaml", `current: active
items:
  - {uid: active, name: My subscription, type: remote, file: active.yaml, url: 'https://subscription.example/private-subscription-token'}
  - {uid: script, type: script, file: script.js}
  - {uid: escape, type: local, file: '../outside.yaml'}
`)
	writeConfig(t, root, "profiles/active.yaml", testNode)
	writeConfig(t, root, "profiles/script.js", `throw Error('must never execute')`)
	loc := []Location{{"Clash Verge Rev", root, Verge, ""}}
	configs := Scan(loc, []byte("session"))
	if len(configs) != 2 || configs[0].Nodes != 2 || configs[0].Warning == "" || configs[0].Error != "" || !configs[0].Current || !configs[1].Refreshable {
		t.Fatalf("unexpected metadata: %s", mustJSON(t, configs))
	}
	view := mustJSON(t, configs)
	for _, secret := range []string{root, "private-node-password", "private-provider-password", "private-subscription-token", "private-controller-secret", "proxy.example"} {
		if strings.Contains(view, secret) {
			t.Fatalf("display metadata leaked %s", secret)
		}
	}
	if strings.Contains(string(configs[0].Data), "mixed-port") || strings.Contains(string(configs[0].Data), "secret") || strings.Contains(string(configs[0].Data), "rules") {
		t.Fatal("import contains client settings")
	}
	var store managedproxy.Store
	if err := store.Import(configs[0].Name, "", configs[0].Data, configs[0].SourceID, 0, ""); err != nil {
		t.Fatal(err)
	}
	if store.Sources[0].Nodes[1].Config["password"] != "private-provider-password" {
		t.Fatal("provider credentials lost")
	}
	again := Scan(loc, []byte("session"))
	if again[0].ID != configs[0].ID {
		t.Fatal("stable snapshot changed handle")
	}
	if Scan(loc, []byte("other-session"))[0].ID == configs[0].ID {
		t.Fatal("handle not bound to session")
	}
	writeConfig(t, root, "proxy_providers/list.yaml", strings.ReplaceAll(string(configs[0].Data), "private-provider-password", "changed-password"))
	if Scan(loc, []byte("session"))[0].ID == configs[0].ID {
		t.Fatal("updated provider retained stale handle")
	}
}

func TestScanClashPartyRuntimeAndProfiles(t *testing.T) {
	root := t.TempDir()
	// The root config.yaml holds Clash Party app settings, not nodes.
	writeConfig(t, root, "config.yaml", "appTheme: system\nproxies:\n  - {name: Settings, type: ss, server: settings.example, port: 1, cipher: aes-128-gcm, password: x}\n")
	writeConfig(t, root, "work/config.yaml", testNode+`proxy-providers:
  cached: {path: ./proxy_providers/list.yaml}
mixed-port: 7890
secret: private-controller-secret
`)
	writeConfig(t, root, "work/proxy_providers/list.yaml", `proxies:
  - {name: Residential, type: socks5, server: residential.example, port: 1080, password: private-provider-password}
`)
	writeConfig(t, root, "profile.yaml", `current: 19a1b2c3d4e
items:
  - {id: 19a1b2c3d4e, name: My subscription, type: remote, url: 'https://subscription.example/private-subscription-token'}
  - {id: 19a1b2c3d4f, name: Offline, type: local}
  - {id: '../outside', type: local}
  - {id: '..', type: local}
  - {id: script, type: script}
`)
	writeConfig(t, root, "profiles/19a1b2c3d4e.yaml", testNode)
	writeConfig(t, root, "profiles/19a1b2c3d4f.yaml", `proxies:
  - {name: Offline, type: socks5, server: offline.example, port: 1080}
`)
	writeConfig(t, root, "profiles/script.yaml", testNode)
	writeConfig(t, filepath.Dir(root), "outside.yaml", testNode)
	configs := Scan([]Location{{"Clash Party", root, Party, ""}}, []byte("session"))
	if len(configs) != 3 {
		t.Fatalf("unexpected configs: %s", mustJSON(t, configs))
	}
	byName := map[string]Config{}
	for _, c := range configs {
		if c.Error != "" || c.Client != "Clash Party" {
			t.Fatalf("unexpected config: %s", mustJSON(t, c))
		}
		byName[c.Name] = c
	}
	runtime, active, offline := byName["当前生效配置"], byName["My subscription"], byName["Offline"]
	if runtime.Nodes != 2 || !runtime.Current || runtime.Warning != "" || runtime.Refreshable {
		t.Fatalf("runtime config: %s", mustJSON(t, runtime))
	}
	if strings.Contains(string(runtime.Data), "settings.example") || strings.Contains(string(runtime.Data), "mixed-port") || strings.Contains(string(runtime.Data), "private-controller-secret") {
		t.Fatal("runtime import contains app settings")
	}
	if !strings.Contains(string(runtime.Data), "private-provider-password") {
		t.Fatal("provider cache under work/ not read")
	}
	if active.Nodes != 1 || !active.Current || !active.Refreshable || active.URL != "https://subscription.example/private-subscription-token" {
		t.Fatalf("active profile: %s", mustJSON(t, active))
	}
	if offline.Nodes != 1 || offline.Current || offline.Refreshable {
		t.Fatalf("local profile: %s", mustJSON(t, offline))
	}
	view := mustJSON(t, configs)
	for _, secret := range []string{root, "private-subscription-token", "private-provider-password", "private-controller-secret"} {
		if strings.Contains(view, secret) {
			t.Fatalf("display metadata leaked %s", secret)
		}
	}
}

func TestScanRejectsEscapesAndPreservesSSRFields(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	writeConfig(t, outside, "secret.yaml", testNode)
	if err := os.Symlink(filepath.Join(outside, "secret.yaml"), filepath.Join(root, "escape.yaml")); err == nil {
		entries := Scan([]Location{{"Mihomo", root, Plain, ""}}, []byte("key"))
		if len(entries) != 1 || entries[0].Nodes != 0 || entries[0].Error == "" || len(entries[0].Data) != 0 {
			t.Fatal("followed outside symlink")
		}
	}
	if _, err := readWithin(root, "../secret.yaml"); err == nil {
		t.Fatal("accepted parent traversal")
	}
	writeConfig(t, root, "gui-config.json", `{"localPort":8080,"configs":[{"server":"ssr.example","server_port":443,"password":"ssr-secret","method":"aes-256-cfb","protocol":"auth_aes128_md5","protocolparam":"user:secret","obfs":"tls1.2_ticket_auth","obfsparam":"cdn.example","remarks_base64":"U1NSIG5vZGU"}]}`)
	entries := Scan([]Location{{"ShadowsocksR", root, Plain, ""}}, []byte("key"))
	var entry Config
	for _, e := range entries {
		if e.Name == "gui-config.json" {
			entry = e
		}
	}
	nodes, err := managedproxy.Parse(entry.Data, "ssr")
	if err != nil || len(nodes) != 1 {
		t.Fatal(err, entry.Error)
	}
	n := nodes[0]
	if n.Name != "SSR node" || n.Type != "ssr" || n.Config["protocol-param"] != "user:secret" || n.Config["obfs-param"] != "cdn.example" || n.Config["password"] != "ssr-secret" {
		t.Fatal("SSR parameters lost")
	}
	if strings.Contains(string(entry.Data), "8080") {
		t.Fatal("imported local listening port")
	}
	if _, _, err := nodeData(root, "", []byte(`{"server":"ss.example","server_port":443,"method":"aes-128-gcm","plugin":"unsupported-plugin"}`)); err == nil {
		t.Fatal("silently dropped required plugin")
	}
}

func TestLocationsUsePlatformDataRoots(t *testing.T) {
	for _, test := range []struct{ platform, data string }{{"darwin", "Library/Application Support"}, {"windows", "AppData/Roaming"}, {"linux", ".local/share"}} {
		locations := Locations(test.platform, "/home/person", "", "")
		found := false
		for _, loc := range locations {
			if loc.Client == "Clash Verge Rev" {
				found = true
				if loc.Directory != filepath.Join("/home/person", test.data, "io.github.clash-verge-rev.clash-verge-rev") {
					t.Fatal(test.platform, loc.Directory)
				}
			}
		}
		if !found {
			t.Fatal(test.platform)
		}
	}
	for _, test := range []struct{ platform, data string }{{"darwin", "Library/Application Support"}, {"windows", "AppData/Roaming"}, {"linux", ".local/share"}} {
		found := false
		for _, loc := range Locations(test.platform, "/home/person", "", "") {
			if loc.Client == "Clash Neo" {
				found = loc.Layout == Verge && loc.Directory == filepath.Join("/home/person", test.data, "io.github.clash-neo")
			}
		}
		if !found {
			t.Fatal("missing Clash Neo location on", test.platform)
		}
	}
	for _, test := range []struct{ platform, dir string }{{"darwin", "Library/Application Support"}, {"windows", "AppData/Roaming"}, {"linux", ".config"}} {
		found := false
		for _, loc := range Locations(test.platform, "/home/person", "", "") {
			if loc.Client == "Clash Party" {
				found = loc.Layout == Party && loc.Directory == filepath.Join("/home/person", test.dir, "mihomo-party")
			}
		}
		if !found {
			t.Fatal("missing Clash Party location on", test.platform)
		}
	}
	for _, test := range []struct{ platform, data string }{{"darwin", "Library/Application Support"}, {"windows", "AppData/Roaming"}, {"linux", ".local/share"}} {
		found := false
		for _, loc := range Locations(test.platform, "/home/person", "", "") {
			if loc.Client == "FlClash for oixCloud" && loc.Directory == filepath.Join("/home/person", test.data, "com.oixcloud.clash") {
				found = loc.Layout == OixCloud
			}
		}
		if !found {
			t.Fatal("missing FlClash for oixCloud location on", test.platform)
		}
	}
	locations := Locations("linux", "/home/person", "/custom/data", "/custom/config")
	for _, loc := range locations {
		if loc.Client == "Clash Verge Rev" && loc.Directory != filepath.Join("/custom/data", "io.github.clash-verge-rev.clash-verge-rev") {
			t.Fatal(loc)
		}
		if loc.Client == "FlClash for oixCloud" && loc.Directory != filepath.Join("/custom/data", "com.oixcloud.clash") {
			t.Fatal(loc)
		}
		if loc.Client == "Clash Party" && loc.Directory != filepath.Join("/custom/config", "mihomo-party") {
			t.Fatal(loc)
		}
		if loc.Client == "Clash Verge" && loc.Directory != filepath.Join("/custom/config", "clash-verge") {
			t.Fatal(loc)
		}
	}
}

func TestScanWindowsClashMiProfiles(t *testing.T) {
	const index = `{"current_id":%q,"profiles":[
  {"id":"1.yaml","remark":"机场 A","url":"https://sub.example/a?token=private-sub-token"},
  {"id":"2.yaml","remark":"","url":""},
  {"id":"..\\secret.yaml","remark":"escape"},
  {"id":"../secret.yaml","remark":"escape"},
  {"id":"setting.json","remark":"settings"},
  {"id":"missing.yaml","remark":"missing"}]}`
	scan := func(t *testing.T, current string) map[string]Config {
		t.Helper()
		data := t.TempDir()
		root := filepath.Join(data, "clashmi", "clashmi")
		writeConfig(t, root, "profiles.json", fmt.Sprintf(index, current))
		writeConfig(t, root, "profiles/1.yaml", testNode)
		writeConfig(t, root, "profiles/2.yaml", testNode)
		writeConfig(t, root, "secret.yaml", testNode)
		writeConfig(t, root, "setting.json", `{"proxies":[{"name":"not a profile","type":"socks5","server":"node.example.com","port":1080}]}`)
		entries := Scan(Locations("windows", t.TempDir(), data, ""), []byte("session"))
		got := map[string]Config{}
		for _, e := range entries {
			if e.Client != "Clash Mi" || e.Error != "" || e.Nodes != 1 {
				t.Fatalf("unexpected Clash Mi entry: %s", mustJSON(t, entries))
			}
			got[e.Name] = e
		}
		if len(entries) != 2 || !got["机场 A"].Refreshable || got["机场 A"].URL != "https://sub.example/a?token=private-sub-token" || got["已保存的配置"].Refreshable {
			t.Fatalf("expected the two profiles inside profiles/: %s", mustJSON(t, entries))
		}
		view := mustJSON(t, entries)
		for _, secret := range []string{"private-sub-token", root} {
			if strings.Contains(view, secret) {
				t.Fatalf("display metadata leaked %q", secret)
			}
		}
		return got
	}
	for _, test := range []struct{ name, current, want string }{
		{"current id", "2.yaml", "已保存的配置"},
		{"no current id", "", "机场 A"},
		{"unknown id", "9.yaml", "机场 A"},
	} {
		t.Run(test.name, func(t *testing.T) {
			for name, e := range scan(t, test.current) {
				if e.Current != (name == test.want) {
					t.Fatalf("%s current=%v, want current %q", name, e.Current, test.want)
				}
			}
		})
	}
	for _, platform := range []string{"windows", "darwin", "linux"} {
		found := false
		for _, loc := range Locations(platform, "/home/person", "", "") {
			if loc.Client == "Clash Mi" {
				found = loc.Layout == ClashMi && loc.Directory == filepath.Join("/home/person", "AppData", "Roaming", "clashmi", "clashmi")
			}
		}
		if found != (platform == "windows") {
			t.Fatal("Clash Mi location on", platform, found)
		}
	}
}

func TestScanClashMiIncludesCurrentBeyondScanLimit(t *testing.T) {
	root := t.TempDir()
	var profiles []string
	for i := 1; i <= 65; i++ {
		filename := fmt.Sprintf("%d.yaml", i)
		profiles = append(profiles, fmt.Sprintf(`{"id":%q,"remark":%q}`, filename, filename))
		writeConfig(t, root, filepath.Join("profiles", filename), testNode)
	}
	writeConfig(t, root, "profiles.json", `{"current_id":"65.yaml","profiles":[`+strings.Join(profiles, ",")+`]}`)
	configs := Scan([]Location{{Client: "Clash Mi", Directory: root, Layout: ClashMi}}, []byte("session"))
	if len(configs) != 64 || !configs[0].Current || configs[0].Name != "65.yaml" || configs[0].Nodes != 1 {
		t.Fatalf("expected the current profile among 64 scanned entries, got %s", mustJSON(t, configs))
	}
}

func TestScanWindowsFlClashFollowClashDirectory(t *testing.T) {
	data := t.TempDir()
	writeConfig(t, filepath.Join(data, "com.follow", "clash"), "config.yaml", testNode)
	writeConfig(t, filepath.Join(data, "com.follow", "clash", "profiles"), "123.yaml", testNode)
	var runtime, profile *Config
	entries := Scan(Locations("windows", t.TempDir(), data, ""), []byte("key"))
	for i, e := range entries {
		if e.Client != "FlClash" {
			continue
		}
		switch e.Name {
		case "当前生效配置":
			runtime = &entries[i]
		case "123.yaml":
			profile = &entries[i]
		}
	}
	for _, e := range []*Config{runtime, profile} {
		if e == nil {
			t.Fatalf("missing FlClash config from com.follow/clash: %+v", entries)
		}
		if e.Nodes != 1 || e.Error != "" {
			t.Fatalf("FlClash config not importable: %+v", *e)
		}
	}
}

func TestScanFlClashSkipsFlutterInternalJSONAndMarksCurrentProfile(t *testing.T) {
	const prefs = `{"flutter.config":"{\"currentProfileId\":%s,\"appSetting\":{\"locale\":\"zh_CN\"}}","flutter.token":"private-preference-token"}`
	scan := func(t *testing.T, current string) map[string]Config {
		t.Helper()
		data := t.TempDir()
		root := filepath.Join(data, "com.follow", "clash")
		writeConfig(t, root, "config.yaml", testNode)
		writeConfig(t, root, "profiles/1732000000001.yaml", testNode)
		writeConfig(t, root, "profiles/1732000000002.yaml", testNode)
		writeConfig(t, root, "profiles/imported.json", `{"proxies":[{"name":"json profile","type":"socks5","server":"node.example.com","port":1080}]}`)
		writeConfig(t, root, "settings.json", `{"theme":"dark"}`)
		writeConfig(t, root, "libCachedImageData.json", `[{"key":"https://image.example/private-cache-token","relativePath":"a.png"}]`)
		if current != "" {
			writeConfig(t, root, "shared_preferences.json", strings.Replace(prefs, "%s", current, 1))
		}
		entries := Scan(Locations("windows", t.TempDir(), data, ""), []byte("session"))
		got := map[string]Config{}
		for _, e := range entries {
			if e.Error != "" || e.Nodes != 1 || e.Client != "FlClash" {
				t.Fatalf("unexpected FlClash entry: %s", mustJSON(t, entries))
			}
			got[e.Name] = e
		}
		if len(got) != 4 || len(entries) != 4 || got["imported.json"].Nodes != 1 {
			t.Fatalf("expected runtime config and three importable profiles: %s", mustJSON(t, entries))
		}
		view := mustJSON(t, entries)
		for _, secret := range []string{"private-preference-token", "private-cache-token", root} {
			if strings.Contains(view, secret) {
				t.Fatalf("display metadata leaked %q", secret)
			}
		}
		return got
	}
	for _, test := range []struct{ name, current, want string }{
		{"numeric id", "1732000000002", "1732000000002.yaml"},
		{"string id", `\"1732000000001\"`, "1732000000001.yaml"},
		{"unknown id", "42", ""},
		{"malformed config", `{`, ""},
		{"no preferences", "", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := scan(t, test.current)
			if !got["当前生效配置"].Current {
				t.Fatalf("runtime config.yaml not current: %s", mustJSON(t, got))
			}
			for _, name := range []string{"1732000000001.yaml", "1732000000002.yaml"} {
				if got[name].Current != (name == test.want) {
					t.Fatalf("profile %s current = %v, want %q current: %s", name, got[name].Current, test.want, mustJSON(t, got))
				}
			}
		})
	}

	// FlClash for oixCloud shares the Flutter internals; they must not surface
	// as parse errors next to its app settings config.yaml.
	oixRoot := t.TempDir()
	writeConfig(t, oixRoot, "config.yaml", "mixed-port: 7890\nmode: rule\n")
	writeConfig(t, oixRoot, "shared_preferences.json", strings.Replace(prefs, "%s", "1", 1))
	writeConfig(t, oixRoot, "libCachedImageData.json", `[]`)
	oix := Scan([]Location{{"FlClash for oixCloud", oixRoot, OixCloud, ""}}, []byte("session"))
	if len(oix) != 1 || oix[0].Name != "config.yaml" {
		t.Fatalf("oixCloud Flutter internal files scanned: %s", mustJSON(t, oix))
	}
}
func TestScanFlClashForOixCloudEncryptedProfiles(t *testing.T) {
	const ageBinary = "age-encryption.org/v1\n-> X25519 private-recipient-marker\nciphertext-body\n--- mac\nbinary-payload"
	const ageArmored = "-----BEGIN AGE ENCRYPTED FILE-----\nYWdlLWVuY3J5cHRpb24ub3JnL3Yx\n-----END AGE ENCRYPTED FILE-----\n"

	oixRoot := t.TempDir()
	// Root config.yaml holds app settings with no nodes, while profiles/*.yaml
	// are age ciphertext (both binary and armored forms).
	writeConfig(t, oixRoot, "config.yaml", "mixed-port: 7890\nmode: rule\n")
	writeConfig(t, oixRoot, "profiles/1001.yaml", ageBinary)
	writeConfig(t, oixRoot, "profiles/1002.yaml", ageArmored)

	// A symlink inside profiles/ pointing outside root must never be read.
	outside := t.TempDir()
	writeConfig(t, outside, "outside-secret.yaml", testNode)
	_ = os.Symlink(filepath.Join(outside, "outside-secret.yaml"), filepath.Join(oixRoot, "profiles", "escape.yaml"))

	// An older readable Clash config on the same machine must remain importable
	// and sort ahead of the non-importable encrypted client notice.
	clashRoot := t.TempDir()
	writeConfig(t, clashRoot, "config.yaml", testNode)

	locs := []Location{
		{"FlClash for oixCloud", oixRoot, OixCloud, ""},
		{"Clash / ClashX", clashRoot, Plain, ""},
	}
	configs := Scan(locs, []byte("session"))
	if len(configs) != 2 {
		t.Fatalf("expected 1 importable Clash config + 1 oixCloud encrypted notice, got %s", mustJSON(t, configs))
	}
	if configs[0].Client != "Clash / ClashX" || configs[0].Error != "" || configs[0].Nodes != 1 {
		t.Fatalf("standard readable config broken or misordered: %s", mustJSON(t, configs[0]))
	}
	oix := configs[1]
	if oix.Client != "FlClash for oixCloud" || oix.Name != "加密配置" || oix.Nodes != 0 || len(oix.Data) != 0 || oix.Refreshable {
		t.Fatalf("unexpected oixCloud entry: %s", mustJSON(t, oix))
	}
	for _, want := range []string{"age", "添加来源", "手动添加"} {
		if !strings.Contains(oix.Error, want) {
			t.Fatalf("oixCloud error missing %q: %q", want, oix.Error)
		}
	}
	view := mustJSON(t, configs)
	for _, secret := range []string{oixRoot, outside, "private-recipient-marker", "ciphertext-body", "1001.yaml", "1002.yaml", "private-node-password"} {
		if strings.Contains(view, secret) {
			t.Fatalf("display metadata leaked %q", secret)
		}
	}
	if Scan(locs, []byte("session"))[1].ID != oix.ID {
		t.Fatal("stable encrypted client notice changed handle")
	}
	if Scan(locs, []byte("other-session"))[1].ID == oix.ID {
		t.Fatal("encrypted client notice handle not bound to session")
	}

	// If a plaintext YAML with nodes is present alongside encrypted profiles,
	// it remains importable while the encrypted profiles still surface cleanly.
	writeConfig(t, oixRoot, "profiles/plain.yaml", testNode)
	withPlain := Scan([]Location{{"FlClash for oixCloud", oixRoot, OixCloud, ""}}, []byte("session"))
	if len(withPlain) != 2 || withPlain[0].Error != "" || withPlain[0].Nodes != 1 || withPlain[1].Name != "加密配置" || withPlain[1].Error == "" {
		t.Fatalf("mixed plaintext and encrypted profiles unexpected: %s", mustJSON(t, withPlain))
	}

	// A symlinked profiles/ directory pointing outside root must be ignored.
	escapeRoot := t.TempDir()
	outsideProfiles := t.TempDir()
	writeConfig(t, outsideProfiles, "secret.yaml", ageBinary)
	if err := os.Symlink(outsideProfiles, filepath.Join(escapeRoot, "profiles")); err == nil {
		escaped := Scan([]Location{{"FlClash for oixCloud", escapeRoot, OixCloud, ""}}, []byte("session"))
		if len(escaped) != 0 {
			t.Fatalf("followed outside profiles symlink: %s", mustJSON(t, escaped))
		}
	}

	// Standard Plain/Verge clients with age-encrypted files also get the clear
	// encrypted reason rather than a generic parse error.
	plainRoot := t.TempDir()
	writeConfig(t, plainRoot, "locked.yaml", ageBinary)
	plain := Scan([]Location{{"FlClash", plainRoot, Plain, ""}}, []byte("session"))
	if len(plain) != 1 || !strings.Contains(plain[0].Error, "age") || !strings.Contains(plain[0].Error, "添加来源") {
		t.Fatalf("standard client age file did not report encrypted reason: %s", mustJSON(t, plain))
	}
}

func TestScanWindowsFlClashForOixCloudFollowFlenContainer(t *testing.T) {
	want := filepath.Join("/home/person", "AppData", "Roaming", "com.follow", "FlClash for oixCloud")
	found := false
	for _, loc := range Locations("windows", "/home/person", "", "") {
		if loc.Directory == want {
			found = loc.Client == "FlClash for oixCloud" && loc.Layout == OixCloud
		}
	}
	if !found {
		t.Fatal("missing com.follow FlClash for oixCloud location on windows")
	}
	for _, platform := range []string{"darwin", "linux"} {
		for _, loc := range Locations(platform, "/home/person", "", "") {
			if strings.HasSuffix(loc.Directory, "FlClash for oixCloud") {
				t.Fatal("com.follow FlClash for oixCloud location outside windows:", loc)
			}
		}
	}

	const flen = "FLEN\x00\x01fictional-container-payload"
	data := t.TempDir()
	oixRoot := filepath.Join(data, "com.follow", "FlClash for oixCloud")
	writeConfig(t, oixRoot, "config.yaml", flen)
	writeConfig(t, oixRoot, "profiles/1001.yaml", flen)
	writeConfig(t, filepath.Join(data, "com.follow", "FlClash"), "config.yaml", testNode)
	configs := Scan(Locations("windows", t.TempDir(), data, ""), []byte("session"))
	if len(configs) != 2 {
		t.Fatalf("expected 1 importable FlClash config + 1 oixCloud notice, got %s", mustJSON(t, configs))
	}
	if configs[0].Client != "FlClash" || configs[0].Error != "" || configs[0].Nodes != 1 {
		t.Fatalf("standard FlClash config broken or misordered: %s", mustJSON(t, configs[0]))
	}
	notice := configs[1]
	if notice.Client != "FlClash for oixCloud" || notice.Name != "私有格式配置" || notice.Error != flenConfigError || notice.Nodes != 0 || len(notice.Data) != 0 || notice.Refreshable {
		t.Fatalf("unexpected FLEN notice: %s", mustJSON(t, notice))
	}
	view := mustJSON(t, notice)
	for _, secret := range []string{oixRoot, "fictional-container-payload", "1001.yaml", "config.yaml"} {
		if strings.Contains(view, secret) {
			t.Fatalf("display metadata leaked %q", secret)
		}
	}
	locs := []Location{{"FlClash for oixCloud", oixRoot, OixCloud, ""}}
	first := Scan(locs, []byte("session"))
	if len(first) != 1 || first[0].ID != Scan(locs, []byte("session"))[0].ID || first[0].ID == Scan(locs, []byte("other-session"))[0].ID {
		t.Fatal("FLEN notice handle not stable per session")
	}

	// age and FLEN files in one directory each keep their own reason.
	writeConfig(t, oixRoot, "profiles/1002.yaml", "age-encryption.org/v1\n-> X25519 marker\n--- mac\npayload")
	mixed := Scan(locs, []byte("session"))
	if len(mixed) != 2 || mixed[0].Error != encryptedConfigError || mixed[1].Error != flenConfigError || mixed[0].SourceID == mixed[1].SourceID {
		t.Fatalf("mixed age and FLEN files unexpected: %s", mustJSON(t, mixed))
	}

	// The marker is only meaningful inside oixCloud directories.
	plainRoot := t.TempDir()
	writeConfig(t, plainRoot, "config.yaml", flen)
	plain := Scan([]Location{{"FlClash", plainRoot, Plain, ""}}, []byte("session"))
	if len(plain) != 1 || plain[0].Error == flenConfigError || plain[0].Error == "" {
		t.Fatalf("FLEN marker outside oixCloud changed the reason: %s", mustJSON(t, plain))
	}
}
func TestScanWindowsSakuraCatPrivateConfig(t *testing.T) {
	found := false
	for _, loc := range Locations("windows", "/home/person", "", "") {
		if loc.Client == "SakuraCat" {
			found = loc.Layout == SakuraCat && loc.Directory == filepath.Join("/home/person", "AppData", "Roaming", "SakuraCat", "SakuraCat")
		}
	}
	if !found {
		t.Fatal("missing SakuraCat location on windows")
	}
	for _, platform := range []string{"darwin", "linux"} {
		for _, loc := range Locations(platform, "/home/person", "", "") {
			if loc.Layout == SakuraCat {
				t.Fatal("SakuraCat location outside windows:", loc)
			}
		}
	}

	data := t.TempDir()
	root := filepath.Join(data, "SakuraCat", "SakuraCat")
	writeConfig(t, root, "config.json", "\x00\x17private-encoded-node-password\xff")
	writeConfig(t, root, "offline_cache.json", "U2FrdXJhQ2F0LWNhY2hlLXRva2Vu")
	writeConfig(t, root, "shared_preferences.json", `{"flutter.token":"private-preference-token"}`)
	// Another client's readable config must stay separate and importable.
	writeConfig(t, filepath.Join(data, "ShadowsocksR"), "config.yaml", testNode)
	configs := Scan(Locations("windows", t.TempDir(), data, ""), []byte("session"))
	var notice *Config
	others := 0
	for i, c := range configs {
		if c.Client == "SakuraCat" {
			if notice != nil {
				t.Fatalf("SakuraCat reported more than once: %s", mustJSON(t, configs))
			}
			notice = &configs[i]
		} else if c.Error == "" && c.Nodes == 1 {
			others++
		}
	}
	if notice == nil || others != 1 || configs[len(configs)-1].Client != "SakuraCat" {
		t.Fatalf("unexpected scan result: %s", mustJSON(t, configs))
	}
	if notice.Name != "私有格式配置" || notice.Nodes != 0 || len(notice.Data) != 0 || notice.Refreshable {
		t.Fatalf("unexpected SakuraCat notice: %s", mustJSON(t, *notice))
	}
	for _, want := range []string{"SakuraCat", "私有格式", "本机代理端口", "Clash/Mihomo", "添加来源"} {
		if !strings.Contains(notice.Error, want) {
			t.Fatalf("SakuraCat notice missing %q: %q", want, notice.Error)
		}
	}
	view := mustJSON(t, configs)
	for _, secret := range []string{root, "config.json", "offline_cache.json", "private-encoded-node-password", "U2FrdXJhQ2F0", "private-preference-token"} {
		if strings.Contains(view, secret) {
			t.Fatalf("display metadata leaked %q", secret)
		}
	}
	locs := []Location{{"SakuraCat", root, SakuraCat, ""}}
	id := Scan(locs, []byte("session"))[0].ID
	if id != notice.ID || Scan(locs, []byte("other-session"))[0].ID == id {
		t.Fatal("SakuraCat notice handle not stable per session")
	}

	plain := t.TempDir()
	writeConfig(t, plain, "config.json", `{"proxies":[{"name":"a","type":"http","server":"192.0.2.1","port":1080}]}`)
	if got := Scan([]Location{{"SakuraCat", plain, SakuraCat, ""}}, []byte("session")); len(got) != 1 || got[0].Error != "" || got[0].Nodes != 1 {
		t.Fatalf("plain SakuraCat config.json not importable: %s", mustJSON(t, got))
	}
	empty := t.TempDir()
	writeConfig(t, empty, "shared_preferences.json", `{}`)
	if got := Scan([]Location{{"SakuraCat", empty, SakuraCat, ""}}, []byte("session")); len(got) != 0 {
		t.Fatalf("SakuraCat notice without config files: %s", mustJSON(t, got))
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestScanIgnoresUnsupportedNodeDNSAndRetainsSafeDoH(t *testing.T) {
	root := t.TempDir()
	writeConfig(t, root, "http-dns.yaml", testNode+"dns:\n  proxy-server-nameserver: [http://resolver.example.test/dns-query]\n")
	writeConfig(t, root, "fragment-dns.yaml", testNode+"dns:\n  proxy-server-nameserver: ['https://223.5.5.5/dns-query#skip-cert-verify=true', 'https://doh.pub/dns-query#skip-cert-verify=true', 'tls://223.5.5.5#skip-cert-verify=true']\n")
	writeConfig(t, root, "system.yaml", testNode+"dns:\n  proxy-server-nameserver: [system]\n")
	writeConfig(t, root, "doh.yaml", testNode+"dns:\n  proxy-server-nameserver: [https://resolver.example.test/dns-query]\n")
	entries := Scan([]Location{{"Mihomo", root, Plain, ""}}, []byte("key"))
	got := map[string]Config{}
	for _, e := range entries {
		got[e.Name] = e
	}
	for _, name := range []string{"http-dns.yaml", "fragment-dns.yaml", "system.yaml"} {
		accepted := got[name]
		if accepted.Nodes != 1 || accepted.Error != "" {
			t.Fatalf("config %s with unsupported node DNS blocked import: %s", name, mustJSON(t, accepted))
		}
		if strings.Contains(string(accepted.Data), "proxy-server-nameserver") {
			t.Fatalf("config %s retained unsafe node DNS: %s", name, string(accepted.Data))
		}
	}
	if accepted := got["doh.yaml"]; accepted.Nodes != 1 || accepted.Error != "" || !strings.Contains(string(accepted.Data), "https://resolver.example.test/dns-query") {
		t.Fatalf("remote DoH node DNS rejected or dropped: %s", mustJSON(t, accepted))
	}
}

func TestNodeDataPreservesOnlySourceNodeDNS(t *testing.T) {
	input := []byte(`proxies: [{name: node, type: http, server: node.example.test, port: 8080}]
dns:
  proxy-server-nameserver: [https://resolver.example.test:44443/dns-query]
  nameserver: [https://private-business.example.test/dns-query]
  proxy-server-nameserver-policy: {'+.*': https://private-policy.example.test/dns-query}
  listen: 0.0.0.0:53
`)
	data, warning, err := nodeData(t.TempDir(), "", input)
	if err != nil || warning != "" {
		t.Fatal(err, warning)
	}
	s, _ := managedproxy.Load(t.TempDir())
	if err := s.Import("source", "", data, "source", 0, ""); err != nil {
		t.Fatal(err)
	}
	if len(s.Sources[0].NodeDNS) != 1 || s.Sources[0].NodeDNS[0] != "https://resolver.example.test:44443/dns-query" {
		t.Fatal("local import lost subscription node DNS")
	}
	if strings.Contains(string(data), "private-") || strings.Contains(string(data), "listen") {
		t.Fatal("local import copied unrelated subscription DNS")
	}
}

func TestScanVergeImportsConfigsWithLocalOrMixedNodeDNS(t *testing.T) {
	root := t.TempDir()
	writeConfig(t, root, "clash-verge.yaml", testNode+`dns:
  proxy-server-nameserver:
    - udp://127.0.0.1:7874
`)
	writeConfig(t, root, "profiles.yaml", `current: mixed
items:
  - {uid: mixed, name: MixedDNS, type: remote, file: mixed.yaml, url: 'https://sub.example/token'}
  - {uid: scalar, name: ScalarDNS, type: local, file: scalar.yaml}
`)
	writeConfig(t, root, "profiles/mixed.yaml", testNode+`dns:
  proxy-server-nameserver: [119.29.29.29, 'https://dns.alidns.com/dns-query', 'tls://223.5.5.5', 223.5.5.5]
`)
	writeConfig(t, root, "profiles/scalar.yaml", testNode+"dns: false\n")

	configs := Scan([]Location{{"Clash Verge Rev", root, Verge, ""}}, []byte("session"))
	if len(configs) != 3 {
		t.Fatalf("expected 3 configs, got %s", mustJSON(t, configs))
	}
	byName := map[string]Config{}
	for _, c := range configs {
		if c.Error != "" || c.Nodes != 1 {
			t.Fatalf("config %q failed to import: %s", c.Name, mustJSON(t, c))
		}
		byName[c.Name] = c
	}
	if strings.Contains(string(byName["当前生效配置"].Data), "127.0.0.1") {
		t.Fatal("runtime config retained local UDP DNS")
	}
	if !strings.Contains(string(byName["MixedDNS"].Data), "https://dns.alidns.com/dns-query") || strings.Contains(string(byName["MixedDNS"].Data), "119.29.29.29") || strings.Contains(string(byName["MixedDNS"].Data), "tls://") {
		t.Fatalf("mixed DNS not filtered to remote HTTPS DoH: %s", string(byName["MixedDNS"].Data))
	}
}

func TestScanClashNyanpasuLegacyHomeOnWindows(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, ".config", "clash-nyanpasu")
	// Releases before 1.6 keep core settings in config.yaml and write the
	// merged runtime to clash-verge.yaml; current may list several profiles.
	writeConfig(t, root, "config.yaml", "mixed-port: 7890\nexternal-controller: 127.0.0.1:9090\nsecret: private-controller-secret\n")
	writeConfig(t, root, "clash-verge.yaml", testNode+"mixed-port: 7890\nsecret: private-controller-secret\n")
	writeConfig(t, root, "profiles.yaml", `current:
- rRemote01
chain: []
items:
- uid: rRemote01
  type: remote
  name: My subscription
  file: rRemote01.yaml
  url: https://subscription.example/private-subscription-token
  extra: {upload: 1, download: 2}
  chain: [sScript01]
- uid: sScript01
  type: !script javascript
  name: Script
  file: sScript01.js
- uid: lLocal01
  type: local
  name: Offline
  file: lLocal01.yaml
- uid: lEscape01
  type: local
  file: ../outside.yaml
`)
	writeConfig(t, root, "profiles/rRemote01.yaml", testNode)
	writeConfig(t, root, "profiles/sScript01.js", `throw Error('must never execute')`)
	writeConfig(t, root, "profiles/lLocal01.yaml", `proxies:
  - {name: Offline, type: socks5, server: offline.example, port: 1080}
`)
	byName := map[string]Config{}
	for _, c := range Scan(Locations("windows", home, filepath.Join(home, "AppData", "Roaming"), ""), []byte("key")) {
		if c.Client == "Clash Nyanpasu" {
			if _, dup := byName[c.Name]; dup {
				t.Fatalf("duplicate entry %q", c.Name)
			}
			byName[c.Name] = c
		}
	}
	if len(byName) != 3 {
		t.Fatalf("unexpected Clash Nyanpasu configs: %s", mustJSON(t, byName))
	}
	runtime, remote, local := byName["当前生效配置"], byName["My subscription"], byName["Offline"]
	if runtime.Error != "" || runtime.Nodes != 1 || !runtime.Current || runtime.Refreshable {
		t.Fatalf("runtime config: %s", mustJSON(t, runtime))
	}
	if strings.Contains(string(runtime.Data), "mixed-port") || strings.Contains(string(runtime.Data), "private-controller-secret") {
		t.Fatal("runtime import contains client settings")
	}
	if remote.Error != "" || remote.Nodes != 1 || !remote.Current || !remote.Refreshable || remote.URL != "https://subscription.example/private-subscription-token" {
		t.Fatalf("remote profile: %s", mustJSON(t, remote))
	}
	if local.Error != "" || local.Nodes != 1 || local.Current || local.Refreshable {
		t.Fatalf("local profile: %s", mustJSON(t, local))
	}
	view := mustJSON(t, byName)
	for _, secret := range []string{root, "private-subscription-token", "private-controller-secret"} {
		if strings.Contains(view, secret) {
			t.Fatalf("display metadata leaked %s", secret)
		}
	}
}

func TestScanClashNyanpasuRuntimeFiles(t *testing.T) {
	t.Run("2.x runtime directory", func(t *testing.T) {
		root := t.TempDir()
		// 2.x keeps core settings in the root clash-config.yaml; a missing node
		// list there must not hide or shadow the runtime directory.
		writeConfig(t, root, "application.yaml", "theme: system\n")
		writeConfig(t, root, "clash-config.yaml", "mixed-port: 7890\nsecret: private-controller-secret\n")
		writeConfig(t, root, "runtime/clash-config.yaml", testNode+"mixed-port: 7890\n")
		writeConfig(t, root, "profiles.yaml", `current: subscription-a
items:
  - uid: subscription-a
    name: Subscription A
    type: config
    config:
      type: file
      source:
        type: remote
        file: subscription-a.yaml
        url: https://subscription.example/private-subscription-token
        option: {with_proxy: false}
      transforms: [normalize-nodes]
  - uid: offline
    name: Offline
    type: config
    config:
      type: file
      source:
        type: local
        binding: {type: managed, file: offline.yaml}
  - uid: all
    name: All
    type: config
    config: {type: composition, base: subscription-a, extend_proxies_from: [offline]}
  - uid: normalize-nodes
    name: Normalize Nodes
    type: transform
    transform:
      type: overlay
      source:
        type: local
        binding: {type: managed, file: normalize-nodes.yaml}
`)
		writeConfig(t, root, "profiles/subscription-a.yaml", testNode)
		writeConfig(t, root, "profiles/offline.yaml", testNode)
		writeConfig(t, root, "profiles/normalize-nodes.yaml", testNode)
		configs := Scan([]Location{{"Clash Nyanpasu", root, Nyanpasu, ""}}, []byte("key"))
		byName := map[string]Config{}
		for _, c := range configs {
			if c.Error != "" {
				t.Fatalf("unexpected error entry: %s", mustJSON(t, c))
			}
			byName[c.Name] = c
		}
		if len(configs) != 3 || byName["当前生效配置"].Nodes != 1 || !byName["当前生效配置"].Current {
			t.Fatalf("unexpected configs: %s", mustJSON(t, configs))
		}
		if a := byName["Subscription A"]; !a.Current || !a.Refreshable || a.Nodes != 1 {
			t.Fatalf("remote profile: %s", mustJSON(t, a))
		}
		if o := byName["Offline"]; o.Current || o.Refreshable || o.Nodes != 1 {
			t.Fatalf("local profile: %s", mustJSON(t, o))
		}
	})
	t.Run("1.6 root runtime file", func(t *testing.T) {
		root := t.TempDir()
		writeConfig(t, root, "clash-config.yaml", testNode+"mixed-port: 7890\n")
		configs := Scan([]Location{{"Clash Nyanpasu", root, Nyanpasu, ""}}, []byte("key"))
		if len(configs) != 1 || configs[0].Error != "" || configs[0].Nodes != 1 || !configs[0].Current {
			t.Fatalf("unexpected configs: %s", mustJSON(t, configs))
		}
	})
	t.Run("no runtime nodes", func(t *testing.T) {
		root := t.TempDir()
		writeConfig(t, root, "clash-config.yaml", "mixed-port: 7890\n")
		configs := Scan([]Location{{"Clash Nyanpasu", root, Nyanpasu, ""}}, []byte("key"))
		if len(configs) != 1 || configs[0].Error == "" || configs[0].Name != "当前生效配置" {
			t.Fatalf("unexpected configs: %s", mustJSON(t, configs))
		}
	})
}

func TestLocationsClashNyanpasu(t *testing.T) {
	nyanpasu := func(locations []Location) []string {
		var dirs []string
		for _, loc := range locations {
			if loc.Client == "Clash Nyanpasu" {
				if loc.Layout != Nyanpasu {
					t.Fatalf("unexpected layout: %+v", loc)
				}
				dirs = append(dirs, loc.Directory)
			}
		}
		return dirs
	}
	home := "/home/person"
	legacy := filepath.Join(home, ".config", "clash-nyanpasu")
	for _, test := range []struct {
		platform, dataHome, configHome string
		want                           []string
	}{
		{"windows", "", "", []string{filepath.Join(home, "AppData", "Roaming", "Clash Nyanpasu", "config"), legacy}},
		{"darwin", "", "", []string{filepath.Join(home, "Library", "Application Support", "Clash Nyanpasu", "config"), legacy}},
		{"linux", "", "", []string{legacy}},
		{"linux", "/custom/data", "/custom/config", []string{filepath.Join("/custom/config", "clash-nyanpasu"), legacy}},
	} {
		got := nyanpasu(Locations(test.platform, home, test.dataHome, test.configHome))
		if strings.Join(got, "|") != strings.Join(test.want, "|") {
			t.Fatalf("%s (%q): got %q, want %q", test.platform, test.configHome, got, test.want)
		}
	}
}

// #867: ClashX Meta's YAML under ~/.config/clash.meta is offered on macOS only.
func TestScanClashXMetaOnMacOS(t *testing.T) {
	home := t.TempDir()
	writeConfig(t, filepath.Join(home, ".config", "clash.meta"), "config.yaml", testNode)
	var found *Config
	entries := Scan(Locations("darwin", home, "", ""), []byte("key"))
	for i, e := range entries {
		if e.Client == "ClashX Meta" && e.Name == "config.yaml" {
			found = &entries[i]
		}
	}
	if found == nil || found.Nodes != 1 || found.Error != "" {
		t.Fatalf("ClashX Meta config not importable: %+v", entries)
	}
	custom := filepath.Join(t.TempDir(), "xdg")
	var dirs []string
	for _, loc := range Locations("darwin", home, "", custom) {
		if loc.Client == "ClashX Meta" {
			dirs = append(dirs, loc.Directory)
		}
	}
	if want := filepath.Join(home, ".config", "clash.meta") + "|" + filepath.Join(custom, "clash.meta"); strings.Join(dirs, "|") != want {
		t.Fatalf("ClashX Meta directories = %q, want %q", dirs, want)
	}
	for _, platform := range []string{"linux", "windows"} {
		for _, loc := range Locations(platform, home, "", "") {
			if loc.Client == "ClashX Meta" {
				t.Fatalf("%s offers ClashX Meta: %+v", platform, loc)
			}
		}
	}
}

func TestScanAbsoluteProviderPaths(t *testing.T) {
	const cache = `proxies:
  - {name: Residential, type: socks5, server: residential.example, port: 1080, password: private-provider-password}
`
	scan := func(t *testing.T, root, providerPath string) Config {
		t.Helper()
		writeConfig(t, root, "config.yaml", testNode+"proxy-providers:\n  demo: {path: '"+strings.ReplaceAll(providerPath, "'", "''")+"'}\n")
		configs := Scan([]Location{{"FlClash", root, Plain, ""}}, []byte("session"))
		if len(configs) != 1 || configs[0].Error != "" {
			t.Fatalf("unexpected configs: %s", mustJSON(t, configs))
		}
		return configs[0]
	}
	t.Run("inside root", func(t *testing.T) {
		root := t.TempDir()
		writeConfig(t, root, "profiles/providers/demo/proxies/cache.yaml", cache)
		c := scan(t, root, filepath.Join(root, "profiles", "providers", "demo", "proxies", "cache.yaml"))
		if c.Nodes != 2 || c.Warning != "" || !strings.Contains(string(c.Data), "private-provider-password") {
			t.Fatalf("absolute provider path inside root not read: %s", mustJSON(t, c))
		}
	})
	t.Run("outside root", func(t *testing.T) {
		root, outside := t.TempDir(), t.TempDir()
		writeConfig(t, outside, "cache.yaml", cache)
		c := scan(t, root, filepath.Join(outside, "cache.yaml"))
		if c.Nodes != 1 || c.Warning == "" || strings.Contains(string(c.Data), "private-provider-password") {
			t.Fatalf("absolute provider path outside root was read: %s", mustJSON(t, c))
		}
	})
	t.Run("link escaping root", func(t *testing.T) {
		root, outside := t.TempDir(), t.TempDir()
		writeConfig(t, outside, "cache.yaml", cache)
		if err := os.Symlink(outside, filepath.Join(root, "providers")); err != nil {
			t.Skipf("cannot create symlink: %v", err)
		}
		c := scan(t, root, filepath.Join(root, "providers", "cache.yaml"))
		if c.Nodes != 1 || c.Warning == "" || strings.Contains(string(c.Data), "private-provider-password") {
			t.Fatalf("provider cache read through escaping link: %s", mustJSON(t, c))
		}
	})
}

func TestPlainScanKeepsCurrentConfigsWithinLimit(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < 40; i++ {
		writeConfig(t, root, fmt.Sprintf("A%02d.yaml", i), testNode)
	}
	current := []string{"config.json", "config.yaml", "gui-config.json"}
	if runtime.GOOS == "windows" {
		current = []string{"Config.YAML", "Gui-Config.JSON", "config.json"}
	}
	for _, name := range current {
		writeConfig(t, root, name, testNode)
	}
	got := Scan([]Location{{Client: "Clash", Directory: root, Layout: Plain}}, []byte("test"))
	if len(got) != 32 {
		t.Fatalf("got %d entries; want 32", len(got))
	}
	for i, c := range got {
		want := ""
		if i < len(current) {
			want = current[i]
		} else {
			want = fmt.Sprintf("A%02d.yaml", i-len(current))
		}
		if c.Name != want || c.Current != (i < len(current)) || c.Nodes != 1 || c.Error != "" {
			t.Fatalf("entry %d: name=%q current=%t nodes=%d error=%q, want %q", i, c.Name, c.Current, c.Nodes, c.Error, want)
		}
	}
}

// #1599: 飞鸟加速 keeps nodes in clash/config.yaml. The sibling clashExtra
// directory is a second core, and its config.yaml is a runtime copy.
func TestScanFeiNiaoOnMacOS(t *testing.T) {
	home := t.TempDir()
	base := filepath.Join(home, "Library", "Application Support", "com.fnjs.clash")
	writeConfig(t, filepath.Join(base, "clash"), "config.yaml", `proxies:
  - {name: Example, type: vless, server: proxy.example, port: 443, uid: fixture-user-id}
`)
	writeConfig(t, base, "config.yaml", `proxies:
  - {name: Parent, type: ss, server: parent.example, port: 443, cipher: aes-128-gcm, password: parent-secret}
`)
	writeConfig(t, filepath.Join(base, "clashExtra"), "config.yaml", `proxies:
  - {name: Extra, type: ss, server: extra.example, port: 443, cipher: aes-128-gcm, password: extra-secret}
`)
	wantDir := filepath.Join(home, "Library", "Application Support", "com.fnjs.clash", "clash")
	var dirs []string
	for _, loc := range Locations("darwin", home, "", "") {
		if loc.Client == "飞鸟加速" {
			if loc.Layout != Plain {
				t.Fatalf("layout = %v", loc.Layout)
			}
			dirs = append(dirs, loc.Directory)
		}
	}
	if strings.Join(dirs, "|") != wantDir {
		t.Fatalf("directories = %q, want %q", dirs, wantDir)
	}
	for _, platform := range []string{"linux", "windows"} {
		for _, loc := range Locations(platform, home, "", "") {
			if loc.Client == "飞鸟加速" {
				t.Fatalf("%s offers 飞鸟加速: %+v", platform, loc)
			}
		}
	}
	entries := Scan(Locations("darwin", home, "", ""), []byte("key"))
	if len(entries) != 1 || entries[0].Client != "飞鸟加速" || entries[0].Name != "config.yaml" || !entries[0].Current || entries[0].Nodes != 1 || entries[0].Error != "" {
		t.Fatalf("飞鸟加速 config: %s", mustJSON(t, entries))
	}
	view := mustJSON(t, entries)
	for _, secret := range []string{"fixture-user-id", "parent-secret", "extra-secret", "extra.example", "parent.example"} {
		if strings.Contains(view, secret) {
			t.Fatalf("display metadata leaked %s", secret)
		}
	}
	for _, secret := range []string{"extra.example", "extra-secret", "parent.example", "parent-secret"} {
		if strings.Contains(string(entries[0].Data), secret) {
			t.Fatal("imported a config outside clash/")
		}
	}
	nodes, err := managedproxy.Parse(entries[0].Data, "feiniao")
	if err != nil || len(nodes) != 1 || nodes[0].Type != "vless" || nodes[0].Config["uuid"] != "fixture-user-id" || nodes[0].Config["uid"] != nil {
		t.Fatalf("discovered node was not normalized: %v %+v", err, nodes)
	}
}

func TestMacVortexSharedCacheNotice(t *testing.T) {
	home := t.TempDir()
	locs := Locations("darwin", home, "", "")
	key := []byte("test")
	if got := Scan(locs, key); len(got) != 0 {
		t.Fatalf("unexpected initial entries: %d", len(got))
	}
	dir := filepath.Join(home, ".config", "com.vortex.helper")
	for _, content := range []string{"fixture-private-token", testNode} {
		writeConfig(t, dir, "config.yaml", content)
		got := Scan(locs, key)
		if len(got) != 1 || !got[0].MigrationGuide || got[0].Error == "" || got[0].Nodes != 0 || len(got[0].Data) != 0 || got[0].Refreshable || strings.Contains(mustJSON(t, got), "fixture-private-token") {
			t.Fatalf("unexpected notice: %s", mustJSON(t, got))
		}
	}
	if got := Scan(Locations("windows", home, "", ""), key); len(got) != 0 {
		t.Fatal("macOS cache reported on Windows")
	}
}

func TestLocalClashJSONSurrogatePairsInConfigAndCache(t *testing.T) {
	root := t.TempDir()
	writeConfig(t, root, "cache.yaml", `{"payload":[{"name":"\ud83e\uddea B","type":"http","server":"b.example","port":443}]}`)
	data := []byte(`{"proxies":[{"name":"\ud83e\uddea A","type":"http","server":"a.example","port":443}],"proxy-providers":{"p":{"path":"cache.yaml"}}}`)
	out, warning, err := nodeData(root, "", data)
	if err != nil || warning != "" {
		t.Fatal(warning, err)
	}
	nodes, err := managedproxy.Parse(out, "test")
	if err != nil || len(nodes) != 2 || nodes[0].Name != "🧪 A" || nodes[1].Name != "🧪 B" {
		t.Fatalf("unexpected imported nodes %v, %v", nodes, err)
	}
}

func TestScanClashInlineProviderNameOverride(t *testing.T) {
	root := t.TempDir()
	writeConfig(t, root, "clash-verge.yaml", `proxy-providers:
  sg:
    type: inline
    override: {additional-prefix: "SG | "}
    payload: [{name: node, type: http, server: sg.example, port: 443}]
  filtered:
    type: inline
    exclude-filter: blocked
    payload: [{name: blocked, type: http, server: test.example, port: 80}]
`)
	configs := Scan([]Location{{"Clash Verge Rev", root, Verge, ""}}, []byte("session"))
	if len(configs) != 1 || configs[0].Nodes != 1 || configs[0].Skipped != 1 {
		t.Fatalf("unexpected preview: %s", mustJSON(t, configs))
	}
	nodes, err := managedproxy.Parse(configs[0].Data, "test")
	if err != nil || len(nodes) != 1 || nodes[0].Name != "SG | node" {
		t.Fatalf("unexpected nodes %v, %v", nodes, err)
	}
}
