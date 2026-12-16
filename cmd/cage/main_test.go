package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/cli"
	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
	"github.com/Lee-xeo/Claude-Cage/internal/version"
)

func TestEntryDropsInheritedUnsafeSwitchesBeforeDispatch(t *testing.T) {
	// A benign early-return command exercises the entry boundary without a VM,
	// Git configuration changes, or access to the user's Cage profile.
	unsafe := []string{
		"AGENT_VM_UNSAFE_OPEN_NETWORK",
		"AGENT_VM_UNSAFE_DISABLE_SECURITY_PROMPTS",
	}
	for _, name := range unsafe {
		t.Setenv(name, "1")
	}
	t.Setenv("CLAUDE_CAGE_CONFIG", "/not-accessed-by-help/config.json")
	previous := os.Args
	os.Args = []string{"cage", "help"}
	t.Cleanup(func() { os.Args = previous })
	if code := run(); code != 0 {
		t.Fatalf("help returned %d", code)
	}
	for _, name := range unsafe {
		if _, exists := os.LookupEnv(name); exists {
			t.Errorf("%s survived the Cage entry point", name)
		}
	}
	if got := os.Getenv("CLAUDE_CAGE_CONFIG"); got != "/not-accessed-by-help/config.json" {
		t.Errorf("profile selection changed: %q", got)
	}
}

func TestGuestServiceStartStreamsScriptAndPreservesInteractiveInput(t *testing.T) {
	script := cage.DefaultConfig().StartScript()
	t.Logf("service payload: %d bytes, %d UTF-16 code units", len(script), len(utf16.Encode([]rune(script))))
	if len(utf16.Encode([]rune(script))) <= 32767 {
		t.Fatal("fixture no longer exercises the Windows command-line limit")
	}
	input := strings.NewReader("interactive input must remain available")
	var output, stderr bytes.Buffer
	stdio := cli.IO{Stdin: input, Stdout: &output, Stderr: &stderr}
	code := runGuestServiceStart(script, stdio, func(args []string, streams cli.IO) int {
		if !slices.Equal(args, []string{"run", "bash", "-s"}) {
			t.Fatalf("unexpected service command: %q", args)
		}
		// Use a real child process to verify transport on Windows without
		// executing guest provisioning against the host filesystem.
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestGuestServiceScriptCaptureProcess$", "--"}, args...)...)
		cmd.Env = append(os.Environ(), "CAGE_TEST_SCRIPT_CAPTURE=1")
		cmd.Stdin, cmd.Stdout, cmd.Stderr = streams.Stdin, streams.Stdout, streams.Stderr
		err := cmd.Run()
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return exit.ExitCode()
		}
		if err != nil {
			t.Fatal(err)
		}
		return 0
	})
	if code != 17 || output.String() != fmt.Sprintf("%x", sha256.Sum256([]byte(script))) {
		t.Fatalf("script transport or exit status changed: code=%d stdout=%q stderr=%q", code, output.String(), stderr.String())
	}
	remaining, err := io.ReadAll(stdio.Stdin)
	if err != nil || string(remaining) != "interactive input must remain available" {
		t.Fatalf("internal service startup consumed interactive stdin: %q, %v", remaining, err)
	}
}

func TestGuestServiceScriptCaptureProcess(t *testing.T) {
	if os.Getenv("CAGE_TEST_SCRIPT_CAPTURE") != "1" {
		t.Skip("helper process for script transport")
	}
	data, err := io.ReadAll(os.Stdin)
	if err != nil {
		os.Exit(18)
	}
	fmt.Printf("%x", sha256.Sum256(data))
	os.Exit(17)
}

