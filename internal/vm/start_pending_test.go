package vm

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/lima-vm/lima/v2/pkg/limatype/filenames"
	"github.com/lima-vm/lima/v2/pkg/store"
)

func TestPendingLaunchProtectsInstance(t *testing.T) {
	home := t.TempDir()
	t.Setenv("LIMA_HOME", home)
	dir := filepath.Join(home, "pending")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	const config = "vmType: qemu\nimages:\n- location: /test-image\n"
	path := filepath.Join(dir, filenames.LimaYAML)
	if err := os.WriteFile(path, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordHostAgentLaunch(dir, os.Getpid()); err != nil {
		t.Fatal(err)
	}
	l := &Lima{}
	inst, err := l.inspect(t.Context(), "pending")
	if err != nil {
		t.Fatal(err)
	}
	if inst.HostAgentPID != 0 || !errors.Is(pendingHostAgent(inst), ErrStartPending) {
		t.Fatalf("launch record must block another start without authorizing a signal: %+v", inst)
	}
	for _, tc := range []struct {
		op  string
		run func() error
	}{
		{"edit", func() error { return l.Edit(t.Context(), "pending", Settings{CPUs: 2}) }},
		{"stop", func() error { return l.Stop(t.Context(), "pending") }},
		{"delete", func() error { return l.Delete(t.Context(), "pending") }},
	} {
		if err := tc.run(); !errors.Is(err, ErrStartPending) {
			t.Fatalf("%s did not preserve pending launch: %v", tc.op, err)
		}
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != config {
		t.Fatalf("instance config after edit, stop and delete: %q, %v", got, err)
	}
	// A recycled PID cannot hold the instance in a pending state.
	if err := os.WriteFile(filepath.Join(dir, filenames.HostAgentStartingPID), fmt.Appendf(nil, "%d other-process-creation-time\n", os.Getpid()), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := l.Edit(t.Context(), "pending", Settings{}); err != nil {
		t.Fatalf("edit after previous process exited: %v", err)
	}

}
