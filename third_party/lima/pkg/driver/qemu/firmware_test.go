// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package qemu

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/lima-vm/lima/v2/pkg/limatype"
)

func TestWindowsFirmwareArgument(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "测试安装, Cage", "share")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	const name = "edk2-x86_64-code.fd"
	path := filepath.Join(dir, name)
	arg, cwd := windowsFirmwareArgument(path)
	if arg != name || cwd != dir {
		t.Fatalf("got argument %q and working directory %q", arg, cwd)
	}
	// Replacing the packaged firmware must also replace what QEMU reads.
	for _, revision := range []string{"first release", "updated release"} {
		if err := os.WriteFile(path, []byte(revision), 0o600); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(cwd, arg))
		if err != nil || string(data) != revision {
			t.Fatalf("reading %q: got %q, %v", revision, data, err)
		}
	}
}

// firmwareFixture isolates the home directory and gives a QEMU prefix with
// nothing installed in it.
func firmwareFixture(t *testing.T) (root, qemuExe string) {
	t.Helper()
	root = t.TempDir()
	t.Setenv("HOME", filepath.Join(root, "home"))
	t.Setenv("USERPROFILE", filepath.Join(root, "home"))
	return root, filepath.Join(root, "prefix", "bin", "qemu-system-x86_64")
}

func writeFirmware(t *testing.T, path, data string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestFindFirmwareFailsWithoutFirmware(t *testing.T) {
	root, exe := firmwareFixture(t)
	missing := filepath.Join(root, "usr", "share", "OVMF", "OVMF_CODE_4M.fd")
	got, err := findFirmware(exe, limatype.X8664, []string{missing})
	if err == nil {
		t.Fatalf("accepted firmware %q although none exists", got)
	}
	if runtime.GOOS == "linux" && !strings.Contains(err.Error(), "apt install ovmf") {
		t.Fatalf("error does not say how to install OVMF: %v", err)
	}
}

func TestFindFirmwareRejectsEmptyQEMUCommand(t *testing.T) {
	for _, value := range []string{"  \t ", `""`} {
		t.Setenv("QEMU_SYSTEM_X86_64", value)
		if _, _, err := Exe(limatype.X8664); err == nil || !strings.Contains(err.Error(), "QEMU_SYSTEM_X86_64") {
			t.Fatalf("QEMU override %q: %v", value, err)
		}
	}
}

func TestFindFirmwareSkipsUnusableFiles(t *testing.T) {
	root, exe := firmwareFixture(t)
	share := filepath.Join(root, "usr", "share")
	empty := writeFirmware(t, filepath.Join(share, "empty", "OVMF_CODE.fd"), "")
	dir := filepath.Join(share, "dir", "OVMF_CODE.fd")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	valid := writeFirmware(t, filepath.Join(share, "OVMF", "OVMF_CODE_4M.fd"), "firmware")
	candidates := []string{empty, dir, valid}
	// Permission bits do not restrict root or Windows.
	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		hidden := writeFirmware(t, filepath.Join(share, "hidden", "OVMF_CODE.fd"), "firmware")
		if err := os.Chmod(hidden, 0); err != nil {
			t.Fatal(err)
		}
		candidates = append([]string{hidden}, candidates...)
		if got, err := findFirmware(exe, limatype.X8664, []string{hidden}); err == nil {
			t.Fatalf("accepted unreadable firmware %q", got)
		}
	}
	got, err := findFirmware(exe, limatype.X8664, candidates)
	if err != nil || got != valid {
		t.Fatalf("selected %q instead of %q: %v", got, valid, err)
	}
}

func TestFindFirmwarePrefersQEMUAndUserCopies(t *testing.T) {
	root, exe := firmwareFixture(t)
	distro := writeFirmware(t, filepath.Join(root, "usr", "share", "OVMF", "OVMF_CODE_4M.fd"), "distro")
	bundled := writeFirmware(t, filepath.Join(root, "prefix", "share", "qemu", "edk2-x86_64-code.fd"), "qemu")
	got, err := findFirmware(exe, limatype.X8664, []string{distro})
	if err != nil || got != bundled {
		t.Fatalf("selected %q instead of the firmware beside QEMU %q: %v", got, bundled, err)
	}
	user := writeFirmware(t, filepath.Join(root, "home", ".local", "share", "qemu", "edk2-x86_64-code.fd"), "user")
	got, err = findFirmware(exe, limatype.X8664, []string{distro})
	if err != nil || got != user {
		t.Fatalf("selected %q instead of the user's firmware %q: %v", got, user, err)
	}
}

func TestWindowsPackagedFirmwareBeatsOldUserCopy(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows QEMU distribution layout")
	}
	root := t.TempDir()
	home := filepath.Join(root, "用户")
	t.Setenv("USERPROFILE", home)
	binDir := filepath.Join(root, "安装目录", "qemu")
	const name = "edk2-x86_64-code.fd"
	bundled := filepath.Join(binDir, "share", name)
	for _, path := range []string{filepath.Join(home, ".local", "share", "qemu", name), bundled} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(path), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := getFirmware(filepath.Join(binDir, "qemu-system-x86_64.exe"), limatype.X8664)
	if err != nil || got != bundled {
		t.Fatalf("selected %q instead of the packaged %q: %v", got, bundled, err)
	}

	if err := os.Truncate(bundled, 0); err != nil {
		t.Fatal(err)
	}
	if got, err := getFirmware(filepath.Join(binDir, "qemu-system-x86_64.exe"), limatype.X8664); err == nil || got != "" {
		t.Fatalf("accepted damaged packaged firmware or substituted an old copy: %q, %v", got, err)
	}
}
