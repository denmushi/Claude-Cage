package managedproxy

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

// #1439: a record written from another install directory must not block the
// start from this one once its process is gone. A core still running from
// that directory is left alone and its record kept.
func TestStopWindowsCoreForgetsExitedCoreFromOtherInstall(t *testing.T) {
	if _, err := CorePath(); err != nil {
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		core := filepath.Join(filepath.Dir(exe), "mihomo.exe")
		if err := os.WriteFile(core, []byte("placeholder"), 0700); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Remove(core) })
	}
	other := filepath.Join(t.TempDir(), "resources", "mihomo.exe")
	for name, pid := range map[string]uint32{"same user": uint32(os.Getpid()), "system": 4} {
		t.Run(name, func(t *testing.T) {
			profile := t.TempDir()
			b, _ := json.Marshal(windowsCoreRecord{PID: pid, Executable: other, Created: 1})
			if err := Write(windowsCoreRecordPath(profile), b); err != nil {
				t.Fatal(err)
			}
			if err := stopWindowsCore(profile); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Lstat(windowsCoreRecordPath(profile)); !os.IsNotExist(err) {
				t.Fatal("stale core record was kept")
			}
		})
	}
	t.Run("still running", func(t *testing.T) {
		ping, err := exec.LookPath("ping.exe")
		if err != nil {
			t.Skip("ping.exe unavailable")
		}
		cmd := exec.Command(ping, "-n", "60", "127.0.0.1")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
		handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, uint32(cmd.Process.Pid))
		if err != nil {
			t.Fatal(err)
		}
		defer windows.CloseHandle(handle)
		image, created, err := identifyCore(handle)
		if err != nil {
			t.Fatal(err)
		}
		profile := t.TempDir()
		b, _ := json.Marshal(windowsCoreRecord{PID: uint32(cmd.Process.Pid), Executable: image, Created: created})
		if err := Write(windowsCoreRecordPath(profile), b); err != nil {
			t.Fatal(err)
		}
		if err := stopWindowsCore(profile); !errors.Is(err, errCoreFromOtherInstall) {
			t.Fatalf("a core running from another install: %v", err)
		}
		if state, err := windows.WaitForSingleObject(handle, 0); err != nil || state == windows.WAIT_OBJECT_0 {
			t.Fatal("stopped a core that belongs to another install", err)
		}
		if _, err := os.Lstat(windowsCoreRecordPath(profile)); err != nil {
			t.Fatal("dropped the record of a running core", err)
		}
	})
}

// A PID reused after a reboot must neither be terminated nor block startup.
func TestStopWindowsCoreForgetsReusedPID(t *testing.T) {
	// Any file in the core's place will do. A real core put beside the test
	// binary is left as it is: the other tests run it.
	core, err := CorePath()
	if err != nil {
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		core = filepath.Join(filepath.Dir(exe), "mihomo.exe")
		if err := os.WriteFile(core, []byte("placeholder"), 0700); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Remove(core) })
	}
	for name, pid := range map[string]uint32{"same user": uint32(os.Getpid()), "system": 4} {
		t.Run(name, func(t *testing.T) {
			profile := t.TempDir()
			b, _ := json.Marshal(windowsCoreRecord{PID: pid, Executable: core, Created: 1})
			if err := Write(windowsCoreRecordPath(profile), b); err != nil {
				t.Fatal(err)
			}
			if err := stopWindowsCore(profile); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Lstat(windowsCoreRecordPath(profile)); !os.IsNotExist(err) {
				t.Fatal("stale core record was kept")
			}
		})
	}
}
