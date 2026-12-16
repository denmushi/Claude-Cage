package managedproxy

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func stubHostNICs(t *testing.T, ifaces []net.Interface, addresses map[string][]net.Addr) {
	t.Helper()
	origList, origAddrs, origNames := listNetInterfaces, netInterfaceAddrs, listPhysicalNames
	listPhysicalNames = func(context.Context, []net.Interface) (map[string]bool, error) {
		return map[string]bool{"Ethernet": true, "Wi-Fi": true, "Wi-Fi 2": true}, nil
	}
	t.Cleanup(func() {
		listNetInterfaces, netInterfaceAddrs, listPhysicalNames = origList, origAddrs, origNames
	})
	listNetInterfaces = func() ([]net.Interface, error) { return ifaces, nil }
	netInterfaceAddrs = func(iface net.Interface) ([]net.Addr, error) {
		return addresses[iface.Name], nil
	}
}

func ipv4(a, b, c, d byte) net.Addr {
	return &net.IPNet{IP: net.IPv4(a, b, c, d), Mask: net.CIDRMask(24, 32)}
}

func TestManualEgressInterfaceNeverFallsBack(t *testing.T) {
	stubHostNICs(t, []net.Interface{
		{Name: "Ethernet", Flags: net.FlagUp | net.FlagRunning},
		{Name: "Wi-Fi 2", Flags: net.FlagUp | net.FlagRunning},
		{Name: "Ethernet Down", Flags: net.FlagBroadcast},
		{Name: "No Carrier", Flags: net.FlagUp},
		{Name: "Link Local", Flags: net.FlagUp | net.FlagRunning},
		{Name: "lo", Flags: net.FlagUp | net.FlagRunning | net.FlagLoopback},
	}, map[string][]net.Addr{
		"Ethernet":      {ipv4(192, 168, 1, 10)},
		"Wi-Fi 2":       {ipv4(192, 168, 2, 20)},
		"Ethernet Down": {ipv4(192, 168, 3, 30)},
		"No Carrier":    {ipv4(192, 168, 4, 40)},
		"Link Local":    {&net.IPNet{IP: net.IPv4(169, 254, 1, 2), Mask: net.CIDRMask(16, 32)}},
		"lo":            {&net.IPNet{IP: net.IPv4(127, 0, 0, 1), Mask: net.CIDRMask(8, 32)}},
	})
	autoCalls := 0
	prev := automaticInterface
	automaticInterface = func(context.Context) (string, error) {
		autoCalls++
		return "Ethernet", nil
	}
	t.Cleanup(func() { automaticInterface = prev })

	profile := t.TempDir()
	writePref := func(value string) {
		t.Helper()
		body := []byte(`{"keyboard":"mac","egress_interface":` + strconv.Quote(value) + `}`)
		if err := os.WriteFile(filepath.Join(profile, "workbench.json"), body, 0600); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name, pref, want string
		auto             bool
	}{
		{name: "automatic when unset", want: "Ethernet", auto: true},
		{name: "automatic keyword", pref: "auto"},
		{name: "manual wifi", pref: "Wi-Fi 2", want: "Wi-Fi 2"},
		{name: "missing", pref: "cage-missing-nic"},
		{name: "disabled", pref: "Ethernet Down"},
		{name: "no carrier", pref: "No Carrier"},
		{name: "no routable ipv4", pref: "Link Local"},
		{name: "loopback", pref: "lo"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := autoCalls
			if tc.pref == "" && tc.name != "automatic when unset" {
				t.Fatal("case needs a preference")
			}
			if tc.name == "automatic when unset" {
				if err := os.Remove(filepath.Join(profile, "workbench.json")); err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
			} else {
				writePref(tc.pref)
			}
			got, err := EgressInterface(context.Background(), profile)
			if tc.want != "" {
				calls := 0
				if tc.auto {
					calls = 1
				}
				if err != nil || got != tc.want || autoCalls != before+calls {
					t.Fatalf("got %q err=%v calls=%d", got, err, autoCalls-before)
				}
				return
			}
			if err == nil || got != "" || autoCalls != before {
				t.Fatalf("manual failure fell back: got %q err=%v autoCalls=%d", got, err, autoCalls-before)
			}
			if !strings.Contains(err.Error(), "不会改用其他网卡") || !strings.Contains(err.Error(), "外网保持关闭") {
				t.Fatalf("error does not keep egress closed: %v", err)
			}
			switch tc.pref {
			case "cage-missing-nic":
				if !strings.Contains(err.Error(), "不存在") {
					t.Fatal(err)
				}
			case "Ethernet Down", "No Carrier":
				if !strings.Contains(err.Error(), "未启用") {
					t.Fatal(err)
				}
			case "Link Local":
				if !strings.Contains(err.Error(), "没有可用的 IPv4") {
					t.Fatal(err)
				}
			case "lo":
				if !strings.Contains(err.Error(), "不能作为出口") {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestManualEgressInterfaceIsWhatTheCoreBinds(t *testing.T) {
	stubHostNICs(t, []net.Interface{
		{Name: "Ethernet", Flags: net.FlagUp | net.FlagRunning},
		{Name: "Wi-Fi 2", Flags: net.FlagUp | net.FlagRunning},
	}, map[string][]net.Addr{
		"Ethernet": {ipv4(192, 168, 1, 10)},
		"Wi-Fi 2":  {ipv4(192, 168, 2, 20)},
	})
	prev := automaticInterface
	automaticInterface = func(context.Context) (string, error) {
		t.Fatal("manual selection used automatic NIC ranking")
		return "", errors.New("unused")
	}
	t.Cleanup(func() { automaticInterface = prev })

	profile := t.TempDir()
	if err := os.WriteFile(filepath.Join(profile, "workbench.json"), []byte(`{"egress_interface":"Wi-Fi 2"}`), 0600); err != nil {
		t.Fatal(err)
	}
	name, err := EgressInterface(context.Background(), profile)
	if err != nil || name != "Wi-Fi 2" {
		t.Fatalf("egress=%q err=%v", name, err)
	}
	bound, err := BindInterface([]byte("mixed-port: 1\nproxies: []\n"), name)
	if err != nil {
		t.Fatal(err)
	}
	var runtime map[string]any
	if err := yaml.Unmarshal(bound, &runtime); err != nil || runtime["interface-name"] != "Wi-Fi 2" {
		t.Fatalf("runtime config did not keep the manual NIC: %s %v", bound, err)
	}

	configDir := filepath.Join(profile, "proxy")
	if err := os.MkdirAll(configDir, 0700); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(configDir, "config.yaml")
	if err := os.WriteFile(configPath, []byte("interface-name: Ethernet\nproxies: []\n"), 0600); err != nil {
		t.Fatal(err)
	}
	err = CheckInterfaceBinding(context.Background(), profile)
	var stale *StaleInterfaceError
	if !errors.As(err, &stale) || stale.Bound != "Ethernet" || stale.Current != "Wi-Fi 2" {
		t.Fatalf("binding check compared against another NIC: %v", err)
	}
}

func TestUnreadableEgressPreferenceDoesNotFallBack(t *testing.T) {
	prev := automaticInterface
	automaticInterface = func(context.Context) (string, error) {
		t.Fatal("unreadable preference fell back to automatic selection")
		return "", nil
	}
	t.Cleanup(func() { automaticInterface = prev })
	profile := t.TempDir()
	if err := os.WriteFile(filepath.Join(profile, "workbench.json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := EgressInterface(context.Background(), profile); err == nil || !strings.Contains(err.Error(), "出口网卡设置无效") {
		t.Fatalf("got %v", err)
	}
	if _, err := NormalizeEgressInterface("eth0/extra"); err == nil || !strings.Contains(err.Error(), "名称无效") {
		t.Fatalf("invalid name: %v", err)
	}
	if got, err := NormalizeEgressInterface("  auto "); err == nil {
		t.Fatalf("auto=%q err=%v", got, err)
	}
}

func TestListHostNICsKeepsSelectableInterfaces(t *testing.T) {
	stubHostNICs(t, []net.Interface{
		{Name: "lo", Flags: net.FlagUp | net.FlagRunning | net.FlagLoopback},
		{Name: "docker0", Flags: net.FlagUp | net.FlagRunning},
		{Name: "veth0ab", Flags: net.FlagUp | net.FlagRunning},
		{Name: "Ethernet", Flags: net.FlagUp | net.FlagRunning},
		{Name: "Wi-Fi 2", Flags: net.FlagUp | net.FlagRunning},
		{Name: "vEthernet (OpenWrt-LAN)", Flags: net.FlagUp | net.FlagRunning},
		{Name: "tailscale0", Flags: net.FlagUp | net.FlagRunning},
	}, map[string][]net.Addr{
		"Ethernet":                {ipv4(192, 168, 1, 10)},
		"Wi-Fi 2":                 {ipv4(192, 168, 2, 20)},
		"vEthernet (OpenWrt-LAN)": {ipv4(192, 168, 5, 1)},
		"tailscale0":              {ipv4(100, 64, 0, 2)},
		"docker0":                 {ipv4(172, 17, 0, 1)},
	})
	for _, name := range []string{"docker0", "tailscale0", "vEthernet (OpenWrt-LAN)"} {
		if _, err := ChooseEgressInterface(t.Context(), name, nil); err == nil {
			t.Errorf("virtual NIC %q accepted through manual selection", name)
		}
	}
	list, err := ListHostNICs(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, len(list))
	for i, nic := range list {
		names[i] = nic.Name
	}
	want := []string{"Ethernet", "Wi-Fi 2"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("picker = %v", names)
	}
	if !list[0].IPv4 || !list[0].Up {
		t.Fatalf("ethernet flags: %+v", list[0])
	}
}

func TestWindowsInterfaceMatchIsCaseInsensitiveOnlyForOneNIC(t *testing.T) {
	stubHostNICs(t, []net.Interface{
		{Name: "Ethernet", Flags: net.FlagUp | net.FlagRunning},
		{Name: "Wi-Fi", Flags: net.FlagUp | net.FlagRunning},
	}, map[string][]net.Addr{
		"Ethernet": {ipv4(192, 168, 1, 10)},
		"Wi-Fi":    {ipv4(192, 168, 2, 20)},
	})
	got, ok := matchHostInterface("ethernet", []net.Interface{{Name: "Ethernet"}, {Name: "Wi-Fi"}}, true)
	if !ok || got.Name != "Ethernet" {
		t.Fatalf("fold = %+v ok=%v", got, ok)
	}
	if _, ok := matchHostInterface("ETHERNET", []net.Interface{{Name: "Ethernet"}, {Name: "ethernet"}}, true); ok {
		t.Fatal("two case variants were treated as one NIC")
	}
	if _, ok := matchHostInterface("ethernet", []net.Interface{{Name: "Ethernet"}}, false); ok {
		t.Fatal("case fold applied outside Windows")
	}
	if got, err := ChooseEgressInterface(t.Context(), "ethernet", nil); runtime.GOOS == "windows" {
		if err != nil || got != "Ethernet" {
			t.Fatalf("windows canonical = %q err=%v", got, err)
		}
	} else if err == nil || !strings.Contains(err.Error(), "不存在") {
		t.Fatalf("non-windows case fold: %q %v", got, err)
	}
}
