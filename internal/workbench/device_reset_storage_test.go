package workbench

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/vm"
	"github.com/lima-vm/lima/v2/pkg/guestidentity"
)

// moveTestStorage moves the profile's environment storage the way the
// settings page does (and a packaged Windows install does with CageData):
// profile/state becomes a directory junction or symlink.
func moveTestStorage(t *testing.T, s *Server) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(s.profile, "state", "lima"), 0700); err != nil {
		t.Fatal(err)
	}
	loc, err := cage.GetStorageLocation(s.profile)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cage.MoveStorage(context.Background(), s.profile, filepath.Join(t.TempDir(), "data"), loc, nil); err != nil {
		t.Fatal(err)
	}
	if loc, err = cage.GetStorageLocation(s.profile); err != nil || !loc.Custom {
		t.Fatalf("storage not moved: %+v, %v", loc, err)
	}
}

func TestDeviceResetResultIsSavedOnMovedStorage(t *testing.T) {
	s := testServer(t)
	moveTestStorage(t, s)
	if err := s.saveLastDeviceResetResult(&deviceResetResult{Mode: "rebuild", CompletedAt: 1}); err != nil {
		t.Fatalf("result not saved on moved storage: %v", err)
	}
	if got := s.loadLastDeviceResetResult(); got == nil || got.Mode != "rebuild" {
		t.Fatalf("saved result not readable: %+v", got)
	}
}

// The VM is reached with the Lima home cmd/cage uses. A plain
// profile/state/lima home makes Lima resolve the moved storage's link.
func TestDeviceResetFindsTheVMOnMovedStorage(t *testing.T) {
	s := testServer(t)
	moveTestStorage(t, s)
	name := cage.InstanceName(s.profile, s.environmentDir())
	dir := filepath.Join(s.profile, "state", "lima", name)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "lima.yaml"), []byte("vmType: qemu\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CAGE_LOGICAL_LIMA_HOME", "unchanged")
	var home, logical string
	err := s.withEnvironmentLima(func(*vm.Lima) error {
		home, logical = os.Getenv("LIMA_HOME"), os.Getenv("CAGE_LOGICAL_LIMA_HOME")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	want, err := cage.ProfileLimaHome(s.profile, true)
	if err != nil {
		t.Fatal(err)
	}
	if home != want || logical != want {
		t.Fatalf("Lima home %q (logical %q), cmd/cage uses %q", home, logical, want)
	}
	if got := os.Getenv("CAGE_LOGICAL_LIMA_HOME"); got != "unchanged" {
		t.Fatalf("CAGE_LOGICAL_LIMA_HOME left as %q", got)
	}
	err = s.withEnvironmentLima(func(l *vm.Lima) error {
		_, err := l.Get(context.Background(), name)
		return err
	})
	if err != nil {
		t.Fatalf("VM not found on moved storage: %v", err)
	}
}

// When the VM identity cannot be read, quick reset stops before it touches
// the guest; otherwise the data is archived and the identity write fails.
func TestQuickDeviceResetStopsWhenTheIdentityIsUnreadable(t *testing.T) {
	s := testServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.lifeContext, s.lifeCancel = ctx, cancel
	s.deviceReset.currentLima = func(context.Context, string) (vm.IdentityInfo, error) {
		return vm.IdentityInfo{}, vm.ErrNotFound
	}
	s.deviceReset.rotateLima = func(context.Context, string, *guestidentity.Identity) (*guestidentity.Identity, bool, error) {
		t.Fatal("identity written after a failed read")
		return nil, false, nil
	}
	s.deviceReset.stopEnv = func() error { t.Fatal("environment stopped after a failed read"); return nil }
	s.deviceReset.runGuestReset = func(context.Context, map[string]any) ([]byte, error) {
		t.Fatal("guest touched after a failed read")
		return nil, nil
	}
	if err := s.executeQuickDeviceReset([]string{"claude_code"}, false); !errors.Is(err, vm.ErrNotFound) {
		t.Fatalf("quick reset error = %v", err)
	}
}
