package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The node's folder from earlier versions is copied to its new name once,
// checked, and kept; later starts use the copy.
func TestStateFolderIsCopiedOnceAndKept(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	former := filepath.Join(home, ".config", "cage-tailnet")
	files := map[string]string{"tailscaled.state": "identity", "settings.json": `{"enabled":true}`, filepath.Join("certs", "host.key"): "ssh-key"}
	for name, content := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(former, name)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(former, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	current := filepath.Join(home, ".config", "tailnet")
	dir, release, err := lockNodeData(home)
	if err != nil {
		t.Fatal(err)
	}
	release()
	if dir != current {
		t.Fatalf("folder %s, want %s", dir, current)
	}
	for name, content := range files {
		copied, err := os.ReadFile(filepath.Join(current, name))
		if err != nil || string(copied) != content {
			t.Fatalf("%s: %q %v", name, copied, err)
		}
		if kept, err := os.ReadFile(filepath.Join(former, name)); err != nil || string(kept) != content {
			t.Fatalf("the earlier folder lost %s: %v", name, err)
		}
	}
	if runtime.GOOS != "windows" {
		if info, err := os.Stat(current); err != nil || info.Mode().Perm() != 0o700 {
			t.Fatalf("folder mode %v %v", info.Mode(), err)
		}
	}
	// Changed later, the copy is the one in use; the earlier folder is not
	// read again.
	if err := os.WriteFile(filepath.Join(current, "settings.json"), []byte(`{"enabled":false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	dir, release, err = lockNodeData(home)
	if err != nil {
		t.Fatal(err)
	}
	release()
	if dir != current {
		t.Fatalf("second start used %s", dir)
	}
	if data, _ := os.ReadFile(filepath.Join(current, "settings.json")); string(data) != `{"enabled":false}` {
		t.Fatalf("the copy was replaced: %s", data)
	}
	if leftovers, _ := filepath.Glob(filepath.Join(home, ".config", "tailnet.copy-*")); len(leftovers) != 0 {
		t.Fatalf("staging left behind: %v", leftovers)
	}
}

// A folder that cannot be copied faithfully stays in use as it is.
func TestStateFolderThatCannotBeCopiedStaysInUse(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creating links needs privileges on Windows")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	former := filepath.Join(home, ".config", "cage-tailnet")
	if err := os.MkdirAll(former, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(former, "tailscaled.state"), []byte("identity"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/hostname", filepath.Join(former, "odd")); err != nil {
		t.Fatal(err)
	}
	dir, release, err := lockNodeData(home)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if dir != former {
		t.Fatalf("folder %s, want the earlier one", dir)
	}
	if _, err := os.Stat(filepath.Join(home, ".config", "tailnet")); !os.IsNotExist(err) {
		t.Fatalf("a partial copy took the new name: %v", err)
	}
	if leftovers, _ := filepath.Glob(filepath.Join(home, ".config", "tailnet.copy-*")); len(leftovers) != 0 {
		t.Fatalf("staging left behind: %v", leftovers)
	}
}

func TestStateFolderMoveCoordinatesWithLegacyNode(t *testing.T) {
	home := t.TempDir()
	current, former := dataPaths(home)
	if err := os.MkdirAll(former, 0700); err != nil {
		t.Fatal(err)
	}
	identity := filepath.Join(former, "tailscaled.state")
	if err := os.WriteFile(identity, []byte("active identity"), 0600); err != nil {
		t.Fatal(err)
	}
	oldLock, err := openNodeLock(former)
	if err != nil {
		t.Fatal(err)
	}
	if dir, release, err := lockNodeData(home); err == nil {
		release()
		oldLock.Close()
		t.Fatalf("used %s while the legacy node held its lock", dir)
	}
	if _, err := os.Stat(current); !os.IsNotExist(err) {
		oldLock.Close()
		t.Fatal("published a copy while the legacy node was active", err)
	}
	if err := oldLock.Close(); err != nil {
		t.Fatal(err)
	}
	dir, release, err := lockNodeData(home)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if dir != current {
		t.Fatalf("after the legacy node stopped, got %s, want %s", dir, current)
	}
	if data, err := os.ReadFile(filepath.Join(current, "tailscaled.state")); err != nil || string(data) != "active identity" {
		t.Fatal("the legacy identity was not moved into use", err)
	}
	for _, folder := range []string{former, current} {
		if lock, err := openNodeLock(folder); err == nil {
			lock.Close()
			t.Fatalf("a second node could lock %s", folder)
		}
	}
}

func TestDeviceNameLeavesOutHowTheSystemWasSetUp(t *testing.T) {
	for hostname, want := range map[string]string{
		"lima-cage-qa-workspace-c9bcf9ea": "qa-workspace-c9bcf9ea",
		"cage-studio":                     "studio",
		"Workstation":                     "workstation",
		"lima-cage":                       "debian",
	} {
		if got := deviceNameFrom(hostname); got != want {
			t.Errorf("%s: %s, want %s", hostname, got, want)
		}
	}
}

// The SSH settings include the node's folder by its new name, and the
// include of its earlier name goes; everything else stays.
func TestSSHSettingsFollowTheFolder(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	sshDir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	formerInclude := "Include \"" + filepath.ToSlash(filepath.Join(home, ".config", "cage-tailnet", "ssh_config")) + "\"\n"
	mine := "Include \"/opt/team/cage-tailnet/ssh_config\"\nHost example\n  User me\n"
	if err := os.WriteFile(filepath.Join(sshDir, "config"), []byte(formerInclude+mine), 0o600); err != nil {
		t.Fatal(err)
	}
	n := &node{dir: filepath.Join(home, ".config", "tailnet")}
	if err := os.MkdirAll(n.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := n.writeSSHConfig(nil); err != nil {
		t.Fatal(err)
	}
	config, _ := os.ReadFile(filepath.Join(sshDir, "config"))
	want := "Include \"" + filepath.ToSlash(filepath.Join(n.dir, "ssh_config")) + "\"\n" + mine
	if string(config) != want {
		t.Fatalf("SSH settings:\n%s\nwant:\n%s", config, want)
	}
	if strings.Contains(string(config), formerInclude) {
		t.Fatal("the include of the earlier folder stayed")
	}
}

func TestRenameNoticeFollowsControlServerAcrossRestart(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	dir, _ := dataPaths(home)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	// Earlier builds stored the pending notice in the global settings.
	previous := `{"name":"` + deviceName() + `","renamed_from":"official-before"}`
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(previous), 0600); err != nil {
		t.Fatal(err)
	}
	n, err := newNode(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	check := func(action, control, want string) {
		t.Helper()
		got, err := n.run(ctx, request{Action: action, ControlURL: &control})
		if err != nil || got.RenamedFrom != want {
			t.Fatalf("%s returned rename %q, want %q, err=%v", action, got.RenamedFrom, want, err)
		}
	}
	check("status", "", "official-before")
	custom := "https://headscale.example.test"
	check("set-control-url", custom, "")
	stateDir, err := n.stateDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "tailscaled.state"), []byte("existing identity"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := n.resolveDeviceName(stateDir); err != nil {
		t.Fatal(err)
	}
	customBefore := formerDeviceName()
	if customBefore == deviceName() {
		customBefore = ""
	}
	check("status", "", customBefore)
	check("acknowledge-rename", "", "")
	n, err = newNode(dir)
	if err != nil {
		t.Fatal(err)
	}
	check("set-control-url", "", "official-before")
	check("acknowledge-rename", "", "")
	check("set-control-url", custom, "")
	if _, err := n.resolveDeviceName(stateDir); err != nil {
		t.Fatal(err)
	}
	check("status", "", "")
}
