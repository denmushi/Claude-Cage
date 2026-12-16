package workbench

import (
	"errors"
	"runtime"
	"strings"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
	"github.com/Lee-xeo/Claude-Cage/internal/host"
	"github.com/Lee-xeo/Claude-Cage/internal/vm"
)

func TestExecutionFailureNamesWindowsHypervisorPreflight(t *testing.T) {
	for _, line := range []string{host.HypervisorNotReady, host.HypervisorPlatformMissing} {
		output := "校验系统材料 696.8 / 696.8 MiB（100%）\nStarting agent-vm setup...\n" + line + "\n"
		message := executionFailure("准备 Ubuntu 22.04 镜像", errors.New("exit status 1"), output).Error()
		if !strings.Contains(message, "Windows 虚拟化尚未就绪") || !strings.Contains(message, "Windows Hypervisor Platform") || strings.Contains(message, "可识别") {
			t.Fatalf("%q -> %q", line, message)
		}
	}
}

func TestExecutionFailureNamesHypervisorLaunchType(t *testing.T) {
	for _, c := range []struct{ line, reason, next string }{
		{host.HypervisorLaunchOff + "\n" + host.HypervisorLaunchHint, "hypervisorlaunchtype 为 Off", "bcdedit /set hypervisorlaunchtype auto"},
		{host.HypervisorLaunchUnchecked + "\n" + host.HypervisorLaunchHint, "未能确认", "bcdedit /enum"},
	} {
		output := "Starting agent-vm setup...\n" + c.line + "\n检测结果：WHvGetCapability HRESULT 0x00000000，written=4，present=0\n"
		message := executionFailure("准备 Debian 13 镜像", errors.New("exit status 1"), output).Error()
		if !strings.Contains(message, c.reason) || !strings.Contains(message, c.next) || strings.Contains(message, "可识别") {
			t.Fatalf("%q -> %q", c.line, message)
		}
	}
}

func TestExecutionFailureNamesAPTResolverVariants(t *testing.T) {
	for _, line := range []string{
		"E: Failed to fetch http://deb.debian.org/debian/dists/trixie/InRelease  Something wicked happened resolving 'deb.debian.org:http' (-5 - No address associated with hostname)",
		"W: Unable to fetch: No address associated with hostname",
	} {
		message := executionFailure("准备 Debian 13 镜像", errors.New("exit status 1"), line).Error()
		if !strings.Contains(message, "域名解析失败") {
			t.Fatalf("%q -> %q", line, message)
		}
	}
}

func TestExecutionFailureNamesUnconfirmedStop(t *testing.T) {
	output := "Stopping VM 'claude-cage-downloads-1234'...\nError: VM 'claude-cage-downloads-1234' is still running, or Lima cannot say. See 'claude-cage list'.\n"
	message := executionFailure("停止环境", errors.New("exit status 1"), output).Error()
	if !strings.Contains(message, "无法确认环境已停止") || strings.Contains(message, "可识别") {
		t.Fatalf("%q", message)
	}
}

func TestExecutionFailureNamesUnmountablePath(t *testing.T) {
	output := "Error: project path contains whitespace, which Lima cannot mount:\n  C:/Users/Jae Young/.claude-cage-downloads\nRename the directory, then retry.\n"
	message := executionFailure("启动环境", errors.New("exit status 1"), output).Error()
	if !strings.Contains(message, "含有空格") || strings.Contains(message, "可识别") {
		t.Fatalf("%q", message)
	}
}

func TestUnmountedShareFailureStaysActionable(t *testing.T) {
	for _, output := range []string{
		"错误：虚拟机「proj」的基础共享已脱挂，虚拟机仍在运行。请先保存工作。（代码 share.unmounted）",
		"Error: the project share is not mounted in VM 'proj'. The VM is still running. Pass --repair to stop it and remount the share.",
	} {
		message := executionFailure("启动环境", errors.New("exit status 1"), output).Error()
		if !strings.Contains(message, "基础共享已脱挂") || !strings.Contains(message, "不会自动重启") || !strings.Contains(message, "share.unmounted") || strings.Contains(message, "Pass --repair") {
			t.Fatalf("%q", message)
		}
	}
}

