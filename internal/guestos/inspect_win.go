package guestos

import (
	"bytes"
	"io"
	"strings"
)

// Minimum OS builds for the Windows Hypervisor Platform backend.
const (
	windowsMinimumBuild      = 19045
	windowsARM64MinimumBuild = 26100
)

// windowsInspection reports the Debian workbench prerequisites of a Windows
// host. check runs the host preflight and writes its reason when it fails.
// It has no build constraint so the decision is testable on every platform.
func windowsInspection(goarch string, build uint32, check func(io.Writer) bool) Inspection {
	r := Inspection{Guest: Debian13, WorkbenchSupport: "supported"}
	if goarch != "amd64" && goarch != "arm64" {
		r.WorkbenchSupport = "unsupported-host"
		r.Detail = "Debian 工作台需要原生 x64 或 ARM64 Windows。"
		return r
	}
	if goarch == "arm64" && build < windowsARM64MinimumBuild {
		r.WorkbenchSupport = "unsupported-host"
		r.Detail = "ARM64 Debian 工作台需要安装了 Windows Hypervisor Platform 更新的 Windows 11 24H2 或更高版本。"
		return r
	}
	if build < windowsMinimumBuild {
		r.WorkbenchSupport = "unsupported-host"
		r.Detail = "Debian 工作台需要 64 位 Windows 10 22H2（19045）或 Windows 11。"
		return r
	}
	var details bytes.Buffer
	r.HostCheckPassed = check(&details)
	r.Detail = strings.TrimSpace(details.String())
	if r.HostCheckPassed {
		r.Detail = "已检测到 Debian 工作台所需的 Windows Hypervisor Platform 与随附 QEMU。"
	} else if r.Detail == "" {
		r.Detail = "Windows 主机检查未通过，请运行 cage agent doctor 查看原因。"
	}
	return r
}
