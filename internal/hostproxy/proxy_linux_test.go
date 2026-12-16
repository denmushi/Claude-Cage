package hostproxy

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

func TestGnomeProxyManualAndPACFailure(t *testing.T) {
	req, _ := http.NewRequest("GET", "https://cloud.debian.org/image", nil)
	u, err := gnomeProxy(req, "org.gnome.system.proxy mode 'manual'\norg.gnome.system.proxy.https host '127.0.0.1'\norg.gnome.system.proxy.https port 7890\norg.gnome.system.proxy ignore-hosts ['localhost', '127.0.0.1']")
	if err != nil || u == nil || u.String() != "http://127.0.0.1:7890" {
		t.Fatalf("proxy=%v err=%v", u, err)
	}
	if _, err := gnomeProxy(req, "org.gnome.system.proxy mode 'auto'"); err == nil {
		t.Fatal("unsupported PAC became direct")
	}
}

func TestGSettingsMissingSchemaAndReadFailures(t *testing.T) {
	req, _ := http.NewRequest("GET", "https://cloud.debian.org/image", nil)
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("LC_ALL", "de_DE.UTF-8")
	for _, tc := range []struct {
		name, stdout, stderr string
		status               int
		direct               bool
	}{
		{"empty database", "", "No schemas installed", 1, true},
		{"missing desktop proxy", "", "No such schema “org.gnome.system.proxy”", 1, true},
		{"older GLib", "", "No such schema 'org.gnome.system.proxy'", 1, true},
		{"unrelated schema", "", "No such schema 'org.gnome.system.proxy.http'", 1, false},
		{"read error", "", "D-Bus failure", 1, false},
		{"mixed errors", "", "No schemas installed\nD-Bus failure", 1, false},
		{"partial read", "org.gnome.system.proxy mode 'manual'", "No schemas installed", 1, false},
		{"abnormal exit", "", "No schemas installed", 2, false},
		{"PAC", "org.gnome.system.proxy mode 'auto'", "", 0, false},
		{"malformed output", "no settings", "", 0, false},
		{"disabled", "org.gnome.system.proxy mode 'none'", "", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			script := fmt.Sprintf("#!/bin/sh\n[ \"$LC_ALL\" = C ] || exit 9\nprintf '%%s' \"%s\"\nprintf '%%s\\n' \"%s\" >&2\nexit %d\n", tc.stdout, tc.stderr, tc.status)
			if err := os.WriteFile(filepath.Join(dir, "gsettings"), []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			proxy, err := systemProxy(req)
			if proxy != nil || (err == nil) != tc.direct {
				t.Fatalf("proxy=%v, err=%v, want direct=%v", proxy, err, tc.direct)
			}
		})
	}
}
