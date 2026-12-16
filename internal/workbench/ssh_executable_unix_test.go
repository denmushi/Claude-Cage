//go:build !windows

package workbench

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/host"
)

// fakeSSHHost lays out a stand-in host filesystem under a temporary root and
// points the workbench's trusted SSH directories at it for the rest of the
// test, owned by the account running the test.
type fakeSSHHost struct {
	root string
	log  string
	bash string
}

func newFakeSSHHost(t *testing.T) *fakeSSHHost {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is unavailable")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := &fakeSSHHost{root: root, log: filepath.Join(t.TempDir(), "ssh.log"), bash: bash}
	dirs, owner := sshSearchDirs, sshTrustedOwner
	sshSearchDirs = []string{h.path("usr/bin"), h.path("run/current-system/sw/bin"), h.path("run/current-system/profile/bin")}
	sshTrustedOwner = uint32(os.Geteuid())
	t.Cleanup(func() { sshSearchDirs, sshTrustedOwner = dirs, owner })
	return h
}

func (h *fakeSSHHost) path(rel string) string { return filepath.Join(h.root, filepath.FromSlash(rel)) }

func (h *fakeSSHHost) dir(t *testing.T, rel string) string {
	t.Helper()
	dir := h.path(rel)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

// client writes a stand-in OpenSSH client that records how it was run and
// answers "ok".
func (h *fakeSSHHost) client(t *testing.T, rel string) string {
	t.Helper()
	h.dir(t, filepath.Dir(rel))
	path := h.path(rel)
	script := "#!" + h.bash + "\n" +
		"{ printf 'exe=%s\\n' \"$0\"; printf 'arg=%s\\n' \"$@\"\n" +
		"  for v in $(compgen -e); do printf 'env=%s=%s\\n' \"$v\" \"${!v}\"; done; } > '" + h.log + "'\n" +
		"printf ok\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func (h *fakeSSHHost) symlink(t *testing.T, rel, target string) {
	t.Helper()
	h.dir(t, filepath.Dir(rel))
	if err := os.Symlink(target, h.path(rel)); err != nil {
		t.Fatal(err)
	}
}

// nixos lays out a NixOS system profile: /run/current-system is a symlink to
// a system closure whose sw/bin/ssh links into the OpenSSH store path. The
// only file in /usr/bin is env, as on NixOS.
func (h *fakeSSHHost) nixos(t *testing.T) string {
	client := h.client(t, "nix/store/aaaa-openssh-10.0p2/bin/ssh")
	h.symlink(t, "nix/store/bbbb-system-path/bin/ssh", client)
	h.symlink(t, "nix/store/cccc-nixos-system/sw", h.path("nix/store/bbbb-system-path"))
	h.symlink(t, "run/current-system", h.path("nix/store/cccc-nixos-system"))
	h.client(t, "usr/bin/env")
	return client
}

// guix lays out a GNU Guix System profile under /run/current-system/profile.
func (h *fakeSSHHost) guix(t *testing.T) string {
	client := h.client(t, "gnu/store/dddd-openssh-10.0p1/bin/ssh")
	h.symlink(t, "gnu/store/eeee-profile/bin/ssh", client)
	h.symlink(t, "gnu/store/ffff-system/profile", h.path("gnu/store/eeee-profile"))
	h.symlink(t, "run/current-system", h.path("gnu/store/ffff-system"))
	return client
}

func (h *fakeSSHHost) record(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(h.log)
	if err != nil {
		t.Fatalf("the stand-in OpenSSH client did not run: %v", err)
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

// plantSSH puts an "ssh" that must never run in the current directory and at
// the front of PATH, with secrets in the environment that must not reach SSH.
// It returns the file the planted program would create.
func plantSSH(t *testing.T) string {
	t.Helper()
	planted := t.TempDir()
	marker := filepath.Join(t.TempDir(), "planted-ran")
	if err := os.WriteFile(filepath.Join(planted, "ssh"), []byte("#!/bin/sh\ntouch '"+marker+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(planted)
	t.Setenv("PATH", planted+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("SSH_AUTH_SOCK", filepath.Join(planted, "agent.sock"))
	t.Setenv("CAGE_PLANTED_SECRET", "fixture-secret")
	return marker
}

// runThroughWorkbench runs a script through the workbench's own way into the
// environment and checks that the expected client ran, with the sanitized
// environment, outside the current directory, and nothing planted ran.
func runThroughWorkbench(t *testing.T, h *fakeSSHHost, want string) {
	t.Helper()
	marker := plantSSH(t)
	s := testServer(t)
	out, err := s.link().Run(t.Context(), "true")
	if err != nil || string(out) != "ok" {
		t.Fatalf("Run = %q, %v", out, err)
	}
	record := h.record(t)
	if !slices.Contains(record, "exe="+want) {
		t.Fatalf("ran the wrong client, want %s:\n%s", want, strings.Join(record, "\n"))
	}
	if !slices.Contains(record, "arg=BatchMode=yes") || !slices.Contains(record, "arg=ProxyCommand=none") || !slices.Contains(record, "arg="+s.sshTarget()) {
		t.Fatalf("hardened arguments missing:\n%s", strings.Join(record, "\n"))
	}
	for _, line := range record {
		value, isEnv := strings.CutPrefix(line, "env=")
		if !isEnv {
			continue
		}
		if strings.HasPrefix(value, "PATH=") && value != "PATH=/usr/bin:/bin:/usr/sbin:/sbin" {
			t.Fatalf("SSH environment PATH was not sanitized: %s", value)
		}
		for _, leaked := range []string{"SSH_AUTH_SOCK=", "CAGE_PLANTED_SECRET="} {
			if strings.HasPrefix(value, leaked) {
				t.Fatalf("SSH inherited %s", value)
			}
		}
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("an ssh from the current directory or PATH ran")
	}
}

// NixOS has no /usr/bin/ssh: the workbench runs the client in the system
// profile, resolved into the store, and nothing from the current directory
// or the caller's PATH.
func TestSSHExecutableNixOSSystemProfile(t *testing.T) {
	h := newFakeSSHHost(t)
	client := h.nixos(t)
	if got := sshExecutable(); got != client {
		t.Fatalf("sshExecutable() = %q, want %q", got, client)
	}
	runThroughWorkbench(t, h, client)
}

// GNU Guix System keeps its system profile in /run/current-system/profile.
func TestSSHExecutableGuixSystemProfile(t *testing.T) {
	h := newFakeSSHHost(t)
	client := h.guix(t)
	if got := sshExecutable(); got != client {
		t.Fatalf("sshExecutable() = %q, want %q", got, client)
	}
	runThroughWorkbench(t, h, client)
}

// Where /usr/bin/ssh exists, as on macOS and ordinary Linux and BSD hosts,
// it is used as before, even when a system profile has another client.
func TestSSHExecutablePrefersSystemPath(t *testing.T) {
	h := newFakeSSHHost(t)
	h.nixos(t)
	client := h.client(t, "usr/bin/ssh")
	if got := sshExecutable(); got != client {
		t.Fatalf("sshExecutable() = %q, want %q", got, client)
	}
	runThroughWorkbench(t, h, client)
}

// The real search list starts with the established system path and holds
// only absolute, root-managed directories, and a host whose /usr/bin/ssh is
// root's keeps running exactly that client.
func TestSSHExecutableDefaultsKeepSystemClient(t *testing.T) {
	if sshSearchDirs[0] != "/usr/bin" || sshTrustedOwner != 0 {
		t.Fatalf("search order %v owner %d", sshSearchDirs, sshTrustedOwner)
	}
	for _, want := range []string{"/run/current-system/sw/bin", "/run/current-system/profile/bin"} {
		if !slices.Contains(sshSearchDirs, want) {
			t.Fatalf("search list %v lacks %s", sshSearchDirs, want)
		}
	}
	for _, dir := range sshSearchDirs {
		if !filepath.IsAbs(dir) || strings.Contains(dir, "~") {
			t.Fatalf("search directory %q is not a fixed absolute path", dir)
		}
	}
	resolved, ok := host.TrustedExecutable("/usr/bin/ssh", 0)
	if !ok {
		t.Skip("this host has no root-owned /usr/bin/ssh")
	}
	if got := sshExecutable(); got != resolved {
		t.Fatalf("sshExecutable() = %q, want the system client %q", got, resolved)
	}
}

// A candidate another account could replace, or that is not a runnable file,
// is passed over for the next trusted directory.
func TestSSHExecutableSkipsUntrustedCandidates(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, h *fakeSSHHost)
	}{
		{"group-writable client", func(t *testing.T, h *fakeSSHHost) {
			if err := os.Chmod(h.client(t, "usr/bin/ssh"), 0o775); err != nil {
				t.Fatal(err)
			}
		}},
		{"world-writable directory", func(t *testing.T, h *fakeSSHHost) {
			h.client(t, "usr/bin/ssh")
			if err := os.Chmod(h.path("usr/bin"), 0o777); err != nil {
				t.Fatal(err)
			}
		}},
		{"symlink into a writable directory", func(t *testing.T, h *fakeSSHHost) {
			target := h.client(t, "tmp/ssh")
			if err := os.Chmod(h.path("tmp"), 0o1777); err != nil {
				t.Fatal(err)
			}
			h.symlink(t, "usr/bin/ssh", target)
		}},
		{"not executable", func(t *testing.T, h *fakeSSHHost) {
			if err := os.Chmod(h.client(t, "usr/bin/ssh"), 0o644); err != nil {
				t.Fatal(err)
			}
		}},
		{"directory", func(t *testing.T, h *fakeSSHHost) { h.dir(t, "usr/bin/ssh") }},
		{"dangling symlink", func(t *testing.T, h *fakeSSHHost) {
			h.symlink(t, "usr/bin/ssh", h.path("nix/store/gone-openssh/bin/ssh"))
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newFakeSSHHost(t)
			fallback := h.nixos(t)
			tc.setup(t, h)
			if got := sshExecutable(); got != fallback {
				t.Fatalf("sshExecutable() = %q, want the trusted fallback %q", got, fallback)
			}
		})
	}
	t.Run("another owner", func(t *testing.T) {
		h := newFakeSSHHost(t)
		h.client(t, "usr/bin/ssh")
		h.nixos(t)
		sshTrustedOwner = uint32(os.Geteuid()) + 1
		if got := sshExecutable(); got != "" {
			t.Fatalf("accepted a client owned by another account: %q", got)
		}
	})
}

// A host without a trusted client fails with a clear reason. Nothing is
// looked up on PATH or in the current directory, through the workbench's
// guest commands or its browser connection.
func TestSSHExecutableMissingFailsWithoutRunning(t *testing.T) {
	h := newFakeSSHHost(t)
	h.client(t, "usr/bin/env")
	h.dir(t, "run/current-system/sw/bin")
	marker := plantSSH(t)
	if got := sshExecutable(); got != "" {
		t.Fatalf("sshExecutable() = %q, want none", got)
	}
	s := testServer(t)
	if _, err := s.link().Run(t.Context(), "true"); !errors.Is(err, errSSHUnavailable) {
		t.Fatalf("Run error = %v, want %v", err, errSSHUnavailable)
	}
	t.Cleanup(func() { s.browserClient().close() })
	if conn, err := s.dialGuestBrowser(t.Context(), s.browserClient().ctx); !errors.Is(err, errSSHUnavailable) {
		if conn != nil {
			conn.Close()
		}
		t.Fatalf("browser connection error = %v, want %v", err, errSSHUnavailable)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("an ssh from the current directory or PATH ran")
	}
	if _, err := os.Stat(h.log); err == nil {
		t.Fatal("a client ran")
	}
}
