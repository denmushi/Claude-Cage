//go:build !windows

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/host"
)

func TestInstallTerminalCommandPreservesUserShellAndExistingCommand(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SHELL", "/bin/bash")
	t.Setenv("PATH", t.TempDir())
	profile := filepath.Join(home, ".profile")
	const existing = "export PROJECT_SETTING=active\n"
	if err := os.WriteFile(profile, []byte(existing), 0600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if code := installTerminalCommand(); code != 0 {
			t.Fatal(code)
		}
	}
	contents, err := os.ReadFile(profile)
	if err != nil || !strings.HasPrefix(string(contents), existing) || strings.Count(string(contents), ".local/bin") != 1 {
		t.Fatalf("shell profile: %s %v", contents, err)
	}
	if _, err := os.Stat(filepath.Join(home, ".bash_profile")); !os.IsNotExist(err) {
		t.Fatal("installed a new profile shadowing the user's .profile")
	}
	link := filepath.Join(home, ".local", "bin", "cage")
	target, err := filepath.EvalSymlinks(link)
	exe, _ := os.Executable()
	real, _ := filepath.EvalSymlinks(exe)
	if err != nil || target != real {
		t.Fatalf("link %q %v", target, err)
	}
	t.Setenv("PATH", filepath.Dir(link))
	if code := installTerminalCommand(); code != 0 {
		t.Fatal(code)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(link, []byte("existing executable"), 0700); err != nil {
		t.Fatal(err)
	}
	if code := installTerminalCommand(); code == 0 {
		t.Fatal("claimed an existing command")
	}
	if got, err := os.ReadFile(link); err != nil || string(got) != "existing executable" {
		t.Fatal("existing executable changed")
	}
}

// #1568: after the app moves, the old link points at a program that no longer exists.
func TestInstallTerminalCommandReplacesLinkToRemovedApp(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SHELL", "/bin/sh")
	bin := filepath.Join(home, ".local", "bin")
	t.Setenv("PATH", bin)
	if err := os.MkdirAll(bin, 0755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(bin, "cage")
	if err := os.Symlink(filepath.Join(home, "removed", "Cage.app", "Contents", "Resources", "cage"), link); err != nil {
		t.Fatal(err)
	}
	if code := installTerminalCommand(); code != 0 {
		t.Fatal(code)
	}
	exe, _ := os.Executable()
	real, _ := filepath.EvalSymlinks(exe)
	if target, err := filepath.EvalSymlinks(link); err != nil || target != real {
		t.Fatalf("link %q %v", target, err)
	}
	entries, err := os.ReadDir(bin)
	if err != nil || len(entries) != 1 {
		t.Fatalf("left extra files beside the command: %v %v", entries, err)
	}
}

// A detached controller must keep the app path even if the user later
// removes or replaces the install-cli link (#1202, #1537).
func TestInstalledAliasResolvesToAppForDetachedCommands(t *testing.T) {
	if want := os.Getenv("CAGE_TEST_APP_BINARY"); want != "" {
		if got, err := host.Executable(); err != nil || got != want {
			t.Fatalf("detached executable = %q, %v, want %q", got, err, want)
		}
		return
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SHELL", "/bin/bash")
	t.Setenv("PATH", t.TempDir())
	if code := installTerminalCommand(); code != 0 {
		t.Fatal(code)
	}
	link := filepath.Join(home, ".local", "bin", "cage")
	target, err := filepath.EvalSymlinks(link)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(link, "-test.run=^TestInstalledAliasResolvesToAppForDetachedCommands$")
	cmd.Env = append(os.Environ(), "CAGE_TEST_APP_BINARY="+target)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("installed alias: %v: %s", err, out)
	}
}
