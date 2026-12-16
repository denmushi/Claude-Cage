package workbench

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/host"
	"golang.org/x/sys/windows"
)

// A launcher can still be reading the previous control.json via os.ReadFile
// when the new controller acquires control.lock. Go readers on Windows deny
// deletion for the lifetime of their file handle.
func TestControllerRetiresStaleRecordAfterReaderCloses(t *testing.T) {
	profile := t.TempDir()
	path := filepath.Join(profile, "control.json")
	if err := writePrivate(path, controlFile{PID: os.Getpid(), Port: controllerFirstPort}); err != nil {
		t.Fatal(err)
	}
	reader, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if err := os.Remove(path); !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		t.Fatalf("expected a live reader to prevent removal, got %v", err)
	}
	closeReader := time.AfterFunc(100*time.Millisecond, func() { reader.Close() })
	defer closeReader.Stop()
	if err := removeStaleControlRecord(profile); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("stale record remains: %v", err)
	}
}

func TestDesktopLocalAdministratorOwnedLock(t *testing.T) {
	if !windows.GetCurrentProcessToken().IsElevated() {
		t.Skip("requires an elevated Windows token")
	}
	for _, held := range []bool{false, true} {
		name := "idle"
		if held {
			name = "live"
		}
		t.Run(name, func(t *testing.T) {
			profile := t.TempDir()
			if err := host.EnsurePrivateDir(profile); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(profile, "control.lock")
			lock, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Close()
			admin, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
			if err != nil {
				t.Fatal(err)
			}
			if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION, admin, nil, nil, nil); err != nil {
				t.Fatal(err)
			}
			if err := host.CheckPrivateFile(path); err == nil {
				t.Fatal("fixture is not an old group-owned lock")
			}
			if held {
				if err := lockController(lock); err != nil {
					t.Fatal(err)
				}
				defer unlockController(lock)
			}
			exe, _ := os.Executable()
			st, err := NewDesktopLocalController(filepath.Join(profile, "config.json"), exe).Status(context.Background())
			if err != nil || st.ServiceRunning != held || st.Known == held {
				t.Fatalf("lock ownership confused with liveness: %+v %v", st, err)
			}
			if !held {
				if err := host.CheckPrivateFile(path); err != nil {
					t.Fatalf("idle lock was not migrated to private current-user ownership: %v", err)
				}
			}
		})
	}
}
