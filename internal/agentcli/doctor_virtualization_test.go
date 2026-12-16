package agentcli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/guestos"
	"github.com/Lee-xeo/Claude-Cage/internal/host"
)

func stubInspectHost(t *testing.T, r guestos.Inspection) *int {
	t.Helper()
	calls := new(int)
	saved := inspectHost
	inspectHost = func(context.Context) guestos.Inspection { *calls++; return r }
	t.Cleanup(func() { inspectHost = saved })
	return calls
}

// Issue #1449: before any environment is installed, doctor must say whether
// this machine can run the local VM, reuse host.inspect's explanation, and
// keep blocked, unknown and not-applicable apart.
func TestAgentDoctorReportsHostVirtualizationBeforeInstall(t *testing.T) {
	whpxOff := host.HypervisorLaunchOff + "\n" + host.HypervisorLaunchHint + "\n检测结果：WHvGetCapability HRESULT 0x00000000，written=4，present=0"
	for _, tc := range []struct {
		name            string
		inspection      guestos.Inspection
		code, status    string
		next            string
		want, forbidden []string
	}{
		{"windows hypervisor off", guestos.Inspection{Guest: guestos.Debian13, WorkbenchSupport: "supported", Detail: whpxOff},
			"host_virtualization_unavailable", "blocked", "fix_host_virtualization",
			[]string{host.HypervisorLaunchOff, "bcdedit /enum", "Cage 不会修改", "cage agent doctor"}, nil},
		{"ready", guestos.Inspection{Guest: guestos.Debian13, WorkbenchSupport: "supported", HostCheckPassed: true, Detail: "已检测到 Debian 工作台所需的 Windows Hypervisor Platform 与随附 QEMU。"},
			"host_virtualization_ready", "ok", "", []string{"Windows Hypervisor Platform"}, []string{"Cage 不会修改"}},
		{"probe denied", guestos.Inspection{Guest: guestos.Debian13, WorkbenchSupport: "supported", Undetermined: true, Detail: "当前上下文无权检测 macOS 系统虚拟化能力"},
			"host_virtualization_unknown", "unknown", "host.inspect", []string{"无权检测", "不是主机不支持的结论", "cage agent host.inspect"}, []string{"Cage 不会修改"}},
		{"unsupported host", guestos.Inspection{WorkbenchSupport: "unsupported-host", Detail: "Debian 工作台需要 64 位 Windows 10 22H2（19045）或 Windows 11。"},
			"host_virtualization_unsupported", "blocked", "use_remote_host", []string{"19045", "远程主机"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := stubInspectHost(t, tc.inspection)
			path := filepath.Join(t.TempDir(), "profile", "config.json")
			var output bytes.Buffer
			if code := Main([]string{"doctor", "--config", path}, strings.NewReader(""), &output); code != 0 {
				t.Fatalf("doctor exit %d: %s", code, output.String())
			}
			var reply struct {
				Data struct {
					Checks []map[string]string `json:"checks"`
				} `json:"data"`
			}
			if err := json.Unmarshal(output.Bytes(), &reply); err != nil {
				t.Fatal(err)
			}
			var got map[string]string
			for _, check := range reply.Data.Checks {
				if strings.HasPrefix(check["code"], "host_virtualization") {
					got = check
				}
			}
			if *calls != 1 || got == nil || got["code"] != tc.code || got["status"] != tc.status || got["next_action"] != tc.next || got["platform"] == "" {
				t.Fatalf("calls=%d check=%+v", *calls, got)
			}
			for _, s := range tc.want {
				if !strings.Contains(got["message"], s) {
					t.Fatalf("message %q lacks %q", got["message"], s)
				}
			}
			for _, s := range tc.forbidden {
				if strings.Contains(got["message"], s) {
					t.Fatalf("message %q has %q", got["message"], s)
				}
			}
			if _, err := os.Stat(filepath.Dir(path)); !os.IsNotExist(err) {
				t.Fatal("doctor created the profile")
			}
		})
	}
}

func TestAgentDoctorVirtualizationNotApplicableWithoutLocalVM(t *testing.T) {
	calls := stubInspectHost(t, guestos.Inspection{WorkbenchSupport: "supported", Detail: "must not be probed"})
	profile := t.TempDir()
	if got := hostVirtualizationCheck(context.Background(), profile, true); got["status"] != "not_applicable" || !strings.Contains(got["message"].(string), "远程主机") {
		t.Fatalf("client: %+v", got)
	}
	if err := os.WriteFile(filepath.Join(profile, "container.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := hostVirtualizationCheck(context.Background(), profile, false); got["status"] != "not_applicable" || !strings.Contains(got["message"].(string), "容器") {
		t.Fatalf("container: %+v", got)
	}
	if *calls != 0 {
		t.Fatalf("host probed %d times for a backend without a local VM", *calls)
	}
	if got := targetVirtualizationNote("selected"); got["status"] != "unknown" || got["next_action"] != "host.inspect" {
		t.Fatalf("remote target reported as checked: %+v", got)
	}
	if got := targetVirtualizationNote("client"); got["status"] != "not_applicable" {
		t.Fatalf("client target: %+v", got)
	}
}