func TestDirectoryProbeFailureOffersRetry(t *testing.T) {
	output := "Error: could not verify directory access in VM 'proj': guest probe exited with status 255. Check the guest connection and retry."
	message := executionFailure("启动环境", errors.New("exit status 1"), output).Error()
	if !strings.Contains(message, "目录访问状态") || !strings.Contains(message, "重试") {
		t.Fatal(message)
	}
}

func TestPendingStartupOffersWait(t *testing.T) {
	message := executionFailure("启动环境", errors.New("exit status 1"), vm.ErrStartPending.Error()).Error()
	if !strings.Contains(message, "启动状态待确认") || !strings.Contains(message, "已有进程") {
		t.Fatal(message)
	}
}

func TestExecutionFailureNamesInterruptedTLSHandshake(t *testing.T) {
	for _, line := range []string{
		"curl: (35) TLS connect error: error:0A000126:SSL routines::unexpected eof while reading",
		"curl: (35) OpenSSL SSL_connect: SSL_ERROR_SYSCALL in connection to downloads.claude.ai:443",
	} {
		output := "curl is already the newest version (8.14.1-2+deb13u7).\n正在验证 Anthropic 安装源…\n" + line + "\n"
		message := executionFailure("安装或更新环境软件", errors.New("exit status 35"), output).Error()
		if !strings.Contains(message, "TLS") || !strings.Contains(message, "TLS 1.2") || strings.Contains(message, "可识别") {
			t.Fatalf("%q -> %q", line, message)
		}
	}
}

func TestExecutionFailureNamesInterruptedPackageInstallation(t *testing.T) {
	output := "Debian mirror unavailable; using the next source: [url]\nE: dpkg was interrupted, you must manually run 'sudo dpkg --configure -a' to correct the problem.\n"
	message := executionFailure("启动环境", errors.New("exit status 100"), output).Error()
	if !strings.Contains(message, "上次中断的软件安装未能自动补完") || strings.Contains(message, "可识别") {
		t.Fatalf("%q", message)
	}
}

func TestExecutionFailureNamesMissingQEMU(t *testing.T) {
	for _, line := range []string{
		`level=fatal msg="exec: \"qemu-img\": executable file not found in %PATH%"`,
		"Error: Lima needs 'qemu-system-x86_64' on PATH (not found).\n  Install QEMU with: winget install",
	} {
		message := executionFailure("准备 Debian 13 镜像", errors.New("exit status 1"), line).Error()
		if !strings.Contains(message, "QEMU 组件") || !strings.Contains(message, "PATHEXT") {
			t.Fatalf("%q -> %q", line, message)
		}
	}
}

func TestLinuxPrerequisitesExplainMissingQEMUAndKVM(t *testing.T) {
	const missing = "Error: /dev/kvm does not exist (KVM unavailable)."
	const qemu = "Error: Lima needs 'qemu-system-x86_64' on PATH (not found).\n  Install with: sudo apt-get install qemu-system-x86 qemu-utils\n"
	check := func(output string, expected ...string) {
		t.Helper()
		message := executionFailure("准备 Debian 13 镜像", errors.New("exit status 1"), output+"\nprivate-value").Error()
		for _, value := range expected {
			if !strings.Contains(message, value) {
				t.Errorf("missing %q from %q", value, message)
			}
		}
		for _, value := range []string{"PATHEXT", ".EXE", "重新运行 Cage 安装程序", "private-value"} {
			if strings.Contains(message, value) {
				t.Errorf("unexpected %q in %q", value, message)
			}
		}
	}
	check(qemu, "QEMU", "qemu-img")
	check(qemu+missing, "QEMU", "/dev/kvm", "虚拟化")
	check(missing+"\n  This looks like WSL1, which cannot run VMs.", "WSL1", "WSL2")
	check(missing+"\n  This looks like WSL2 without nested virtualization", "WSL2", "嵌套虚拟化")
	check(missing, "/dev/kvm", "虚拟化")
	check("Error: /dev/kvm exists but you don't have read/write access.", "/dev/kvm", "读写权限")
	check(`exec: "qemu-system-aarch64": executable file not found in $PATH`, "QEMU", "qemu-img")
	if runtime.GOOS == "linux" {
		t.Setenv("PATH", t.TempDir())
		var output strings.Builder
		if host.LinuxPrereqs(&output) {
			t.Fatal("unexpectedly found QEMU on an empty path")
		}
		check(output.String(), "QEMU", "qemu-img")
	}
}

