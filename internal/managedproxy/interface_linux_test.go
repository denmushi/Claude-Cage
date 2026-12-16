package managedproxy

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

func TestLinuxPhysicalRouteSkipsTUNAndUsesLowestMetric(t *testing.T) {
	const routes = `Iface Destination Gateway Flags RefCnt Use Metric Mask MTU Window IRTT
tun0 00000000 00000000 0001 0 0 0 00000000 0 0 0
ens5 00000000 0100000A 0003 0 0 100 00000000 0 0 0
eth1 00000000 0100000A 0003 0 0 20 00000000 0 0 0
eth2 00000000 0100000A 0203 0 0 1 00000000 0 0 0
eth3 00000000 0100000A 0002 0 0 1 00000000 0 0 0
eth4 00000000 0100000A 0003 0 0 1 0000FFFF 0 0 0
`
	for _, tc := range []struct {
		name   string
		usable map[string]bool
		want   string
	}{
		{"physical metric", map[string]bool{"ens5": true, "eth1": true, "eth2": true, "eth3": true, "eth4": true}, "eth1"},
		{"cloud virtio", map[string]bool{"ens5": true}, "ens5"},
		{"disconnected physical interfaces", map[string]bool{}, ""},
		{"reject and inactive routes", map[string]bool{"eth2": true, "eth3": true, "eth4": true}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := selectLinuxPhysicalInterface(routes, tc.usable)
			if got != tc.want || (err != nil) != (tc.want == "") {
				t.Fatalf("got %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

// 用临时目录模拟 /sys/class/net：device 目录表示带父设备的网卡，
// lower_<name> 链接指向下层网卡，与内核的呈现方式一致。
func TestIsPhysicalLinkFollowsLowerLinks(t *testing.T) {
	root := t.TempDir()
	link := func(name string, device bool, lowers ...string) {
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if device {
			if err := os.Mkdir(filepath.Join(dir, "device"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		for _, lower := range lowers {
			if err := os.Symlink(filepath.Join("..", lower), filepath.Join(dir, "lower_"+lower)); err != nil {
				t.Fatal(err)
			}
		}
	}
	link("eth0", true)
	link("eth1", true)
	link("eth2", true)
	link("bond0", false, "eth0", "eth1")
	link("bond1", false)
	link("bond0.100", false, "bond0")
	link("br0", false, "eth2", "vnet0")
	link("vnet0", false)
	link("veth1a2b", false)
	link("docker0", false, "veth1a2b")
	link("tun0", false)
	link("loopa", false, "loopb")
	link("loopb", false, "loopa")

	for name, want := range map[string]bool{
		"eth0":      true,
		"bond0":     true,
		"bond1":     false,
		"bond0.100": true,
		"br0":       true,
		"docker0":   false,
		"veth1a2b":  false,
		"tun0":      false,
		"loopa":     false,
		"missing":   false,
	} {
		if got := isPhysicalLink(root, name); got != want {
			t.Errorf("isPhysicalLink(%q) = %v, want %v", name, got, want)
		}
	}
}

// #1456: NetworkManager exposes the IPv4 route on ppp0. Only eth0 has
// a sysfs device link and the lower-priority Wi-Fi has a route of its own.
func TestLinuxPPPoERequiresMatchingActivePhysicalSession(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{"eth0/device", "wifi/device", "ppp0", "ppp1", "tun0", "veth0"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0755); err != nil {
			t.Fatal(err)
		}
	}
	for name, kind := range map[string]string{"ppp0": "512\n", "ppp1": "512\n", "tun0": "65534\n"} {
		if err := os.WriteFile(filepath.Join(root, name, "type"), []byte(kind), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const routes = "ppp1 00000000 00000000 0001 0 0 5 00000000\ntun0 00000000 00000000 0001 0 0 1 00000000\nppp0 00000000 00000000 0001 0 0 50 00000000\nwifi 00000000 00000000 0003 0 0 600 00000000\n"
	const session = "Id       Address              Device\n0000A500 02:00:00:00:00:01     "
	ifaces := []net.Interface{{Name: "wifi", Flags: net.FlagUp}, {Name: "ppp0", Flags: net.FlagUp | net.FlagPointToPoint}, {Name: "ppp1", Flags: net.FlagUp | net.FlagPointToPoint}, {Name: "tun0", Flags: net.FlagUp | net.FlagPointToPoint}}
	for _, tc := range []struct{ name, kernel, lower, ip, want string }{
		{"active", session + "eth0", "eth0", "ppp0", "ppp0"},
		{"two sessions only one mapped", session + "eth0\n00001B00 02:00:00:00:00:02 eth0", "eth0", "ppp0", "ppp0"},
		{"no NetworkManager", session + "eth0", "", "", "wifi"},
		{"no kernel session", "", "eth0", "ppp0", "wifi"},
		{"inactive session", "00000000 02:00:00:00:00:01 eth0", "eth0", "ppp0", "wifi"},
		{"different lower", session + "wifi", "eth0", "ppp0", "wifi"},
		{"virtual lower", session + "veth0", "veth0", "ppp0", "wifi"},
		{"TUN", session + "eth0", "eth0", "tun0", "wifi"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lookup := func(_ context.Context, lower map[string]bool) map[string]bool {
				if !lower[tc.lower] {
					return nil
				}
				return map[string]bool{tc.ip: true}
			}
			names, err := linuxPhysicalNames(t.Context(), ifaces, root, []byte(tc.kernel), lookup)
			if err != nil {
				t.Fatal(err)
			}
			usable := map[string]bool{}
			for _, nic := range ifaces {
				if names[nic.Name] {
					usable[nic.Name] = true
				}
			}
			got, err := selectLinuxPhysicalInterface(routes, usable)
			if got != tc.want || err != nil {
				t.Errorf("got %q, %v; want %s", got, err, tc.want)
			}
			if tc.want == "ppp0" {
				manual, err := linuxPhysicalNames(t.Context(), ifaces[1:2], root, []byte(tc.kernel), lookup)
				if err != nil || !manual["ppp0"] {
					t.Errorf("explicit ppp0 selection failed: %v", err)
				}
			}
		})
	}
}

func TestLinuxPPPoENetworkManagerRejectsStaleOrVPNMapping(t *testing.T) {
	const dev dbus.ObjectPath = "/org/freedesktop/NetworkManager/Devices/1"
	const conn dbus.ObjectPath = "/org/freedesktop/NetworkManager/ActiveConnection/1"
	for _, tc := range []struct {
		name, kind                   string
		deviceState, connectionState uint32
		vpn                          any
		want                         bool
	}{
		{"active", "pppoe", 100, 2, false, true},
		{"activating", "pppoe", 80, 2, false, false},
		{"disconnecting", "pppoe", 100, 3, false, false},
		{"vpn", "pppoe", 100, 2, true, false},
		{"missing vpn flag", "pppoe", 100, 2, nil, false},
		{"generic PPP", "ppp", 100, 2, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			get := func(path dbus.ObjectPath, iface, key string) any {
				if path == dev && iface == "org.freedesktop.NetworkManager.Device" {
					return map[string]any{"Interface": "eth0", "State": tc.deviceState, "ActiveConnection": conn, "IpInterface": "ppp0"}[key]
				}
				if path == conn && iface == "org.freedesktop.NetworkManager.Connection.Active" {
					return map[string]any{"Type": tc.kind, "State": tc.connectionState, "Vpn": tc.vpn}[key]
				}
				return nil
			}
			got := nmPPPoENames([]dbus.ObjectPath{dev}, map[string]bool{"eth0": true}, get)
			if got["ppp0"] != tc.want {
				t.Fatalf("eligible interfaces: %v", got)
			}
		})
	}
}

func TestLinuxPPPoEUnavailableBus(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "nm.sock")
	lower := map[string]bool{"eth0": true}
	if names := activePPPoEOnBus(t.Context(), lower, socket); len(names) != 0 {
		t.Fatalf("accepted missing bus: %v", names)
	}
	// The socket accepts connections but never replies to authentication.
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if names := activePPPoEOnBus(ctx, lower, socket); len(names) != 0 {
		t.Fatalf("accepted unresponsive bus: %v", names)
	}
}
