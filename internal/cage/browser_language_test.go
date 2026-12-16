package cage

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestBrowserLanguagePackageMigration(t *testing.T) {
	skipGuestScriptOnWindows(t)
	start := strings.Index(guestStart, "if ! dpkg-query")
	if start < 0 {
		t.Fatal("existing guests have no language package migration")
	}
	end := strings.Index(guestStart[start:], "\nfi\n")
	if end < 0 {
		t.Fatal("unterminated migration")
	}
	script := "set -euo pipefail\n" + guestTools + "\n" + guestStart[start:start+end+4] + "\nprintf continued\n"
	script = strings.ReplaceAll(script, "/var/lib/apt/lists", `"$FIXTURE/lists"`)
	for _, mode := range []string{"installed", "missing", "update-failure", "install-failure"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			lists := filepath.Join(dir, "lists")
			if err := os.Mkdir(lists, 0700); err != nil {
				t.Fatal(err)
			}
			for name, contents := range map[string]string{
				"security_Packages.lz4": "",
				"archive_Packages":      "package index",
				"lock":                  "",
			} {
				if err := os.WriteFile(filepath.Join(lists, name), []byte(contents), 0600); err != nil {
					t.Fatal(err)
				}
			}
			commands := map[string]string{
				"dpkg-query": "#!/bin/sh\nif [ \"$MODE\" = installed ] || [ -f \"$FIXTURE/installed\" ]; then printf 'install ok installed'; else exit 1; fi\n",
				"sudo":       "#!/bin/sh\nexec \"$@\"\n",
				"apt-get": `#!/bin/sh
set -eu
[ "$DEBIAN_FRONTEND" = noninteractive ]
[ "$APT_CONFIG" = "$FIXTURE/apt.conf" ]
printf '%s\n' "$*" >> "$FIXTURE/requests"
[ "$1" = -o ]
case "$2" in DPkg::Lock::Timeout=*) ;; *) exit 92;; esac
shift 2
case "$1" in
 -o)
  [ "$#" = 5 ]
  case "$2" in
   APT::Update::Pre-Invoke::=*) sh -ec "${2#*=}";;
   *) exit 92;;
  esac
  [ ! -e "$FIXTURE/lists/security_Packages.lz4" ]
  [ -s "$FIXTURE/lists/archive_Packages" ]
  [ -f "$FIXTURE/lists/lock" ]
  [ "$3" = -o ]
  [ "$4" = 'APT::Update::Error-Mode=any' ]
  [ "$5" = update ]
  [ "$MODE" != update-failure ];;
 install)
  [ "$MODE" != install-failure ] || exit 100
  [ "$*" = 'install -y --no-install-recommends --no-remove chromium-l10n' ]
  touch "$FIXTURE/installed";;
 *) exit 91;;
esac
`,
			}
			for name, body := range commands {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0755); err != nil {
					t.Fatal(err)
				}
			}
			run := func() ([]byte, error) {
				cmd := exec.Command("bash", "-c", script)
				cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "FIXTURE="+dir, "MODE="+mode, "CAGE_APT_CONFIG="+filepath.Join(dir, "apt.conf"))
				return cmd.CombinedOutput()
			}
			out, err := run()
			failed := strings.HasSuffix(mode, "failure")
			if (err != nil) != failed || strings.Contains(string(out), "continued") == failed {
				t.Fatalf("migration %s: %v %s", mode, err, out)
			}
			requests, _ := os.ReadFile(filepath.Join(dir, "requests"))
			if mode == "installed" && len(requests) != 0 {
				t.Fatal("installed language package triggered network access")
			}
			if mode == "update-failure" && strings.Contains(string(requests), "install") {
				t.Fatal("installation continued after failed package index update")
			}
			if mode == "missing" {
				if out, err := run(); err != nil {
					t.Fatalf("second startup: %v %s", err, out)
				}
				again, _ := os.ReadFile(filepath.Join(dir, "requests"))
				if string(again) != string(requests) {
					t.Fatal("second startup reinstalled language package")
				}
			}
		})
	}
}

func TestBrowserLanguagePreferencesReplaceStaleSelection(t *testing.T) {
	skipGuestScriptOnWindows(t)
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("guest Python interpreter unavailable")
	}
	start := strings.Index(guestStart, "import json, os\nfrom pathlib import Path\np = Path.home()")
	if start < 0 {
		t.Fatal("browser preference writer not found")
	}
	end := strings.Index(guestStart[start:], "\nPYCODE")
	script := strings.Replace(guestStart[start:start+end], "Path.home()", `Path(os.environ["FIXTURE"])`, 1)
	dir := t.TempDir()
	profile := filepath.Join(dir, "profile", "Default")
	if err := os.MkdirAll(profile, 0700); err != nil {
		t.Fatal(err)
	}
	prefs := filepath.Join(profile, "Preferences")
	if err := os.WriteFile(prefs, []byte(`{"intl":{"accept_languages":"en-US","selected_languages":"en-US"},"unrelated":{"keep":true}}`), 0600); err != nil {
		t.Fatal(err)
	}
	// claude.ai refused sign-in from a browser that offered a regional tag
	// without its base language (Issue #1559).
	for _, languages := range []string{"zh-TW,zh", "fr-FR,fr", "en-US,en", "ja"} {
		language, _, _ := strings.Cut(languages, ",")
		cmd := exec.Command("python3", "-c", script)
		cmd.Env = append(os.Environ(), "FIXTURE="+dir, "BROWSER_LANG="+language)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
		data, err := os.ReadFile(prefs)
		if err != nil {
			t.Fatal(err)
		}
		var settings struct {
			Intl      map[string]string `json:"intl"`
			Unrelated map[string]bool   `json:"unrelated"`
		}
		if err := json.Unmarshal(data, &settings); err != nil {
			t.Fatal(err)
		}
		if settings.Intl["accept_languages"] != languages || settings.Intl["selected_languages"] != languages || !settings.Unrelated["keep"] {
			t.Fatalf("preference update lost language or unrelated settings: %s", data)
		}
	}
}
