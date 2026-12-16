package managedproxy

import (
	"os"
	"path/filepath"
	"strings"
)

func isOSLocalVirtualInterface(name string) bool {
	return isLinuxVirtualBridge("/sys/class/net", name)
}

// isLinuxVirtualBridge reports a Linux software bridge whose lower links do not
// reach a physical NIC (such as docker0, br-*, virbr0, podman0, lxcbr0, cni0).
// A bridge backed by a physical NIC is treated as a regular LAN interface.
func isLinuxVirtualBridge(sysRoot, name string) bool {
	if name == "" || strings.ContainsAny(name, "/\x00") {
		return false
	}
	info, err := os.Stat(filepath.Join(sysRoot, name, "bridge"))
	if err != nil || !info.IsDir() {
		return false
	}
	return !isPhysicalLink(sysRoot, name)
}
