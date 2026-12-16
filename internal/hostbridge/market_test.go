package hostbridge

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type tarFile struct {
	name string
	body string
	kind byte
}

func packTar(t *testing.T, files ...tarFile) []byte {
	t.Helper()
	var packed bytes.Buffer
	compressed := gzip.NewWriter(&packed)
	archive := tar.NewWriter(compressed)
	for _, file := range files {
		kind := file.kind
		if kind == 0 {
			kind = tar.TypeReg
		}
		header := &tar.Header{Name: file.name, Typeflag: kind, Mode: 0o755, Size: int64(len(file.body))}
		if kind == tar.TypeSymlink {
			header.Linkname, header.Size = file.body, 0
		}
		if err := archive.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if kind == tar.TypeReg {
			if _, err := archive.Write([]byte(file.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	if err := compressed.Close(); err != nil {
		t.Fatal(err)
	}
	return packed.Bytes()
}

const marketManifest = `{"name":"notes","version":"1.2.0","description":"Keeps notes","permissions":["files"],"command":["python3","server.py"]}`

func serveMarket(t *testing.T, archives map[string][]byte, entries func(base string) []MarketEntry) (Market, *http.Client) {
	t.Helper()
	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	market := Market{IndexURL: server.URL + "/index.json", ArchivePrefix: server.URL + "/dist/"}
	mux.HandleFunc("/index.json", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"version": 1, "plugins": entries(market.ArchivePrefix)})
	})
	mux.HandleFunc("/dist/", func(w http.ResponseWriter, r *http.Request) {
		data, ok := archives[strings.TrimPrefix(r.URL.Path, "/dist/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(data)
	})
	return market, server.Client()
}

func entryFor(base, file string, data []byte) MarketEntry {
	digest := sha256.Sum256(data)
	return MarketEntry{Name: "notes", Version: "1.2.0", Description: "Keeps notes", Permissions: []string{"files"},
		Archive: base + file, SHA256: hex.EncodeToString(digest[:]), Bytes: int64(len(data))}
}

func TestMarketInstallsAVerifiedPlugin(t *testing.T) {
	good := packTar(t, tarFile{name: "notes/", kind: tar.TypeDir}, tarFile{name: "notes/plugin.json", body: marketManifest}, tarFile{name: "notes/lib/server.py", body: "print()"})
	market, client := serveMarket(t, map[string][]byte{"notes-1.2.0.tar.gz": good}, func(base string) []MarketEntry {
		elsewhere := entryFor(base, "notes-1.2.0.tar.gz", good)
		elsewhere.Name, elsewhere.Archive = "elsewhere", "https://example.com/x.tar.gz"
		nested := entryFor(base, "../index.json", good)
		nested.Name = "nested"
		return []MarketEntry{entryFor(base, "notes-1.2.0.tar.gz", good), elsewhere, nested, entryFor(base, "notes-1.2.0.tar.gz", good)}
	})
	entries, err := market.Fetch(context.Background(), client)
	if err != nil || len(entries) != 1 || entries[0].Name != "notes" {
		t.Fatalf("entries %+v: %v", entries, err)
	}
	dir := t.TempDir()
	if err := market.Install(context.Background(), client, entries[0], dir); err != nil {
		t.Fatal(err)
	}
	if manifest, err := LoadManifest(filepath.Join(dir, "notes")); err != nil || manifest.Version != "1.2.0" {
		t.Fatalf("manifest %+v: %v", manifest, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "notes", "lib", "server.py")); err != nil {
		t.Fatal(err)
	}
	if err := market.Install(context.Background(), client, entries[0], dir); err == nil {
		t.Fatal("replaced an installed plugin")
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".installing-*")); len(left) != 0 {
		t.Fatalf("left %v behind", left)
	}
}

func TestMarketRefusesArchivesThatAreNotWhatTheListSays(t *testing.T) {
	good := packTar(t, tarFile{name: "notes/plugin.json", body: marketManifest})
	cases := map[string][]byte{
		"escapes":     packTar(t, tarFile{name: "notes/plugin.json", body: marketManifest}, tarFile{name: "notes/../../evil", body: "x"}),
		"outside":     packTar(t, tarFile{name: "notes/plugin.json", body: marketManifest}, tarFile{name: "other/file", body: "x"}),
		"link":        packTar(t, tarFile{name: "notes/plugin.json", body: marketManifest}, tarFile{name: "notes/link", body: "/etc/passwd", kind: tar.TypeSymlink}),
		"version":     packTar(t, tarFile{name: "notes/plugin.json", body: strings.Replace(marketManifest, "1.2.0", "9.9.9", 1)}),
		"permissions": packTar(t, tarFile{name: "notes/plugin.json", body: strings.Replace(marketManifest, `["files"]`, `["files","commands"]`, 1)}),
		"manifest":    packTar(t, tarFile{name: "notes/readme", body: "x"}),
	}
	archives := map[string][]byte{"good.tar.gz": good}
	for name, data := range cases {
		archives[name+".tar.gz"] = data
	}
	market, client := serveMarket(t, archives, func(string) []MarketEntry { return nil })
	for name, data := range cases {
		dir := t.TempDir()
		if err := market.Install(context.Background(), client, entryFor(market.ArchivePrefix, name+".tar.gz", data), dir); err == nil {
			t.Errorf("%s: installed", name)
		}
		if left, _ := os.ReadDir(dir); len(left) != 0 {
			t.Errorf("%s: left %v behind", name, left)
		}
		if _, err := os.Stat(filepath.Join(filepath.Dir(dir), "evil")); err == nil {
			t.Errorf("%s: wrote outside the plugin folder", name)
		}
	}
	// The digest in the list is for other bytes than the server sends.
	tampered := entryFor(market.ArchivePrefix, "good.tar.gz", good)
	tampered.SHA256 = strings.Repeat("0", 64)
	if err := market.Install(context.Background(), client, tampered, t.TempDir()); err == nil {
		t.Error("installed an archive that does not match its digest")
	}
	short := entryFor(market.ArchivePrefix, "good.tar.gz", good)
	short.Bytes--
	if err := market.Install(context.Background(), client, short, t.TempDir()); err == nil {
		t.Error("installed an archive larger than the list says")
	}
}

func TestPluginIcons(t *testing.T) {
	dir := t.TempDir()
	write := func(icon string) {
		manifest := strings.Replace(marketManifest, `"permissions"`, `"icon":"`+icon+`","permissions"`, 1)
		if err := os.WriteFile(filepath.Join(dir, ManifestFile), []byte(manifest), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, bad := range []string{"../icon.png", "/etc/icon.png", "icon.gif", "a/../icon.svg", "icon.html"} {
		write(bad)
		if _, err := LoadManifest(dir); err == nil {
			t.Errorf("accepted icon %q", bad)
		}
	}
	write("art/icon.svg")
	if _, _, err := ReadIcon(dir); err == nil {
		t.Fatal("read an icon that is not there")
	}
	if err := os.MkdirAll(filepath.Join(dir, "art"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "art", "icon.svg"), []byte("<svg/>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if data, kind, err := ReadIcon(dir); err != nil || kind != "image/svg+xml" || string(data) != "<svg/>" {
		t.Fatalf("icon %q %q: %v", data, kind, err)
	}

	market := Market{IndexURL: "https://example.test/index.json", ArchivePrefix: "https://example.test/dist/", IconPrefix: "https://example.test/plugins/"}
	icons := map[string]string{
		"https://example.test/plugins/notes/icon.png":      "https://example.test/plugins/notes/icon.png",
		"https://example.test/plugins/other/icon.png":      "",
		"https://elsewhere.test/plugins/notes/icon.png":    "",
		"https://example.test/plugins/notes/../x/icon.png": "",
		"https://example.test/plugins/notes/icon.png?x=1":  "",
		"https://example.test/plugins/notes/page.html":     "",
	}
	for icon, want := range icons {
		entry := MarketEntry{Name: "notes", Version: "1", Archive: market.ArchivePrefix + "notes-1.tar.gz", SHA256: strings.Repeat("a", 64), Bytes: 10, Icon: icon}
		body, _ := json.Marshal(map[string]any{"version": 1, "plugins": []MarketEntry{entry}})
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(body) }))
		served := market
		served.IndexURL = server.URL
		entries, err := served.Fetch(context.Background(), server.Client())
		server.Close()
		if err != nil || len(entries) != 1 || entries[0].Icon != want {
			t.Errorf("icon %q: got %+v, %v", icon, entries, err)
		}
	}
}

func TestMarketShowsOnlyWellFormedSources(t *testing.T) {
	good := packTar(t, tarFile{name: "notes/plugin.json", body: marketManifest})
	sources := map[string]*Source{
		"notes":   {Project: "example/notes-server", Version: "2.3.1", License: "Apache-2.0 OR MIT", URL: "https://github.com/example/notes-server"},
		"bare":    {Project: "notes-server"},
		"plain":   {Project: "notes", URL: "http://example.com/notes"},
		"spoofed": {Project: "notes", URL: "https://user@example.com/"},
		"license": {Project: "notes", License: "MIT; see <a>"},
		"blank":   {Project: " "},
		"control": {Project: "notes\nserver"},
	}
	market, client := serveMarket(t, nil, func(base string) []MarketEntry {
		var list []MarketEntry
		for name, source := range sources {
			entry := entryFor(base, "notes-1.2.0.tar.gz", good)
			entry.Name, entry.Source = name, source
			list = append(list, entry)
		}
		// An index written before sources existed still reads.
		older := entryFor(base, "notes-1.2.0.tar.gz", good)
		older.Name = "older"
		return append(list, older)
	})
	entries, err := market.Fetch(context.Background(), client)
	if err != nil || len(entries) != len(sources)+1 {
		t.Fatalf("entries %+v: %v", entries, err)
	}
	for _, entry := range entries {
		kept := entry.Name == "notes" || entry.Name == "bare"
		if (entry.Source != nil) != kept {
			t.Errorf("%s: source %+v, want kept=%v", entry.Name, entry.Source, kept)
		}
	}
}

func TestMarketOptionalRuntimeAndPlatforms(t *testing.T) {
	good := packTar(t, tarFile{name: "notes/plugin.json", body: marketManifest})
	market, client := serveMarket(t, nil, func(base string) []MarketEntry {
		unix := entryFor(base, "notes-1.2.0.tar.gz", good)
		unix.Platforms = []string{"darwin", "linux"}
		unix.Runtime = "python3"
		win := entryFor(base, "notes-1.2.0.tar.gz", good)
		win.Platforms = []string{"windows"}
		win.Target = "win32-x64"
		win.Runtime = "powershell"
		bad := entryFor(base, "notes-1.2.0.tar.gz", good)
		bad.Name = "bad-rt"
		bad.Runtime = "python3; rm -rf /"
		return []MarketEntry{unix, win, bad}
	})
	entries, err := market.Fetch(context.Background(), client)
	if err != nil || len(entries) != 2 {
		t.Fatalf("entries %+v: %v", entries, err)
	}
	for _, entry := range entries {
		switch entry.Name {
		case "notes":
			if entry.Runtime == "" {
				t.Errorf("notes runtime was dropped")
			}
			wantPlatforms := []string{"darwin", "windows", "linux"}
			if strings.Join(entry.AllPlatforms, ",") != strings.Join(wantPlatforms, ",") {
				t.Errorf("notes AllPlatforms %v, want %v", entry.AllPlatforms, wantPlatforms)
			}
		case "bad-rt":
			if entry.Runtime != "" {
				t.Errorf("malformed runtime kept: %q", entry.Runtime)
			}
		}
	}
}

func TestMarketSanitizesAuthorAndI18n(t *testing.T) {
	digest := strings.Repeat("a", 64)
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		index := map[string]any{
			"version": 1,
			"plugins": []map[string]any{{
				"name":        "clock",
				"version":     "0.1.4",
				"description": "Tells the current time.",
				"permissions": []string{},
				"author":      map[string]any{"name": " Lee-xeo ", "official": true},
				"i18n": map[string]any{
					"zh-CN":   map[string]string{"displayName": " 时钟 ", "description": "获取当前时间。"},
					"fr":      map[string]string{"displayName": "Horloge", "description": "Indique l'heure actuelle."},
					"bad key": map[string]string{"description": "ignored"},
					"ru":      map[string]string{"description": "has\x00control"},
				},
				"archive": server.URL + "/dist/clock-0.1.4.tar.gz",
				"sha256":  digest,
				"bytes":   100,
			}},
		}
		_ = json.NewEncoder(w).Encode(index)
	}))
	defer server.Close()
	market := Market{IndexURL: server.URL + "/index.json", ArchivePrefix: server.URL + "/dist/"}
	entries, err := market.Fetch(context.Background(), server.Client())
	if err != nil || len(entries) != 1 {
		t.Fatalf("Fetch: %v (%d entries)", err, len(entries))
	}
	entry := entries[0]
	if entry.Author == nil || entry.Author.Name != "Lee-xeo" || !entry.Author.Official {
		t.Fatalf("unexpected author: %+v", entry.Author)
	}
	if len(entry.I18n) != 2 || entry.I18n["zh-CN"].DisplayName != "时钟" || entry.I18n["zh-CN"].Description != "获取当前时间。" || entry.I18n["fr"].DisplayName != "Horloge" {
		t.Fatalf("unexpected i18n: %+v", entry.I18n)
	}
}

