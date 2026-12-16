package guestos

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/Lee-xeo/Claude-Cage/internal/vm"
	"github.com/lima-vm/lima/v2/pkg/limatype"
)

// linuxInspection reports the local Debian workbench prerequisites of a Linux
// host. check is the QEMU and KVM preflight, which writes its reasons when it
// fails. The Debian guest boots with UEFI, so firmware resolves the UEFI code
// image exactly as the bundled Lima will when it starts the VM; QEMU and KVM
// without readable firmware cannot run it. It has no build constraint so the
// decision is testable on every platform.
func linuxInspection(goarch string, check func(io.Writer) bool, firmware func(limatype.Arch) (string, error)) Inspection {
	r := Inspection{Guest: Debian13, WorkbenchSupport: "supported"}
	if goarch != "amd64" && goarch != "arm64" {
		r.WorkbenchSupport = "unsupported-host"
		r.Detail = "Linux 本机工作台需要 x86_64 或 ARM64 主机。"
		return r
	}
	arch := limatype.NewArch(goarch)
	override := "QEMU_SYSTEM_" + strings.ToUpper(arch)
	var details bytes.Buffer
	r.HostCheckPassed = check(&details)
	path, err := firmware(arch)
	switch {
	case err == nil:
	case errors.Is(err, vm.ErrQEMUNotFound) && !r.HostCheckPassed && os.Getenv(override) == "":
		// QEMU itself is missing, which check has already explained.
	case errors.Is(err, vm.ErrQEMUNotFound):
		fmt.Fprintf(&details, "Error: Lima 找不到要运行的 QEMU：%v\n  检查 %s 指向的程序是否存在且可执行。\n", err, override)
		r.HostCheckPassed = false
	default:
		family, deb := "OVMF", "ovmf"
		if arch == limatype.AARCH64 {
			family, deb = "AAVMF", "qemu-efi-aarch64"
		}
		fmt.Fprintf(&details, "Error: 没有可读取的 %s UEFI 固件（%s），Debian 环境以 UEFI 启动，无法运行。\n"+
			"  Debian/Ubuntu 安装：sudo apt install %s\n"+
			"  其他发行版安装对应的 %s（edk2）固件包；自定义 QEMU 可将 edk2-%s-code.fd 放在其安装前缀的 share/qemu/ 或 ~/.local/share/qemu/ 下。\n"+
			"  详情：%v\n", arch, family, deb, family, arch, err)
		r.HostCheckPassed = false
	}
	r.Detail = strings.TrimSpace(details.String())
	if r.HostCheckPassed {
		r.Detail = "已检测到 Debian 工作台所需的 Linux 虚拟化组件与 UEFI 固件（" + path + "）。"
	}
	return r
}
