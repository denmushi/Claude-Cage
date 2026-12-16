package cage

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestGuestSetupInstallsDisplayGovernorInEmptyPrefix(t *testing.T) {
	skipGuestScriptOnWindows(t)
	const dir = "/usr/local/libexec"
	const mkdir = "sudo install -d -m 0755 " + dir + "\n"
	const write = "sudo tee " + dir + "/display-governor >/dev/null <<'CAGE_DISPLAY_GOVERNOR'\n"
	const chmod = "sudo chmod 0755 " + dir + "/display-governor\n"
	setup := DefaultConfig().SetupScript()
	before, rest, found := strings.Cut(setup, write)
	if !found {
		t.Fatal("the first install script does not write the display governor")
	}
	body, _, found := strings.Cut(rest, chmod)
	if !found {
		t.Fatal("the first install script does not set the display governor permissions")
	}
	// Run the display governor installation from SetupScript with an empty prefix.
	commands := "sudo() { \"$@\"; }\n"
	if strings.Contains(before, mkdir) {
		commands += strings.ReplaceAll(mkdir, dir, `"$TEST_LIBEXEC"`)
	}
	commands += strings.ReplaceAll(write, dir+"/display-governor", `"$TEST_LIBEXEC/display-governor"`)
	commands += body + strings.ReplaceAll(chmod, dir+"/display-governor", `"$TEST_LIBEXEC/display-governor"`)
	libexec := filepath.Join(t.TempDir(), "libexec")
	cmd := exec.Command("bash", "-e", "-c", commands)
	cmd.Env = append(os.Environ(), "TEST_LIBEXEC="+libexec)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("install display governor: %v\n%s", err, out)
	}
	path := filepath.Join(libexec, "display-governor")
	if data, err := os.ReadFile(path); err != nil || string(data) != displayGovernor+"\n" {
		t.Fatal("the display governor was not installed byte for byte", err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0755 {
		t.Fatal("the display governor was not executable", err)
	}
}

func TestGuestStartMissingToolRecovery(t *testing.T) {
	skipGuestScriptOnWindows(t)
	for _, tool := range []string{"chromium", "Xtigervnc", "openbox"} {
		t.Run(tool, func(t *testing.T) {
			chromium := filepath.Join(t.TempDir(), "chromium")
			if tool != "chromium" {
				if err := os.WriteFile(chromium, []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
					t.Fatal(err)
				}
			}
			// Simulate installed commands without running guest services on the host.
			script := `command() {
  if [[ "$1" == -v ]]; then [[ "$2" != "$MISSING_TOOL" ]]; else builtin command "$@"; fi
}
sudo() { echo 'unexpected privileged action' >&2; exit 91; }
` + strings.ReplaceAll(guestStart, "/usr/bin/chromium", filepath.ToSlash(chromium))
			cmd := exec.Command("bash", "-c", script)
			cmd.Env = append(os.Environ(), "MISSING_TOOL="+tool)
			out, err := cmd.CombinedOutput()
			if err == nil || !strings.Contains(string(out), "Missing "+tool) {
				t.Fatalf("missing tool did not stop startup: %v %s", err, out)
			}
			for _, want := range []string{"older base", "cage start --reset", "disk", "lost"} {
				if !strings.Contains(string(out), want) {
					t.Errorf("recovery lacks %q: %s", want, out)
				}
			}
			if tool == "chromium" && !strings.Contains(string(out), "cage update-tools") {
				t.Errorf("missing tool has no in-place recovery: %s", out)
			}
		})
	}
}
