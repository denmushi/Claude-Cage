package host

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// HideCommandWindow prevents a background console child from opening a terminal.
func HideCommandWindow(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_NO_WINDOW
}

// ConfigureWindowsRuntime uses only the runtime shipped next to cage.exe.
// The install does not modify the user's system PATH or SSH configuration.
func ConfigureWindowsRuntime() error {
	// These describe an OpenSSH ancestor's private descriptors. Forwarding
	// them through a non-OpenSSH process corrupts a new SSH client's pipes.
	for _, name := range []string{"OPENSSH_STDIO_MODE", "c28fc6f98a2c44abbbd89d6a3037d0d9_POSIX_FD_STATE"} {
		os.Unsetenv(name)
	}
	version := windows.RtlGetVersion()
	var minimumBuild uint32
	var expectedMachine uint16
	switch runtime.GOARCH {
	case "amd64":
		minimumBuild, expectedMachine = 19045, 0x8664
	case "arm64":
		minimumBuild, expectedMachine = 26100, 0xAA64
	default:
		return fmt.Errorf("Cage 需要原生 x64 或 ARM64 Windows")
	}
	if version.MajorVersion < 10 || version.BuildNumber < minimumBuild {
		return fmt.Errorf("Cage Windows %s 版本需要 Windows 内部版本 %d 或更高版本", runtime.GOARCH, minimumBuild)
	}
	var processMachine, nativeMachine uint16
	if err := windows.IsWow64Process2(windows.CurrentProcess(), &processMachine, &nativeMachine); err != nil || nativeMachine != expectedMachine {
		return fmt.Errorf("Cage Windows %s 版本需要相同架构的原生 Windows", runtime.GOARCH)
	}
	if err := os.Setenv("PATHEXT", normalizePathExt(os.Getenv("PATHEXT"))); err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	base := filepath.Join(filepath.Dir(exe), "runtime")
	paths := []string{}
	for _, item := range []struct{ dir, exe string }{{"qemu", WindowsQEMUExecutable()}, {"openssh", "ssh.exe"}} {
		dir := filepath.Join(base, item.dir)
		if st, err := os.Stat(filepath.Join(dir, item.exe)); err == nil && st.Mode().IsRegular() {
			paths = append(paths, dir)
			if item.dir == "qemu" {
				os.Setenv("AGENT_VM_QEMU_DIR", dir)
			} else {
				// Shellwords parses this override; forward slashes preserve paths
				// with spaces without interpreting Windows backslashes as escapes.
				os.Setenv("SSH", "'"+strings.ReplaceAll(filepath.ToSlash(filepath.Join(dir, "ssh.exe")), "'", "'\\''")+"'")
			}
		}
	}
	if len(paths) > 0 {
		paths = append(paths, os.Getenv("PATH"))
		return os.Setenv("PATH", strings.Join(paths, string(os.PathListSeparator)))
	}
	return nil
}

// WindowsQEMUExecutable is the bundled system emulator for the native host.
func WindowsQEMUExecutable() string {
	if runtime.GOARCH == "arm64" {
		return "qemu-system-aarch64.exe"
	}
	return "qemu-system-x86_64.exe"
}

// These queries do not require elevation and perform no changes.
// The desktop installer can offer the Windows Features screen separately.
func windowsHypervisorReady() error {
	proc := windows.NewLazySystemDLL("WinHvPlatform.dll").NewProc("WHvGetCapability")
	if err := proc.Find(); err != nil {
		return hypervisorPreflight(whpCapability{}, currentBootOptions)
	}
	var present, written uint32
	result, _, _ := proc.Call(0, uintptr(unsafe.Pointer(&present)), unsafe.Sizeof(present), uintptr(unsafe.Pointer(&written)))
	return hypervisorPreflight(whpCapability{found: true, result: result, written: written, present: present}, currentBootOptions)
}

// currentBootOptions is what the loader recorded for the running boot,
// readable by a standard user, unlike the boot configuration store.
func currentBootOptions() (string, error) {
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Control`, registry.QUERY_VALUE)
	if err != nil {
		return "", err
	}
	defer key.Close()
	options, _, err := key.GetStringValue("SystemStartOptions")
	return options, err
}

// SystemTool leaves paths unchanged. Windows never uses Unix system profiles.
func SystemTool(primary string) string { return primary }
