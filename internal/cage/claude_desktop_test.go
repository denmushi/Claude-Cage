package cage

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestDesktopCallbackFocusAfterHandoff(t *testing.T) {
	skipGuestScriptOnWindows(t)
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node unavailable")
	}
	for _, identity := range []string{"cage", "cage-browser"} {
		for _, tc := range []struct {
			name, url, path, login string
			fail, parameter        bool
		}{
			{"callback", "claude://login?code=private-test-value", "/desktop-focus", "", false, false},
			{"failed-callback", "claude://login?code=private-test-value", "", "", true, false},
			{"web-link", "https://example.com/login", "/new", "", false, false},
			{"cli-login", "https://claude.ai/oauth/authorize?state=private-test-value", "/login-open", "1234567890abcdef", false, false},
			{"finish-cli-login", "--finish-login", "/login-finish", "1234567890abcdef", false, false},
			{"cli-login-argument", "https://claude.ai/oauth/authorize?state=private-test-value", "/login-open", strings.Repeat("a", 24), false, true},
			{"finish-cli-login-argument", "--finish-login", "/login-finish", strings.Repeat("a", 24), false, true},
		} {
			t.Run(identity+"/"+tc.name, func(t *testing.T) {
				dir := t.TempDir()
				type request struct{ Path, Auth, URL, Login string }
				requests := make(chan request, 2)
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var body struct {
						URL   string `json:"url"`
						Login string `json:"login"`
					}
					_ = json.NewDecoder(r.Body).Decode(&body)
					requests <- request{r.URL.Path, r.Header.Get("Authorization"), body.URL, body.Login}
					w.Write([]byte(`{"ok":true}`))
				}))
				defer server.Close()
				config := filepath.Join(dir, "control.json")
				if err := os.WriteFile(config, []byte(`{"token":"test-only"}`), 0600); err != nil {
					t.Fatal(err)
				}
				// Preserve the production shell flow; sudo only substitutes the two
				// guest identities and the app. Node performs the real HTTP request.
				sudo := "#!/bin/sh\nshift\nuser=$1\nshift\nif [ \"$user\" = cage ]; then exit \"$CALLBACK_EXIT\"; fi\nif [ \"$TEST_IDENTITY\" = cage-browser ]; then echo 'sudo denied' >&2; exit 1; fi\nshift\nexec \"$TEST_NODE\" \"$@\"\n"
				if err := os.WriteFile(filepath.Join(dir, "sudo"), []byte(sudo), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "id"), []byte("#!/bin/sh\nprintf '%s\\n' \"$TEST_IDENTITY\"\n"), 0755); err != nil {
					t.Fatal(err)
				}
				script := strings.ReplaceAll(guestOpen, "/etc/workbench/browser-control.json", config)
				script = strings.ReplaceAll(script, "http://127.0.0.1:18500", server.URL)
				script = strings.ReplaceAll(script, "/usr/bin/node", "\"$TEST_NODE\"")
				code := "0"
				if tc.fail {
					code = "1"
				}
				args := []string{"-c", script, "open"}
				login := tc.login
				if tc.parameter {
					args = append(args, "--login-id", tc.login)
					login = ""
				}
				args = append(args, tc.url)
				cmd := exec.Command("sh", args...)
				cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "TEST_NODE="+node, "TEST_IDENTITY="+identity, "CALLBACK_EXIT="+code, "LOGIN_ID="+login)
				out, err := cmd.CombinedOutput()
				if tc.fail {
					if err == nil {
						t.Fatal("failed handoff reported success")
					}
					select {
					case r := <-requests:
						t.Fatalf("failed handoff emitted focus: %+v", r)
					default:
					}
					return
				}
				if err != nil {
					t.Fatalf("%v: %s", err, out)
				}
				select {
				case r := <-requests:
					wantURL := ""
					if tc.path == "/new" || tc.path == "/login-open" {
						wantURL = tc.url
					}
					if r.Path != tc.path || r.Auth != "Bearer test-only" || r.URL != wantURL || r.Login != tc.login {
						t.Fatalf("unexpected request: %+v", r)
					}
				default:
					t.Fatal("handoff notification missing")
				}
			})
		}
	}
}

