package cage

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Issue #1449: the guest must actually generate the configured locale, and
// setup must fail with a precise reason when it cannot, instead of writing
// LANG/LC_ALL for a locale that does not exist.
func TestGuestEnvGeneratesConfiguredLocaleOrFails(t *testing.T) {
	skipGuestScriptOnWindows(t)
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash unavailable")
	}
	start := strings.Index(guestEnv, "cage_locale_available() {")
	end := strings.Index(guestEnv, "sudo install -d -m 0755 /etc/workbench")
	timezone := strings.Index(guestEnv, "sudo ln -sf ")
	if timezone < 0 || timezone >= start {
		t.Fatal("guest timezone setup must precede locale validation")
	}
	if start < 0 || end < start {
		t.Fatal("locale generation block not found in guest-env.sh")
	}
	for _, tc := range []struct {
		name, listed string
		generates    bool
		wantOK       bool
		wantGen      bool
		libcRejects  bool
	}{
		{"already generated", "C\nC.utf8\nPOSIX\nen_US.utf8\n", true, true, false, false},
		{"generated on demand", "C\nC.utf8\nPOSIX\n", true, true, true, false},
		// A different territory and a case-folded name are not the locale.
		{"only similar names", "C.utf8\nen_GB.utf8\nen_us.utf8\n", true, true, true, false},
		{"locale-gen produced nothing", "C\nC.utf8\nPOSIX\n", false, false, true, false},
		{"generated but libc cannot load it", "C\nC.utf8\nPOSIX\nen_US.utf8\n", true, false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			bin := filepath.Join(dir, "bin")
			list := filepath.Join(dir, "locales")
			gen := filepath.Join(dir, "locale.gen")
			marker := filepath.Join(dir, "generated")
			if err := os.MkdirAll(bin, 0o755); err != nil {
				t.Fatal(err)
			}
			write := func(name, body string) {
				if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			write("sudo", `
case "$1" in
  tee)
    [ "$#" -eq 3 ] && [ "$2" = -a ] && [ "$3" = "$CAGE_TEST_LOCALE_GEN" ] && exec "$@"
    ;;
  env)
    [ "$#" -eq 3 ] && [ "$2" = LC_ALL=C ] && [ "$3" = locale-gen ] && exec "$@"
    ;;
esac
exit 99
`)
			loadLocale := `[ "$LC_ALL" = C ] && [ "$4" = en_US.UTF-8 ]` + "\n"
			if tc.libcRejects {
				loadLocale = "exit 1\n"
			}
			write("python3", loadLocale)
			write("locale", `[ "$1" = -a ] && cat "$LOCALE_LIST"`+"\n")
			generated := ""
			if tc.generates {
				generated = `echo en_US.utf8 >> "$LOCALE_LIST"` + "\n"
			}
			write("locale-gen", `touch "$GEN_MARKER"`+"\n"+generated)
			if err := os.WriteFile(list, []byte(tc.listed), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(gen, []byte("# en_US.UTF-8 UTF-8\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			script := "set -euo pipefail\nCAGE_LOCALE=en_US.UTF-8\n" + strings.ReplaceAll(guestEnv[start:end], "/etc/locale.gen", "\"$CAGE_TEST_LOCALE_GEN\"") + "echo locale-ok\n"
			cmd := exec.Command("bash", "-c", script)
			cmd.Env = append(os.Environ(), "CAGE_TEST_LOCALE_GEN="+gen, "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "LOCALE_LIST="+list, "GEN_MARKER="+marker)
			output, err := cmd.CombinedOutput()
			if ok := err == nil && strings.Contains(string(output), "locale-ok"); ok != tc.wantOK {
				t.Fatalf("ok=%t want %t: %v %s", ok, tc.wantOK, err, output)
			}
			if !tc.wantOK && (!strings.Contains(string(output), "en_US.UTF-8 unavailable after locale-gen") || !strings.Contains(string(output), "en_US.utf8")) {
				t.Fatalf("failure does not name the missing locale: %s", output)
			}
			if _, err := os.Stat(marker); (err == nil) != tc.wantGen {
				t.Fatalf("locale-gen ran=%t want %t", err == nil, tc.wantGen)
			}
			if tc.wantGen {
				data, _ := os.ReadFile(gen)
				if strings.Count(string(data), "\nen_US.UTF-8 UTF-8\n") != 1 {
					t.Fatalf("locale.gen not enabled exactly once: %q", data)
				}
			}
		})
	}
}