// TestStatelessCommandsNeedNoProfile covers what an installer or a packaging
// script runs before a profile exists: these commands must answer without
// reading, creating or logging into the Cage profile.
func TestStatelessCommandsNeedNoProfile(t *testing.T) {
	if version.Version == "" {
		t.Fatal("this test build has no version")
	}
	cases := []struct {
		name       string
		args       []string
		wantCode   int
		wantStdout string
		wantStderr string
	}{
		{name: "help", args: []string{"help"}, wantStdout: "Claude Cage"},
		{name: "bare command", wantStdout: "cage <name> [args...]"},
		{name: "implicit print", args: []string{"-p", "hello"}, wantCode: 2, wantStderr: "cage claude"},
		{name: "implicit multiword prompt", args: []string{"review my changes"}, wantCode: 2, wantStderr: "cage claude"},
		{name: "empty account name", args: []string{"", "hello"}, wantCode: 2, wantStderr: "cage claude"},
		{name: "reserved auto", args: []string{"auto", "--help"}, wantCode: 2, wantStderr: "cage <名称>"},
		{name: "short help", args: []string{"-h"}, wantStdout: "Claude Cage"},
		{name: "version", args: []string{"version"}, wantStdout: version.Version},
		{name: "long version", args: []string{"--version"}, wantStdout: version.Version},
		{name: "short version", args: []string{"-V"}, wantStdout: version.Version},
		{name: "version gate met", args: []string{"version", "--min", "0.0.0"}},
		{name: "version gate missed", args: []string{"version", "--min", "99.0.0"}, wantCode: 1, wantStderr: "run 'cage update'"},
		{name: "update help", args: []string{"update", "--help"}, wantStdout: "cage update [--check] [--yes]"},
		{name: "update takes no package path", args: []string{"update", "/tmp/custom-installer"}, wantCode: 2, wantStderr: "Usage: cage update"},
		{name: "update help with extra args", args: []string{"update", "--help", "x"}, wantCode: 2, wantStderr: "Usage: cage update"},
		{name: "licenses", args: []string{"licenses"}, wantStdout: "MIT License"},
		{name: "licenses usage", args: []string{"licenses", "x"}, wantCode: 2, wantStderr: "Usage: claude-cage licenses"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			profileDir := filepath.Join(t.TempDir(), "profile")
			home := t.TempDir()
			t.Setenv("CLAUDE_CAGE_CONFIG", filepath.Join(profileDir, "config.json"))
			t.Setenv("HOME", home)

			previous := os.Args
			os.Args = append([]string{"cage"}, tc.args...)
			t.Cleanup(func() { os.Args = previous })

			code, stdout, stderr := captureRun(t, run)
			if code != tc.wantCode {
				t.Fatalf("exit %d, want %d (stdout %q, stderr %q)", code, tc.wantCode, stdout, stderr)
			}
			if tc.wantStdout != "" && !strings.Contains(stdout, tc.wantStdout) {
				t.Errorf("stdout %q does not contain %q", stdout, tc.wantStdout)
			}
			if tc.wantStderr != "" && !strings.Contains(stderr, tc.wantStderr) {
				t.Errorf("stderr %q does not contain %q", stderr, tc.wantStderr)
			}
			// The license texts name agent-vm as an upstream; messages must not.
			if strings.Contains(stderr, "agent-vm") {
				t.Errorf("a Cage message names agent-vm: %q", stderr)
			}
			if _, err := os.Stat(profileDir); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("profile directory was created: %v", err)
			}
			if _, err := os.Stat(filepath.Join(home, ".claude-cage")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("home profile was created")
			}
		})
	}
}