func TestAbsoluteDesktopOpenerUsesInstanceHandlers(t *testing.T) {
	skipGuestScriptOnWindows(t)
	dir := t.TempDir()
	id := strings.Repeat("a", 24)
	home := "/home/test/.local/share/desktop-profiles/" + id + "/home"
	runtime := "desktop-" + id
	if err := os.Mkdir(filepath.Join(dir, runtime), 0700); err != nil {
		t.Fatal(err)
	}
	gio := filepath.Join(dir, "gio")
	if err := os.WriteFile(gio, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\"\n"), 0755); err != nil {
		t.Fatal(err)
	}
	script := strings.NewReplacer("/run/desktop-", "./desktop-", "/usr/bin/gio", "./gio").Replace(guestOpen)
	for _, url := range []string{"https://example.com/login", "claude://callback?state=a&code=b"} {
		for _, source := range []string{runtime, "."} {
			cmd := exec.Command("sh", "-c", script, "open", url)
			cmd.Dir = dir
			cmd.Env = []string{"HOME=" + home, "XDG_RUNTIME_DIR=" + source, "PATH=."}
			out, err := cmd.CombinedOutput()
			if source == runtime {
				if err != nil || string(out) != "open\n"+url+"\n" {
					t.Fatalf("instance handoff: %q %v", out, err)
				}
			} else if err == nil || len(out) != 0 {
				t.Fatalf("mismatched instance dispatched: %q %v", out, err)
			}
		}
	}
}

func TestTailnetBrowserOpenPassesOnlyReturnSignal(t *testing.T) {
	skipGuestScriptOnWindows(t)
	bin := t.TempDir()
	helper := filepath.Join(bin, "return-helper")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\""), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "sudo"), []byte("#!/bin/sh\nshift 4\nexec \"$@\""), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "id"), []byte("#!/bin/sh\nprintf '%s' \"$TEST_IDENTITY\""), 0755); err != nil {
		t.Fatal(err)
	}
	script := strings.ReplaceAll(guestOpen, "/usr/local/bin/tailnet", helper)
	for _, identity := range []string{"cage", "cage-browser"} {
		cmd := exec.Command("sh", "-c", script, "open", "tailscale://return?code=private-fixture")
		cmd.Env = append(os.Environ(), "PATH="+bin+":/usr/bin:/bin", "TEST_IDENTITY="+identity)
		if out, err := cmd.CombinedOutput(); err != nil || string(out) != "--browser-return\n" {
			t.Fatalf("unexpected handoff for %s: %q %v", identity, out, err)
		}
	}
}

func TestClaudeDesktopInstallerRejectsUntrustedKey(t *testing.T) {
	skipGuestScriptOnWindows(t)
	dir := t.TempDir()
	commands := map[string]string{
		"sudo":      "#!/bin/sh\nif [ \"$1\" = env ]; then exec \"$@\"; fi\necho blocked-privileged-operation >&2; exit 97\n",
		"apt-get":   "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$HOME/apt-requests\"\n",
		"systemctl": "#!/bin/sh\nexit 3\n",
		"flock":     "#!/bin/sh\nexit 0\n",
		"dpkg":      "#!/bin/sh\necho arm64\n",
		"curl":      "#!/bin/sh\nexit 0\n",
		"gpg":       "#!/bin/sh\necho 'fpr:::::::::UNTRUSTEDKEY:'\n",
	}
	for name, body := range commands {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0755); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("bash", "-s")
	cmd.Stdin = strings.NewReader(ClaudeDesktopInstallScript())
	cmd.Env = append(os.Environ(), "HOME="+dir, "PATH="+dir+":"+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "signing key did not match") {
		t.Fatalf("untrusted key was not rejected: %v %s", err, out)
	}
	requests, _ := os.ReadFile(filepath.Join(dir, "apt-requests"))
	if strings.Contains(string(requests), "claude-desktop") {
		t.Fatal("desktop package requested before source authentication")
	}
}

func TestClaudeDesktopScriptsParse(t *testing.T) {
	skipGuestScriptOnWindows(t)
	for name, script := range map[string]string{"install": ClaudeDesktopInstallScript(), "provision": ClaudeDesktopProvisionScript(), "session": claudeDesktopSession, "finish": desktopFinish, "start": claudeDesktopStart, "open": claudeDesktopOpen, "browser-open": guestOpen} {
		t.Run(name, func(t *testing.T) {
			cmd := exec.Command("bash", "-n")
			cmd.Stdin = strings.NewReader(script)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
		})
	}
}

