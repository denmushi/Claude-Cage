package managedproxy

import (
	"os"
	"path/filepath"
	"testing"
)

func TestIsLinuxVirtualBridge(t *testing.T) {
	sys := t.TempDir()

	// Virtual bridge (e.g. docker0 / virbr0 / custom bridge): has bridge/ dir,
	// no physical device/ and no lower_* pointing to a physical NIC.
	if err := os.MkdirAll(filepath.Join(sys, "custombr0", "bridge"), 0755); err != nil {
		t.Fatal(err)
	}
	if !isLinuxVirtualBridge(sys, "custombr0") {
		t.Fatal("expected bridge without physical lower link to be treated as local virtual bridge")
	}

	// Physical-backed bridge (e.g. br0 with lower_eth0 -> eth0/device): NOT a
	// local virtual bridge.
	if err := os.MkdirAll(filepath.Join(sys, "eth0", "device"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(sys, "br0", "bridge"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(sys, "br0", "lower_eth0"), 0755); err != nil {
		t.Fatal(err)
	}
	if isLinuxVirtualBridge(sys, "br0") {
		t.Fatal("expected bridge backed by physical eth0 not to be excluded as local virtual bridge")
	}

	// Non-bridge virtual tunnel (e.g. wg0 / tailscale0): no bridge/ directory.
	if err := os.MkdirAll(filepath.Join(sys, "wg0"), 0755); err != nil {
		t.Fatal(err)
	}
	if isLinuxVirtualBridge(sys, "wg0") {
		t.Fatal("expected non-bridge wg0 not to be classified as virtual bridge")
	}
}
