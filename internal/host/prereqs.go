package host

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// qemuBinary is QEMU's emulator for this host's architecture, and the
// way to install it: the command with apt-get's package, or dnf's where there
// is dnf and no apt-get; a general hint where there is neither (NixOS, Arch).
func qemuBinary() (bin, install string) {
	manager := ""
	if _, err := exec.LookPath("apt-get"); err == nil {
		manager = "apt-get"
	} else if _, err := exec.LookPath("dnf"); err == nil {
		manager = "dnf"
	}
	return qemuBinaryFor(runtime.GOARCH, manager)
}

func qemuBinaryFor(goarch, manager string) (bin, install string) {
	bin, deb, rpm := "qemu-system-"+goarch, "qemu-system", "qemu-system-"+goarch+"-core"
	switch goarch {
	case "amd64":
		bin, deb, rpm = "qemu-system-x86_64", "qemu-system-x86", "qemu-system-x86-core"
	case "arm64":
		bin, deb, rpm = "qemu-system-aarch64", "qemu-system-arm", "qemu-system-aarch64-core"
	}
	switch manager {
	case "dnf":
		return bin, "sudo dnf install " + rpm + " qemu-img"
	case "apt-get":
		if goarch == "arm64" {
			return bin, "sudo apt-get install " + deb + " qemu-utils qemu-efi-aarch64 ipxe-qemu"
		}
		if goarch == "amd64" {
			return bin, "sudo apt-get install " + deb + " qemu-utils ovmf"
		}
		return bin, "sudo apt-get install " + deb + " qemu-utils"
	}
	return bin, "your distribution's QEMU package (with Nix, 'nix run github:sylvinus/agent-vm' brings its own)"
}

// WSLVersion is 2 or 1 under WSL, from the kernel release, 0 elsewhere.
func WSLVersion() int {
	b, err := os.ReadFile("/proc/sys/kernel/osrelease")
	if err != nil {
		return 0
	}
	return wslVersionFromRelease(string(b))
}

// wslVersionFromRelease tells WSL2 from WSL1 by the kernel's release string.
// WSL2 runs a "microsoft-standard" kernel; later builds append "-WSL2", but
// early and custom WSL2 kernels do not, so the suffix alone is not enough.
// WSL1's kernel is a Microsoft-suffixed Linux release such as
// "4.4.0-19041-Microsoft".
func wslVersionFromRelease(release string) int {
	rel := strings.ToLower(strings.TrimSpace(release))
	switch {
	case strings.Contains(rel, "wsl2"), strings.Contains(rel, "microsoft-standard"):
		return 2
	case strings.Contains(rel, "microsoft"):
		return 1
	}
	return 0
}

// The workbench recognizes these diagnostics without copying process output.
const (
	KVMMissing   = "/dev/kvm does not exist (KVM unavailable)"
	KVMDenied    = "/dev/kvm exists but you don't have read/write access"
	WSL1NoVMs    = "This looks like WSL1, which cannot run VMs"
	WSL2NoNested = "This looks like WSL2 without nested virtualization"
)

// LinuxQEMUInstallCommand returns only a command built for this host.
func LinuxQEMUInstallCommand() string {
	_, install := qemuBinary()
	if strings.HasPrefix(install, "sudo ") {
		return install
	}
	return ""
}