func TestDesktopAuthBrowserHardeningAndNoIncognito(t *testing.T) {
	skipGuestScriptOnWindows(t)
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 unavailable")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	home := filepath.Join(dir, "home")
	runtimeDir := filepath.Join(dir, "runtime")
	for _, p := range []string{bin, home, runtimeDir} {
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	scriptPath := filepath.Join(dir, "desktop-auth-browser.py")
	if err := os.WriteFile(scriptPath, []byte(desktopAuthBrowser), 0o700); err != nil {
		t.Fatal(err)
	}
	capture := filepath.Join(dir, "capture.json")
	fakeChromium := "#!" + py + "\nimport json, os, pathlib, sys\n" +
		"profile = ''\n" +
		"for arg in sys.argv[1:]:\n" +
		"    if arg.startswith('--user-data-dir='):\n" +
		"        profile = arg.split('=', 1)[1]\n" +
		"prefs = {}\n" +
		"p = pathlib.Path(profile) / 'Default' / 'Preferences'\n" +
		"if p.is_file():\n" +
		"    prefs = json.loads(p.read_text(encoding='utf-8'))\n" +
		"cage_keys = sorted(k for k in os.environ if k.upper().startswith('CAGE_'))\n" +
		"pathlib.Path(os.environ['TEST_CAPTURE']).write_text(json.dumps({'args': sys.argv[1:], 'prefs': prefs, 'cage_keys': cage_keys, 'tz': os.environ.get('TZ', '')}), encoding='utf-8')\n"
	if err := os.WriteFile(filepath.Join(bin, "chromium"), []byte(fakeChromium), 0o755); err != nil {
		t.Fatal(err)
	}

	runCase := func(targetURL string) (args []string, prefs map[string]any, cageKeys []string, tz string) {
		t.Helper()
		_ = os.Remove(capture)
		cmd := exec.Command(py, "-I", scriptPath, targetURL)
		cmd.Env = []string{
			"PATH=" + bin + ":/usr/bin:/bin",
			"HOME=" + home,
			"XDG_RUNTIME_DIR=" + runtimeDir,
			"LANG=en_US.UTF-8",
			"TZ=Asia/Tokyo",
			"CAGE_LANGUAGE=en-US",
			"CAGE_INTERNAL_MARKER=leak",
			"TEST_CAPTURE=" + capture,
		}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("desktop-auth-browser.py failed: %v\n%s", err, out)
		}
		raw, err := os.ReadFile(capture)
		if err != nil {
			t.Fatalf("capture missing: %v", err)
		}
		var got struct {
			Args     []string       `json:"args"`
			Prefs    map[string]any `json:"prefs"`
			CageKeys []string       `json:"cage_keys"`
			TZ       string         `json:"tz"`
		}
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		return got.Args, got.Prefs, got.CageKeys, got.TZ
	}

	// The default locale needs no pre-created Preferences file or language switch.
	languagePath := filepath.Join(runtimeDir, "browser-language")
	if err := os.WriteFile(languagePath, []byte("en-US\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fresh, initial, _, _ := runCase("https://claude.ai/login")
	if len(initial) != 0 || strings.Contains(strings.Join(fresh, " "), "--lang=") {
		t.Fatalf("default Chromium locale was overridden: %v %v", fresh, initial)
	}
	if err := os.WriteFile(languagePath, []byte("ja-JP\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Keep the same persistent profile and network restrictions on both paths.
	// The account browser is interactive and needs no Blink overrides.
	args, prefs, cageKeys, tz := runCase("https://claude.ai/oauth/authorize?state=test")
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"--disable-quic",
		"--force-webrtc-ip-handling-policy=disable_non_proxied_udp",
		"--lang=ja-JP",
		"--user-data-dir=" + filepath.Join(home, ".config/chromium"),
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("sign-in args missing %q: %v", want, args)
		}
	}
	if strings.Contains(joined, "--accept-lang") {
		t.Fatalf("sign-in args override the language list from the profile: %v", args)
	}
	if strings.Contains(joined, "--incognito") {
		t.Fatalf("sign-in args must not enable --incognito: %v", args)
	}
	if strings.Contains(joined, "--disable-blink-features") {
		t.Fatalf("sign-in browser changed native Blink behavior: %v", args)
	}
	if len(cageKeys) != 0 {
		t.Fatalf("CAGE_* env leaked into chromium: %v", cageKeys)
	}
	if tz != "Asia/Tokyo" {
		t.Fatalf("TZ not preserved: %q", tz)
	}
	intl, _ := prefs["intl"].(map[string]any)
	if intl["accept_languages"] != "ja-JP,ja" || intl["selected_languages"] != "ja-JP,ja" {
		t.Fatalf("unexpected Preferences intl: %+v", prefs)
	}
	// Sign-in must not create any disposable profile.
	matches, _ := filepath.Glob(filepath.Join(runtimeDir, "login-*"))
	if len(matches) != 0 {
		t.Fatalf("temporary sign-in profile was not cleaned up: %v", matches)
	}

	// Opening another tab must not discard extra languages from Chromium.
	profile := filepath.Join(home, ".config/chromium/Default/Preferences")
	if err := os.WriteFile(profile, []byte(`{"intl":{"accept_languages":"ja-JP,ja,en-US,en","selected_languages":"ja-JP,ja,en-US,en"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	regArgs, regPrefs, regCageKeys, _ := runCase("https://example.org/docs")
	if len(regArgs) == 0 || !slices.Equal(regArgs[:len(regArgs)-1], args[:len(args)-1]) {
		t.Fatalf("regular and login browser options differ: %v vs %v", regArgs, args)
	}
	regIntl, _ := regPrefs["intl"].(map[string]any)
	if regIntl["accept_languages"] != "ja-JP,ja,en-US,en" || regIntl["selected_languages"] != "ja-JP,ja,en-US,en" {
		t.Fatalf("browser lost additional languages: %v", regIntl)
	}
	if len(regCageKeys) != 0 {
		t.Fatalf("CAGE_* env leaked into regular chromium: %v", regCageKeys)
	}
}

func TestClaudeDesktopInstallerReportsKeptPartialDownload(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the installer Bash script runs in the Linux guest, not the Windows host")
	}
	dir := t.TempDir()
	archives := filepath.Join(dir, "archives")
	if err := os.MkdirAll(filepath.Join(archives, "partial"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, size := range map[string]int{"claude-desktop_1.0_arm64.deb": 3000, "libfoo_1_arm64.deb": 234, "lock": 99} {
		if err := os.WriteFile(filepath.Join(archives, "partial", name), make([]byte, size), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	commands := map[string]string{
		"sudo": "#!/bin/sh\ncase \"$1\" in env|find) exec \"$@\";; esac\necho blocked-privileged-operation >&2; exit 97\n",
		"apt-get": `#!/bin/sh
printf '%s\n' "$*" >> "$HOME/apt-requests"
case " $* " in
  *" $FAIL_ACTION "*) echo 'E: Connection timed out' >&2; exit 100 ;;
esac
`,
		"apt-config": "#!/bin/sh\nprintf \"archives='%s/'\\n\" \"$CAGE_TEST_ARCHIVES\"\n",
		"systemctl":  "#!/bin/sh\nexit 3\n",
		"flock":      "#!/bin/sh\nexit 0\n",
		"dpkg":       "#!/bin/sh\necho arm64\n",
	}
	for name, body := range commands {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, action := range []string{"update", "install"} {
		t.Run(action, func(t *testing.T) {
			cmd := exec.Command("bash", "-s")
			cmd.Stdin = strings.NewReader(ClaudeDesktopInstallScript())
			cmd.Env = append(os.Environ(), "HOME="+dir, "PATH="+dir+":"+os.Getenv("PATH"), "CAGE_TEST_ARCHIVES="+archives, "FAIL_ACTION="+action)
			out, err := cmd.CombinedOutput()
			marker := "APT_FAILED exit=100 command=apt-get " + action
			if err == nil || !strings.Contains(string(out), marker) {
				t.Fatalf("failure marker missing: %v\n%s", err, out)
			}
			if action == "install" && !strings.Contains(string(out), "APT_PARTIAL bytes=3234\n"+marker) ||
				action == "update" && strings.Contains(string(out), "APT_PARTIAL") {
				t.Fatalf("unexpected partial package evidence for %s:\n%s", action, out)
			}
		})
	}
	requests, err := os.ReadFile(filepath.Join(dir, "apt-requests"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(requests)), "\n") {
		install := strings.Contains(line, " install ")
		for _, option := range []string{"Acquire::Retries=3", "Acquire::http::Timeout=30", "Acquire::https::Timeout=30"} {
			if strings.Contains(line, option) != install {
				t.Fatalf("wrong retry policy: %s", line)
			}
		}
	}
}

func TestGuestOpenRoutesClaudeDesktopUpdateLink(t *testing.T) {
	skipGuestScriptOnWindows(t)
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node unavailable")
	}
	for _, tc := range []struct {
		name       string
		runtimeDir string
		url        string
		updateCode int
		wantPaths  []string
		wantNewURL string
	}{
		{"default-desktop-en-update", "/run/desktop-session", "https://code.claude.com/docs/en/desktop-linux#update", http.StatusOK, []string{"/desktop-update"}, ""},
		{"active-desktop-runtime-alias", "legacy-runtime", "https://code.claude.com/docs/en/desktop-linux#update", http.StatusOK, []string{"/desktop-update"}, ""},
		{"default-desktop-zh-update", "/run/desktop-session", "https://code.claude.com/docs/zh-CN/desktop-linux/#update", http.StatusOK, []string{"/desktop-update"}, ""},
		{"default-desktop-unlocalized-query", "/run/desktop-session", "https://code.claude.com/docs/desktop-linux?source=app#update", http.StatusOK, []string{"/desktop-update"}, ""},
		{"fallback-when-no-workbench", "/run/desktop-session", "https://code.claude.com/docs/en/desktop-linux#update", http.StatusConflict, []string{"/desktop-update", "/new"}, "https://code.claude.com/docs/en/desktop-linux#update"},
		{"fallback-when-old-agent", "/run/desktop-session", "https://code.claude.com/docs/en/desktop-linux#update", http.StatusNotFound, []string{"/desktop-update", "/new"}, "https://code.claude.com/docs/en/desktop-linux#update"},
		{"non-update-fragment", "/run/desktop-session", "https://code.claude.com/docs/en/desktop-linux#install", http.StatusOK, []string{"/new"}, "https://code.claude.com/docs/en/desktop-linux#install"},
		{"no-fragment", "/run/desktop-session", "https://code.claude.com/docs/en/desktop-linux", http.StatusOK, []string{"/new"}, "https://code.claude.com/docs/en/desktop-linux"},
		{"other-doc-page", "/run/desktop-session", "https://code.claude.com/docs/en/other#update", http.StatusOK, []string{"/new"}, "https://code.claude.com/docs/en/other#update"},
		{"spoofed-userinfo", "/run/desktop-session", "https://code.claude.com@evil.example/docs/en/desktop-linux#update", http.StatusOK, []string{"/new"}, "https://code.claude.com@evil.example/docs/en/desktop-linux#update"},
		{"outside-claude-desktop", "/tmp/shell-session", "https://code.claude.com/docs/en/desktop-linux#update", http.StatusOK, []string{"/new"}, "https://code.claude.com/docs/en/desktop-linux#update"},
		{"direct-desktop-update-flag", "/tmp/shell-session", "--desktop-update", http.StatusOK, []string{"/desktop-update"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			runtimeDir := filepath.Join(dir, "desktop-session")
			if err := os.Mkdir(runtimeDir, 0700); err != nil {
				t.Fatal(err)
			}
			activeRuntime := runtimeDir
			switch tc.runtimeDir {
			case "legacy-runtime":
				activeRuntime = filepath.Join(dir, "legacy-desktop")
				if err := os.Symlink(runtimeDir, activeRuntime); err != nil {
					t.Fatal(err)
				}
			case "/tmp/shell-session":
				activeRuntime = filepath.Join(dir, "shell-session")
			}
			type request struct{ Path, Auth, URL string }
			var got []request
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					URL string `json:"url"`
				}
				_ = json.NewDecoder(r.Body).Decode(&body)
				got = append(got, request{r.URL.Path, r.Header.Get("Authorization"), body.URL})
				if r.URL.Path == "/desktop-update" && tc.updateCode != http.StatusOK {
					w.WriteHeader(tc.updateCode)
					w.Write([]byte(`{"error":"unavailable"}`))
					return
				}
				w.Write([]byte(`{"ok":true}`))
			}))
			defer server.Close()
			config := filepath.Join(dir, "control.json")
			if err := os.WriteFile(config, []byte(`{"token":"test-only"}`), 0600); err != nil {
				t.Fatal(err)
			}
			sudo := "#!/bin/sh\nshift 3\nexec \"$TEST_NODE\" \"$@\"\n"
			if err := os.WriteFile(filepath.Join(dir, "sudo"), []byte(sudo), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "id"), []byte("#!/bin/sh\nprintf 'cage\\n'\n"), 0755); err != nil {
				t.Fatal(err)
			}
			script := strings.ReplaceAll(guestOpen, "/etc/workbench/browser-control.json", config)
			script = strings.ReplaceAll(script, "/run/desktop-session", runtimeDir)
			script = strings.ReplaceAll(script, "http://127.0.0.1:18500", server.URL)
			script = strings.ReplaceAll(script, "/usr/bin/node", "\"$TEST_NODE\"")
			cmd := exec.Command("sh", "-c", script, "open", tc.url)
			cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "HOME="+dir, "TEST_NODE="+node, "XDG_RUNTIME_DIR="+activeRuntime)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			if len(got) != len(tc.wantPaths) {
				t.Fatalf("got requests %+v, want paths %v", got, tc.wantPaths)
			}
			for i, wantPath := range tc.wantPaths {
				if got[i].Path != wantPath || got[i].Auth != "Bearer test-only" {
					t.Fatalf("request[%d]=%+v, want path %s", i, got[i], wantPath)
				}
				if wantPath == "/new" && got[i].URL != tc.wantNewURL {
					t.Fatalf("fallback /new url=%q, want %q", got[i].URL, tc.wantNewURL)
				}
			}
		})
	}
}

func TestGuestOpenClaudeDesktopUpdateIsolatedNamespace(t *testing.T) {
	skipGuestScriptOnWindows(t)
	dir := t.TempDir()
	runtimeDir := filepath.Join(dir, "desktop-session")
	if err := os.MkdirAll(runtimeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runtimeDir, "account-scope"), []byte(strings.Repeat("a", 24)+" node "+strings.Repeat("b", 24)+" "+strings.Repeat("c", 64)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(dir, "sudo.log")
	if err := os.WriteFile(filepath.Join(dir, "sudo"), []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" > \"$TEST_SUDO_LOG\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	script := strings.ReplaceAll(guestOpen, "/run/desktop-session", runtimeDir)
	cmd := exec.Command("sh", "-c", script, "open", "https://code.claude.com/docs/en/desktop-linux#update")
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "XDG_RUNTIME_DIR="+runtimeDir, "TEST_SUDO_LOG="+logPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	logged, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(logged), "nsenter --net=/proc/1/ns/net") || !strings.Contains(string(logged), "/usr/local/bin/xdg-open --desktop-update") {
		t.Fatalf("unexpected isolated-netns update command: %q", string(logged))
	}
}

func TestDesktopAuthBrowserRoutesClaudeDesktopUpdateLink(t *testing.T) {
	skipGuestScriptOnWindows(t)
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 unavailable")
	}
	for _, tc := range []struct {
		name           string
		url            string
		directExit     int
		nsenterExit    int
		wantChromium   bool
		wantOpenerCall bool
		wantSudoCall   bool
	}{
		{"shared-netns-update", "https://code.claude.com/docs/en/desktop-linux#update", 0, 1, false, true, false},
		{"isolated-netns-update", "https://code.claude.com/docs/zh-CN/desktop-linux/#update", 1, 0, false, true, true},
		{"fallback-to-browser-when-signaling-fails", "https://code.claude.com/docs/en/desktop-linux#update", 1, 1, true, true, true},
		{"other-fragment-opens-browser", "https://code.claude.com/docs/en/desktop-linux#install", 0, 0, true, false, false},
		{"other-host-opens-browser", "https://example.org/docs/en/desktop-linux#update", 0, 0, true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			bin := filepath.Join(dir, "bin")
			home := filepath.Join(dir, "home")
			runtimeDir := filepath.Join(dir, "runtime")
			for _, p := range []string{bin, home, runtimeDir} {
				if err := os.MkdirAll(p, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			opener := filepath.Join(dir, "xdg-open")
			openerLog := filepath.Join(dir, "opener.log")
			sudoLog := filepath.Join(dir, "sudo.log")
			chromeLog := filepath.Join(dir, "chromium.log")
			if err := os.WriteFile(opener, []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$TEST_OPENER_LOG\"\nexit \"$TEST_DIRECT_EXIT\"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(bin, "sudo"), []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$TEST_SUDO_LOG\"\nexit \"$TEST_NSENTER_EXIT\"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(bin, "chromium"), []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$TEST_CHROME_LOG\"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			scriptPath := filepath.Join(dir, "desktop-auth-browser.py")
			patched := strings.ReplaceAll(desktopAuthBrowser, `DESKTOP_UPDATE_OPENER = "/usr/local/bin/xdg-open"`, `DESKTOP_UPDATE_OPENER = "`+opener+`"`)
			if err := os.WriteFile(scriptPath, []byte(patched), 0o700); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(py, "-I", scriptPath, tc.url)
			cmd.Env = []string{
				"PATH=" + bin + ":/usr/bin:/bin",
				"HOME=" + home,
				"XDG_RUNTIME_DIR=" + runtimeDir,
				"TEST_OPENER_LOG=" + openerLog,
				"TEST_SUDO_LOG=" + sudoLog,
				"TEST_CHROME_LOG=" + chromeLog,
				"TEST_DIRECT_EXIT=" + string(rune('0'+tc.directExit)),
				"TEST_NSENTER_EXIT=" + string(rune('0'+tc.nsenterExit)),
			}
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("desktop-auth-browser.py failed: %v\n%s", err, out)
			}
			openerOut, _ := os.ReadFile(openerLog)
			sudoOut, _ := os.ReadFile(sudoLog)
			chromeOut, _ := os.ReadFile(chromeLog)
			if (len(openerOut) > 0) != tc.wantOpenerCall {
				t.Fatalf("opener called=%v (%q), want %v", len(openerOut) > 0, openerOut, tc.wantOpenerCall)
			}
			if tc.wantOpenerCall && strings.TrimSpace(string(openerOut)) != "--desktop-update" {
				t.Fatalf("unexpected opener args: %q", openerOut)
			}
			if (len(sudoOut) > 0) != tc.wantSudoCall {
				t.Fatalf("sudo called=%v (%q), want %v", len(sudoOut) > 0, sudoOut, tc.wantSudoCall)
			}
			if tc.wantSudoCall && (!strings.Contains(string(sudoOut), "nsenter --net=/proc/1/ns/net") || !strings.Contains(string(sudoOut), "--desktop-update")) {
				t.Fatalf("unexpected sudo args: %q", sudoOut)
			}
			if (len(chromeOut) > 0) != tc.wantChromium {
				t.Fatalf("chromium launched=%v (%q), want %v", len(chromeOut) > 0, chromeOut, tc.wantChromium)
			}
		})
	}
}

func TestClaudeDesktopInstallerGuardsRunningAccountDesktop(t *testing.T) {
	skipGuestScriptOnWindows(t)
	id := strings.Repeat("a", 24)
	for _, tc := range []struct {
		name        string
		browserOnly bool
		wantBlocked bool
	}{
		{"running-account-desktop-blocked", false, true},
		{"browser-only-account-allowed", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			runRoot := filepath.Join(dir, "run")
			desktopDir := filepath.Join(runRoot, "desktop-"+id)
			if err := os.MkdirAll(desktopDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if tc.browserOnly {
				if err := os.WriteFile(filepath.Join(desktopDir, "browser-only"), []byte(""), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			commands := map[string]string{
				"flock":     "#!/bin/sh\nexit 0\n",
				"systemctl": "#!/bin/sh\nif [ \"$3\" = desktop-" + id + ".service ]; then exit 0; fi\nexit 3\n",
				"dpkg":      "#!/bin/sh\necho unsupported-arch\n",
			}
			for name, body := range commands {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			script := strings.ReplaceAll(claudeDesktopInstall, "/run/", runRoot+"/")
			cmd := exec.Command("bash", "-s")
			cmd.Stdin = strings.NewReader(script)
			cmd.Env = append(os.Environ(), "HOME="+dir, "PATH="+dir+":"+os.Getenv("PATH"))
			out, err := cmd.CombinedOutput()
			if err == nil {
				t.Fatalf("expected non-zero exit, got success: %s", out)
			}
			blocked := strings.Contains(string(out), "请先保存工作并关闭 Claude Desktop")
			if blocked != tc.wantBlocked {
				t.Fatalf("blocked=%v, want %v; output: %s", blocked, tc.wantBlocked, out)
			}
		})
	}
}
