package cage

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Run the managed-policy step of the guest script against a temporary policy
// directory and read back what Chromium would merge from it.
func TestBrowserManagedPoliciesHideUnsupportedFlagBar(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("the guest script step needs a POSIX shell, which this host lacks")
	}
	_, step, ok := strings.Cut(guestServices, "cage_browser_policy_dir=/etc/chromium/policies/managed\n")
	if !ok {
		t.Fatal("missing managed policy directory")
	}
	step, _, ok = strings.Cut(step, "# Resolve Tailscale")
	if !ok {
		t.Fatal("missing end of managed policy step")
	}
	dir := filepath.Join(t.TempDir(), "managed")
	script := "cage_browser_policy_dir=\"$1\"\n" + strings.ReplaceAll(step, "sudo ", "")
	if out, err := exec.Command("sh", "-ec", script, "sh", dir).CombinedOutput(); err != nil {
		t.Fatalf("policy step failed: %v\n%s", err, out)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	policies := map[string]any{}
	for _, entry := range entries {
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, &policies); err != nil {
			t.Fatalf("%s: %v", entry.Name(), err)
		}
	}
	// The browser is launched with flags Chromium labels unsupported; the
	// warning bar must not appear above every page (#412).
	for name, want := range map[string]any{"CommandLineFlagSecurityWarningsEnabled": false, "PasswordManagerEnabled": false} {
		if policies[name] != want {
			t.Errorf("policy %s = %v, want %v (all: %v)", name, policies[name], want, policies)
		}
	}
}
