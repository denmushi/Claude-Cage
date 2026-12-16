package guestos

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/vm"
)

func TestLinuxInspectionRequiresUEFIFirmware(t *testing.T) {
	t.Setenv("QEMU_SYSTEM_X86_64", "")
	pass := func(io.Writer) bool { return true }
	noKVM := func(w io.Writer) bool {
		fmt.Fprintln(w, "Error: /dev/kvm does not exist (KVM unavailable).")
		return false
	}
	noQEMU := func(w io.Writer) bool {
		fmt.Fprintln(w, "Error: Lima needs 'qemu-system-x86_64' on PATH (not found).")
		return false
	}
	const ovmf = "/usr/share/OVMF/OVMF_CODE_4M.fd"
	found := func(string) (string, error) { return ovmf, nil }
	missing := func(string) (string, error) {
		return "", errors.New(`could not find readable firmware for "x86_64"`)
	}
	qemuMissing := func(string) (string, error) {
		return "", fmt.Errorf("%w: %w", vm.ErrQEMUNotFound, errors.New(`exec: "/opt/qemu/bin/qemu-system-x86_64": stat: no such file or directory`))
	}

	// QEMU and KVM are usable, but every OVMF file is missing or unreadable.
	r := linuxInspection("amd64", pass, missing)
	if r.HostCheckPassed || r.WorkbenchSupport != "supported" || !strings.Contains(r.Detail, "sudo apt install ovmf") || !strings.Contains(r.Detail, "could not find readable firmware") {
		t.Fatalf("QEMU and KVM without firmware: %+v", r)
	}

	r = linuxInspection("amd64", pass, found)
	if !r.HostCheckPassed || r.Guest != Debian13 || r.WorkbenchSupport != "supported" || !strings.Contains(r.Detail, ovmf) {
		t.Fatalf("QEMU, KVM and firmware: %+v", r)
	}

	// Every missing prerequisite is reported, not only the first.
	r = linuxInspection("amd64", noKVM, missing)
	if r.HostCheckPassed || !strings.Contains(r.Detail, "/dev/kvm") || !strings.Contains(r.Detail, "apt install ovmf") {
		t.Fatalf("no KVM and no firmware: %+v", r)
	}

	// Without QEMU no firmware was looked for: the QEMU hint alone stands.
	r = linuxInspection("amd64", noQEMU, qemuMissing)
	if r.HostCheckPassed || !strings.Contains(r.Detail, "qemu-system-x86_64") || strings.Contains(r.Detail, "ovmf") || strings.Contains(r.Detail, "QEMU_SYSTEM_X86_64") {
		t.Fatalf("no QEMU: %+v", r)
	}
	// A QEMU on PATH does not help when Lima is told to run another one.
	r = linuxInspection("amd64", pass, qemuMissing)
	if r.HostCheckPassed || !strings.Contains(r.Detail, "QEMU_SYSTEM_X86_64") {
		t.Fatalf("custom QEMU missing: %+v", r)
	}

	t.Setenv("QEMU_SYSTEM_X86_64", "/opt/missing/bin/qemu-system-x86_64")
	r = linuxInspection("amd64", noKVM, qemuMissing)
	if r.HostCheckPassed || !strings.Contains(r.Detail, "/dev/kvm") || !strings.Contains(r.Detail, "QEMU_SYSTEM_X86_64") {
		t.Fatalf("missing KVM and invalid QEMU override: %+v", r)
	}

	unused := func(io.Writer) bool { t.Fatal("host preflight must not run on an unsupported host"); return false }
	unusedFirmware := func(string) (string, error) {
		t.Fatal("firmware must not be resolved on an unsupported host")
		return "", nil
	}
	if r := linuxInspection("riscv64", unused, unusedFirmware); r.WorkbenchSupport != "unsupported-host" || r.HostCheckPassed {
		t.Fatalf("unsupported Linux architecture: %+v", r)
	}
}

func TestLinuxARM64Inspection(t *testing.T) {
	pass := func(io.Writer) bool { return true }
	missing := func(string) (string, error) { return "", errors.New("missing firmware") }
	if r := linuxInspection("arm64", pass, missing); r.WorkbenchSupport != "supported" || r.HostCheckPassed || !strings.Contains(r.Detail, "sudo apt install qemu-efi-aarch64") {
		t.Fatalf("missing ARM64 firmware: %+v", r)
	}
	t.Setenv("QEMU_SYSTEM_AARCH64", "/opt/missing/qemu-system-aarch64")
	preflight := func(w io.Writer) bool {
		fmt.Fprintln(w, "KVM unavailable")
		return false
	}
	qemuMissing := func(string) (string, error) { return "", vm.ErrQEMUNotFound }
	if r := linuxInspection("arm64", preflight, qemuMissing); r.HostCheckPassed || !strings.Contains(r.Detail, "KVM unavailable") || !strings.Contains(r.Detail, "QEMU_SYSTEM_AARCH64") {
		t.Fatalf("missing KVM and ARM64 QEMU override: %+v", r)
	}
}