func TestLoadI18nReadsPlainFileOnly(t *testing.T) {
	dir := t.TempDir()
	if got := LoadI18n(dir); got != nil {
		t.Fatalf("missing i18n.json should return nil, got %+v", got)
	}
	if err := os.WriteFile(filepath.Join(dir, I18nFile), []byte(`{"zh-CN":{"displayName":"时钟","description":"显示当前时间。"},"bad!":{"description":"skip"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	got := LoadI18n(dir)
	if len(got) != 1 || got["zh-CN"].DisplayName != "时钟" || got["zh-CN"].Description != "显示当前时间。" {
		t.Fatalf("unexpected LoadI18n result: %+v", got)
	}
	linkDir := t.TempDir()
	if err := os.Symlink(filepath.Join(dir, I18nFile), filepath.Join(linkDir, I18nFile)); err == nil {
		if linked := LoadI18n(linkDir); linked != nil {
			t.Fatalf("symlinked i18n.json must be ignored, got %+v", linked)
		}
	}
}

func TestMarketInstallsFromReleaseAndFallsBackToRaw(t *testing.T) {
	good := packTar(t, tarFile{name: "notes/", kind: tar.TypeDir}, tarFile{name: "notes/plugin.json", body: marketManifest})
	bad := packTar(t, tarFile{name: "notes/plugin.json", body: strings.Replace(marketManifest, "1.2.0", "9.9.9", 1)})

	var releaseMode string
	var releaseHits, rawHits int
	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	defer server.Close()

	mux.HandleFunc("/releases/download/packages/", func(w http.ResponseWriter, r *http.Request) {
		releaseHits++
		switch releaseMode {
		case "redirect":
			http.Redirect(w, r, "/cdn/notes-1.2.0.tar.gz", http.StatusFound)
		case "corrupt":
			_, _ = w.Write(bad)
		case "hung":
			<-r.Context().Done()
		default:
			http.NotFound(w, r)
		}
	})
	mux.HandleFunc("/cdn/notes-1.2.0.tar.gz", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(good)
	})
	mux.HandleFunc("/dist/notes-1.2.0.tar.gz", func(w http.ResponseWriter, r *http.Request) {
		rawHits++
		_, _ = w.Write(good)
	})

	market := Market{
		IndexURL:             server.URL + "/index.json",
		ArchivePrefix:        server.URL + "/dist/",
		ReleaseArchivePrefix: server.URL + "/releases/download/packages/",
	}
	entry := entryFor(market.ArchivePrefix, "notes-1.2.0.tar.gz", good)

	// 1. Release succeeds via 302 redirect: raw archive is never hit.
	releaseMode = "redirect"
	if err := market.Install(context.Background(), server.Client(), entry, t.TempDir()); err != nil {
		t.Fatalf("install via release redirect: %v", err)
	}
	if releaseHits != 1 || rawHits != 0 {
		t.Fatalf("hits after release redirect: release=%d raw=%d, want 1/0", releaseHits, rawHits)
	}

	// 2. Release 404: falls back transparently to raw archive.
	releaseMode = "missing"
	if err := market.Install(context.Background(), server.Client(), entry, t.TempDir()); err != nil {
		t.Fatalf("install fallback on 404: %v", err)
	}
	if releaseHits != 2 || rawHits != 1 {
		t.Fatalf("hits after 404 fallback: release=%d raw=%d, want 2/1", releaseHits, rawHits)
	}

	// 3. Release digest mismatch: falls back transparently to raw archive.
	releaseMode = "corrupt"
	if err := market.Install(context.Background(), server.Client(), entry, t.TempDir()); err != nil {
		t.Fatalf("install fallback on digest mismatch: %v", err)
	}
	if releaseHits != 3 || rawHits != 2 {
		t.Fatalf("hits after corrupt fallback: release=%d raw=%d, want 3/2", releaseHits, rawHits)
	}

	// 4. Release never answers: the install does not wait out the client's
	// timeout before it uses the raw archive.
	previous := marketReleaseTimeout
	marketReleaseTimeout = 50 * time.Millisecond
	defer func() { marketReleaseTimeout = previous }()
	releaseMode = "hung"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := market.Install(ctx, server.Client(), entry, t.TempDir()); err != nil {
		t.Fatalf("install fallback on a hung release: %v", err)
	}
	if rawHits != 3 {
		t.Fatalf("raw hits after hung release = %d, want 3", rawHits)
	}
}

func TestMarketFetchDoesNotBlockOnHungStatsAndValidatesStats(t *testing.T) {
	good := packTar(t, tarFile{name: "notes/plugin.json", body: marketManifest})
	statsStatus := http.StatusOK
	statsBody := `{"version":1,"updatedAt":"2026-12-03T00:00:00Z","downloads":{"notes":128,"zero":0,"neg":-5,"../bad":99}}`
	releaseStats := make(chan struct{})
	defer close(releaseStats)
	blockStats := true

	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	defer server.Close()

	market := Market{
		IndexURL:      server.URL + "/index.json",
		ArchivePrefix: server.URL + "/dist/",
		StatsURL:      server.URL + "/releases/download/packages/stats.json",
	}
	mux.HandleFunc("/index.json", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"version": 1, "plugins": []MarketEntry{entryFor(market.ArchivePrefix, "notes-1.2.0.tar.gz", good)}})
	})
	mux.HandleFunc("/releases/download/packages/stats.json", func(w http.ResponseWriter, r *http.Request) {
		if blockStats {
			select {
			case <-releaseStats:
			case <-r.Context().Done():
				return
			}
		}
		w.WriteHeader(statsStatus)
		_, _ = w.Write([]byte(statsBody))
	})

	start := time.Now()
	entries, err := market.Fetch(context.Background(), server.Client())
	if err != nil || len(entries) != 1 {
		t.Fatalf("Fetch with hung stats: %+v, err=%v", entries, err)
	}
	if elapsed := time.Since(start); elapsed >= time.Second {
		t.Fatalf("Fetch blocked on stats for %v", elapsed)
	}

	blockStats = false
	counts, err := market.FetchStats(context.Background(), server.Client())
	if err != nil {
		t.Fatalf("FetchStats: %v", err)
	}
	if len(counts) != 1 || counts["notes"] != 128 {
		t.Fatalf("unexpected FetchStats result: %+v", counts)
	}

	statsStatus = http.StatusNotFound
	if _, err := market.FetchStats(context.Background(), server.Client()); err == nil {
		t.Fatal("expected FetchStats to fail on 404")
	}

	statsStatus = http.StatusOK
	statsBody = `{"version":2,"downloads":{"notes":999}}`
	if _, err := market.FetchStats(context.Background(), server.Client()); err == nil {
		t.Fatal("expected FetchStats to reject version 2")
	}
}
