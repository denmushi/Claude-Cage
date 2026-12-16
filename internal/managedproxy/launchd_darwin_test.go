package managedproxy

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestLaunchdProxyBundleAttribution(t *testing.T) {
	profile := t.TempDir()
	contents := filepath.Join(profile, "Test & Proxy.app", "Contents")
	if err := os.MkdirAll(filepath.Join(contents, "Resources"), 0700); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(contents, "Resources", "cage")
	info := filepath.Join(contents, "Info.plist")
	check := func(binary, want string) {
		t.Helper()
		job := launchdServicePlist(profile, binary, filepath.Join(profile, "config.json"))
		if want == "" && strings.Contains(job, "AssociatedBundleIdentifiers") {
			t.Fatalf("unexpected bundle association for %s", binary)
		}
		keys := map[string]string{"ProgramArguments.0": binary}
		if want != "" {
			keys["AssociatedBundleIdentifiers.0"] = want
		}
		for key, expected := range keys {
			cmd := exec.Command("/usr/bin/plutil", "-extract", key, "raw", "-expect", "string", "-")
			cmd.Stdin = strings.NewReader(job)
			out, err := cmd.CombinedOutput()
			if err != nil || strings.TrimSpace(string(out)) != expected {
				t.Fatalf("%s: got %q (%v), want %q", key, out, err, expected)
			}
		}
	}
	check(exe, "")
	for _, id := range []string{"org.example.cage", "org.example.cage.intel-macos-test"} {
		data := `<plist version="1.0"><dict><key>CFBundleIdentifier</key><string>` + id + `</string></dict></plist>`
		if err := os.WriteFile(info, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		check(exe, id)
		check(filepath.Join(contents, "Tools", "cage"), "")
	}
	for _, data := range []string{"broken", `<plist version="1.0"><dict><key>CFBundleIdentifier</key><integer>1</integer></dict></plist>`} {
		if err := os.WriteFile(info, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		check(exe, "")
	}
}