// captureRun redirects the process streams for the entry point, which writes
// through os.Stdout, os.Stderr and cli.Stdio.
func captureRun(t *testing.T, fn func() int) (int, string, string) {
	t.Helper()
	directory := t.TempDir()
	stdout, err := os.Create(filepath.Join(directory, "stdout"))
	if err != nil {
		t.Fatal(err)
	}
	stderr, err := os.Create(filepath.Join(directory, "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	previousStdout, previousStderr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = stdout, stderr
	defer func() { os.Stdout, os.Stderr = previousStdout, previousStderr }()

	code := fn()
	for _, file := range []*os.File{stdout, stderr} {
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
	}
	out, err := os.ReadFile(stdout.Name())
	if err != nil {
		t.Fatal(err)
	}
	errOut, err := os.ReadFile(stderr.Name())
	if err != nil {
		t.Fatal(err)
	}
	return code, string(out), string(errOut)
}
func TestContainerInstallsGitHubCLIByDefault(t *testing.T) {
	script, err := containerInstallScript("tools")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(script, "AGENT_VM_INSTALL_GH=1\n") {
		t.Fatal("fresh cloud environments would omit GitHub CLI")
	}
}

func TestCheckProxyTransportReportsStaleInterfaceBeforeProbe(t *testing.T) {
	origCheck, origProbe := checkProxyInterfaceBinding, probeProxyExitIP
	t.Cleanup(func() {
		checkProxyInterfaceBinding, probeProxyExitIP = origCheck, origProbe
	})
	probed := false
	probeProxyExitIP = func(context.Context, cage.Config) (string, error) {
		probed = true
		return "203.0.113.10", nil
	}
	checkProxyInterfaceBinding = func(context.Context, string) error {
		return &managedproxy.StaleInterfaceError{Bound: "enx001122", Current: "wlp4s0"}
	}
	err := checkProxyTransport(context.Background(), t.TempDir(), cage.DefaultConfig())
	if err == nil || probed {
		t.Fatalf("stale interface did not short-circuit probe: err=%v probed=%v", err, probed)
	}
	for _, want := range []string{"enx001122", "wlp4s0", "cage proxy-start"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q missing %q", err.Error(), want)
		}
	}

	checkProxyInterfaceBinding = func(context.Context, string) error { return os.ErrNotExist }
	if err := checkProxyTransport(context.Background(), t.TempDir(), cage.DefaultConfig()); err != nil || !probed {
		t.Fatalf("missing config.yaml should fall through to exit probe: err=%v probed=%v", err, probed)
	}

	probed = false
	checkProxyInterfaceBinding = func(context.Context, string) error { return nil }
	if err := checkProxyTransport(context.Background(), t.TempDir(), cage.DefaultConfig()); err != nil || !probed {
		t.Fatalf("healthy interface check failed: err=%v probed=%v", err, probed)
	}
}

func TestVerifyVMAssetsPermissionHint(t *testing.T) {
	permErr := fmt.Errorf("mkdir %s: %w", filepath.Join("Temp", "cage-vm-assets-1"), os.ErrPermission)
	err := verifyVMAssets(
		func(string, string) (string, error) { return "", permErr },
		func(string) error { t.Fatal("writeShare should not run on mktemp error"); return nil },
	)
	if !errors.Is(err, os.ErrPermission) {
		t.Fatalf("expected wrapped os.ErrPermission, got %v", err)
	}
	if !strings.Contains(err.Error(), "Low Mandatory Level") || !strings.Contains(err.Error(), "TEMP/TMP") {
		t.Fatalf("missing actionable hint in permission error: %v", err)
	}

	otherErr := errors.New("disk full")
	err = verifyVMAssets(
		func(string, string) (string, error) { return "", otherErr },
		func(string) error { return nil },
	)
	if !errors.Is(err, otherErr) || strings.Contains(err.Error(), "Low Mandatory Level") {
		t.Fatalf("unexpected non-permission error formatting: %v", err)
	}

	var created string
	err = verifyVMAssets(
		func(_ string, pattern string) (string, error) {
			d, e := os.MkdirTemp(t.TempDir(), pattern)
			created = d
			return d, e
		},
		func(dir string) error {
			if dir != created {
				t.Fatalf("writeShare got %q, want %q", dir, created)
			}
			return nil
		},
	)
	if err != nil {
		t.Fatalf("verifyVMAssets succeeded path failed: %v", err)
	}
	if _, statErr := os.Stat(created); !os.IsNotExist(statErr) {
		t.Fatalf("temp directory %s was not cleaned up: %v", created, statErr)
	}
}