// LinuxPrereqs checks what Lima needs to run a QEMU VM on Linux, and says
// how to get it: without this, a failed start says only that it failed. True
// elsewhere.
func LinuxPrereqs(w io.Writer) bool {
	if runtime.GOOS != "linux" {
		return true
	}
	ok := true
	bin, install := qemuBinary()
	// Fedora packages qemu-img apart from the emulator, and Lima runs it on
	// the disk image.
	for _, b := range []string{bin, "qemu-img"} {
		if _, err := exec.LookPath(b); err != nil {
			fmt.Fprintf(w, "Error: Lima needs '%s' on PATH (not found).\n  Install with: %s\n", b, install)
			ok = false
		}
	}
	_, err := os.Stat("/dev/kvm")
	switch {
	case err != nil:
		fmt.Fprintln(w, "Error: "+KVMMissing+".")
		// Inside WSL the fix is on the Windows side: WSL1 can never run VMs,
		// and WSL2 needs the host to let KVM through.
		switch WSLVersion() {
		case 1:
			fmt.Fprintln(w, "  "+WSL1NoVMs+".\n  Upgrade the distribution to WSL2: wsl --set-version <distro> 2")
		case 2:
			fmt.Fprintln(w, "  "+WSL2NoNested+": KVM is not\n  passed through from the Windows host. Update WSL (wsl --update), add\n  [wsl2] nestedVirtualization=true to .wslconfig in the Windows user\n  profile, run wsl --shutdown, and ensure hardware virtualization is\n  enabled in Windows; then retry.")
		default:
			fmt.Fprintln(w, "  Hardware virtualization may be disabled in BIOS, or the kernel\n  lacks KVM support (nested virt in a guest VM, etc.).")
		}
		ok = false
	case !canReadWrite("/dev/kvm"):
		fmt.Fprintln(w, "Error: "+KVMDenied+".")
		if !inGroup("kvm") {
			fmt.Fprintln(w, "  Fix: sudo usermod -aG kvm \"$USER\"\n  Then log out and back in (or run 'newgrp kvm') so the new\n  group membership takes effect.")
		} else {
			fmt.Fprintln(w, "  You're already in the kvm group but /dev/kvm denies access.\n  Check ownership/mode: ls -l /dev/kvm")
		}
		ok = false
	}
	return ok
}

// canReadWrite: opening it, which /dev/kvm allows without doing anything.
func canReadWrite(p string) bool {
	f, err := os.OpenFile(p, os.O_RDWR, 0)
	if err != nil {
		return false
	}
	f.Close()
	return true
}

func inGroup(name string) bool {
	u, err := user.Current()
	if err != nil {
		return false
	}
	ids, _ := u.GroupIds()
	g, err := user.LookupGroup(name)
	return err == nil && slices.Contains(ids, g.Gid)
}

// Windows hypervisor preflight failures, printed by setup. The workbench
// recognizes them in the operation log, so keep these texts in sync there.
const (
	HypervisorPlatformMissing = "请启用 Windows Hypervisor Platform（Windows 虚拟机监控程序平台）并重启后再启动环境"
	HypervisorNotReady        = "Windows 虚拟化尚未就绪：请在固件中启用 CPU 虚拟化，启用 Windows Hypervisor Platform 并重启"
	HypervisorLaunchOff       = "Windows 虚拟化尚未就绪：本次启动的 hypervisorlaunchtype 为 Off，Windows 虚拟机监控程序没有运行"
	HypervisorLaunchUnchecked = "Windows 虚拟化尚未就绪：Windows 虚拟机监控程序没有运行，未能检查本次启动的 hypervisorlaunchtype"
	HypervisorLaunchHint      = "请在管理员终端运行只读命令 bcdedit /enum 查看当前启动项的 hypervisorlaunchtype；为 Off 时由管理员运行 bcdedit /set hypervisorlaunchtype auto，重启电脑后重新检测。Cage 不会修改启动设置。"
)

// whpCapability is the raw result of
// WHvGetCapability(WHvCapabilityCodeHypervisorPresent).
type whpCapability struct {
	found   bool
	result  uintptr
	written uint32
	present uint32
}