func TestExecutionFailureNamesLimaHomeConflict(t *testing.T) {
	rawSamples := []string{
		`Error: could not query Lima: agent-vm's Lima home C:\Users\alice\.claude-cage\state\lima is also your own Lima's home: set AGENT_VM_LIMA_HOME to a folder for agent-vm alone`,
		`agent-vm's Lima home /Users/alice/.claude-cage/state/lima is also your own Lima's home: set AGENT_VM_LIMA_HOME to a folder for agent-vm alone`,
		`agent-vm's Lima home /home/alice/.claude-cage/state/lima is also your own Lima's home: set AGENT_VM_LIMA_HOME to a folder for agent-vm alone`,
		`agent-vm's Lima home /data/.claude-cage/state/lima is also your own Lima's home: set AGENT_VM_LIMA_HOME to a folder for agent-vm alone`,
	}
	for _, raw := range rawSamples {
		for _, output := range []string{raw, diagnostics.Redact(raw)} {
			for _, action := range []string{"停止环境", "启动环境"} {
				message := executionFailure(action, errors.New("exit status 1"), output).Error()
				if !strings.Contains(message, "LIMA_HOME") || !strings.Contains(message, "官方安装包") || strings.Contains(message, "可识别") {
					t.Fatalf("%s %q -> %q", action, output, message)
				}
			}
		}
	}
}

func TestExecutionFailureNamesLimaSocketPath(t *testing.T) {
	for _, line := range []string{
		"Error: instance name `base-building` too long: `C:\\Users\\alice\\private\\ssh.sock.1234` must be less than UNIX_PATH_MAX=108 characters, but is 175",
		"Error: instance name `base-building` too long: `[home path]",
		"Error: instance name \"my-workspace-12345678\" too long: `[home path]`",
		"Error: socket path `/Users/alice/state/ssh.sock` is too long: >= UNIX_PATH_MAX=104",
		"Error: VM name too long: its sockets in /Users/alice/state would need 175 characters, at most 107",
		"Error: " + cage.LimaSocketPathReason,
	} {
		for _, output := range []string{line, diagnostics.Redact(line)} {
			message := executionFailure("准备 Debian 13 镜像", errors.New("exit status 1"), output).Error()
			if !strings.Contains(message, cage.LimaSocketPathReason) || !strings.Contains(message, "更短的本地目录") ||
				strings.Contains(message, "alice") {
				t.Fatalf("%q -> %q", output, message)
			}
		}
	}
	for _, line := range []string{
		"Error: approval request too long",
		"Error: approval request too long: `[home path]`",
	} {
		if msg := executionFailure("审核请求", errors.New("exit status 1"), line).Error(); strings.Contains(msg, cage.LimaSocketPathReason) {
			t.Fatalf("unrelated error reported as a Lima socket failure: %q", msg)
		}
	}
}

// #1569: a rejected signing key must identify the download and the next step,
// without labelling an unrelated curl failure as a Desktop install problem.
func TestDesktopSigningKeyDenied(t *testing.T) {
	for _, line := range []string{
		"curl: (22) The requested URL returned error: 403",
		"curl: (56) The requested URL returned error: 403",
	} {
		message := executionFailure("安装或更新环境软件", errors.New("exit status 22"), "正在验证 Anthropic 安装源…\n"+line).Error()
		for _, want := range []string{"签名密钥", "downloads.claude.ai", "HTTP 403", "节点"} {
			if !strings.Contains(message, want) {
				t.Fatalf("missing %s: %s", want, message)
			}
		}
		if message := executionFailure("安装或更新环境软件", errors.New("exit status 22"), line).Error(); strings.Contains(message, "签名密钥") {
			t.Fatal(message)
		}
	}
}
