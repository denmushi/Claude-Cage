package guestos

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/vm"
)

// The real resolution, through a custom QEMU named by QEMU_SYSTEM_<ARCH> as
// the runtime entry points support. Nothing is written outside the test's
// temporary directory and no KVM is needed.
func TestLinuxInspectionUsesFirmwareOfCustomQEMU(t *testing.T) {
	for _, tc := range []struct{ goarch, qemuArch string }{{"amd64", "x86_64"}, {"arm64", "aarch64"}} {
		t.Run(tc.goarch, func(t *testing.T) {
			override := "QEMU_SYSTEM_" + strings.ToUpper(tc.qemuArch)
			root := t.TempDir()
			t.Setenv("HOME", filepath.Join(root, "home"))
			exe := filepath.Join(root, "qemu", "bin", "qemu-system-"+tc.qemuArch)
			if err := os.MkdirAll(filepath.Dir(exe), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(exe, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv(override, exe)
			firmware := filepath.Join(root, "qemu", "share", "qemu", "edk2-"+tc.qemuArch+"-code.fd")
			if err := os.MkdirAll(filepath.Dir(firmware), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(firmware, []byte("firmware"), 0o600); err != nil {
				t.Fatal(err)
			}
			pass := func(io.Writer) bool { return true }
			r := linuxInspection(tc.goarch, pass, vm.UEFIFirmware)
			if !r.HostCheckPassed || !strings.Contains(r.Detail, firmware) {
				t.Fatalf("custom QEMU with its firmware: %+v", r)
			}

			t.Setenv(override, filepath.Join(root, "missing", "qemu-system-"+tc.qemuArch))
			if _, err := vm.UEFIFirmware(tc.qemuArch); !errors.Is(err, vm.ErrQEMUNotFound) {
				t.Fatalf("missing custom QEMU: %v", err)
			}
			if r := linuxInspection(tc.goarch, pass, vm.UEFIFirmware); r.HostCheckPassed {
				t.Fatalf("passed with a missing custom QEMU: %+v", r)
			}
		})
	}
}