// hypervisorPreflight explains why WHPX is unavailable. A Windows feature can
// be enabled while the hypervisor still does not run, because the boot entry's
// hypervisorlaunchtype is Off; reading that setting from the boot store needs
// elevation, so this reads the options Windows recorded for the current boot.
// It has no build constraint so the decision is testable on every platform.
func hypervisorPreflight(c whpCapability, bootOptions func() (string, error)) error {
	if !c.found {
		return errors.New(HypervisorPlatformMissing)
	}
	raw := fmt.Sprintf("检测结果：WHvGetCapability HRESULT 0x%08X，written=%d，present=%d", uint32(c.result), c.written, c.present)
	if c.result != 0 || c.written != 4 {
		return fmt.Errorf("%s\n%s", HypervisorNotReady, raw)
	}
	if c.present != 0 {
		return nil
	}
	options, err := bootOptions()
	if err != nil {
		return fmt.Errorf("%s\n%s\n%s；读取本次启动选项失败：%v", HypervisorLaunchUnchecked, HypervisorLaunchHint, raw, err)
	}
	switch launch := bootLaunchType(options); launch {
	case "OFF":
		return fmt.Errorf("%s\n%s\n%s", HypervisorLaunchOff, HypervisorLaunchHint, raw)
	case "AUTO":
		// The boot asked for the hypervisor and it did not start: firmware
		// virtualization is the usual cause, not the boot setting.
		return fmt.Errorf("%s\n%s；本次启动的 hypervisorlaunchtype 为 Auto", HypervisorNotReady, raw)
	case "":
		return fmt.Errorf("%s\n%s\n%s；本次启动选项未包含 hypervisorlaunchtype", HypervisorLaunchUnchecked, HypervisorLaunchHint, raw)
	default:
		return fmt.Errorf("%s\n%s\n%s；本次启动的 hypervisorlaunchtype 为 %s", HypervisorLaunchUnchecked, HypervisorLaunchHint, raw, launch)
	}
}

// bootLaunchType reads HYPERVISORLAUNCHTYPE from SystemStartOptions, which
// describes the running boot; a changed setting applies only after a reboot.
func bootLaunchType(options string) string {
	for _, field := range strings.Fields(options) {
		if name, value, ok := strings.Cut(field, "="); ok && strings.EqualFold(name, "HYPERVISORLAUNCHTYPE") {
			return strings.ToUpper(value)
		}
	}
	return ""
}

// WindowsPrereqs checks for QEMU and queries the Windows Hypervisor Platform
// capability without elevation.
// winget's QEMU does not add itself to PATH:
// its default folder goes on PATH for this process. True elsewhere.
func WindowsPrereqs(out, w io.Writer) bool {
	if runtime.GOOS != "windows" {
		return true
	}
	if err := ConfigureWindowsRuntime(); err != nil {
		fmt.Fprintln(w, err)
		return false
	}
	if err := windowsHypervisorReady(); err != nil {
		fmt.Fprintln(w, err)
		return false
	}
	bin, _ := qemuBinary()
	_, imageErr := exec.LookPath("qemu-img")
	if _, err := exec.LookPath(bin); err == nil && imageErr == nil {
		return true
	}
	dir := os.Getenv("AGENT_VM_QEMU_DIR")
	if dir == "" {
		dir = `C:\Program Files\qemu`
	}
	if _, err := os.Stat(filepath.Join(dir, bin+".exe")); err == nil {
		if _, err := os.Stat(filepath.Join(dir, "qemu-img.exe")); err == nil {
			os.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			return true
		}
	}
	fmt.Fprintf(w, "Error: Lima needs '%s' on PATH (not found).\n  Install QEMU with: winget install -e --id SoftwareFreedomConservancy.QEMU\n  QEMU also needs the 'Windows Hypervisor Platform' Windows feature (see 'agent-vm doctor').\n", bin)
	return false
}

// WHPXOn is what an administrator runs, once, then reboots, for QEMU to use
// WHPX.
const WHPXOn = "DISM /Online /Enable-Feature /FeatureName:HypervisorPlatform /All"

// WindowsStartHint distinguishes an unavailable hypervisor from a QEMU
// initialization failure on a host where WHPX is already enabled.
func WindowsStartHint(w io.Writer, logs ...string) {
	if runtime.GOOS != "windows" {
		return
	}
	for _, l := range logs {
		if b, err := os.ReadFile(l); err == nil && strings.Contains(strings.ToLower(string(b)), "whpx") {
			if windowsHypervisorReady() == nil {
				fmt.Fprintln(w, "Windows Hypervisor Platform is enabled, but QEMU could not initialize WHPX. Check the original QEMU error and any custom QEMU arguments; Cage uses kernel-irqchip=off for WHPX compatibility.")
				return
			}
			fmt.Fprintf(w, `QEMU could not use the Windows hypervisor. It needs the "Windows Hypervisor
Platform" Windows feature, which an administrator turns on once, followed by
a reboot: in Windows Features, or from an administrator terminal:
  %s
On a managed laptop, that is a request to your IT department.
`, WHPXOn)
			return
		}
	}
}
