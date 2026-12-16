//go:build !windows

package host

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSystemToolPrefersStandardPathAndOnlyUsesTrustedProfile(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	owner := uint32(os.Geteuid())
	profile := filepath.Join(root, "run/current-system/sw/bin")
	store := filepath.Join(root, "nix/store/coreutils/bin")
	project := filepath.Join(root, "project")
	for _, dir := range []string{profile, store, project} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", project)
	for _, name := range []string{"pwd", "systemd-inhibit", "sh"} {
		t.Run(name, func(t *testing.T) {
			primary := filepath.Join(root, name)
			real := filepath.Join(store, name)
			for _, cmd := range []string{real, filepath.Join(project, name)} {
				if err := os.WriteFile(cmd, []byte("#!/bin/sh\n"), 0755); err != nil {
					t.Fatal(err)
				}
			}
			if got := systemTool(primary, owner, profile); got != primary {
				t.Fatalf("unexpected PATH lookup %q", got)
			}
			if err := os.Symlink(real, filepath.Join(profile, name)); err != nil {
				t.Fatal(err)
			}
			if got := systemTool(primary, owner, profile); got != real {
				t.Fatalf("non-FHS tool = %q, want %q", got, real)
			}
			if got := systemTool(primary, owner+1, profile); got != primary {
				t.Fatalf("untrusted owner %q", got)
			}
			if err := os.WriteFile(primary, []byte("#!/bin/sh\n"), 0755); err != nil {
				t.Fatal(err)
			}
			if got := systemTool(primary, owner, profile); got != primary {
				t.Fatalf("overrode default with %q", got)
			}
		})
	}
}
