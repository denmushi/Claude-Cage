//go:build !windows

package workbench

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// sharedGuest opens the control connection on a local stand-in for the
// guest, as guestSessionCommand would on the real one, and counts how many
// connections are opened from then on.
func sharedGuest(t *testing.T, s *Server) (home string, starts *atomic.Int32) {
	t.Helper()
	for _, name := range []string{"python3", "bash"} {
		if _, err := exec.LookPath(name); err != nil {
			t.Skip(name + " is unavailable")
		}
	}
	home, _ = filepath.EvalSymlinks(t.TempDir())
	starts = new(atomic.Int32)
	command := func(ctx context.Context) *exec.Cmd {
		starts.Add(1)
		cmd := exec.CommandContext(ctx, "python3", "-I", "-u", "-c", guestSessionServer)
		cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin", "LANG=C.UTF-8"}
		return cmd
	}
	t.Cleanup(s.link().session.close)
	if _, sent, err := s.link().session.run(t.Context(), t.Context(), command, "true"); err != nil || !sent {
		t.Fatalf("opening control connection: sent=%v err=%v", sent, err)
	}
	return home, starts
}

func TestGuestSharedInputPassesInputAndReportsFailure(t *testing.T) {
	s := testServer(t)
	_, starts := sharedGuest(t, s)
	ctx := t.Context()
	output, _, err := s.guestSharedInput(ctx, "tr a-z A-Z", []byte("standard input"), 64<<10)
	if err != nil || string(output) != "STANDARD INPUT" {
		t.Fatalf("output = %q, err = %v", output, err)
	}
	if _, stderr, err := s.guestSharedInput(ctx, "echo refused >&2; exit 3", nil, 64<<10); err == nil || !strings.Contains(err.Error(), "exit status 3") || strings.TrimSpace(stderr) != "refused" {
		t.Fatalf("stderr = %q, err = %v", stderr, err)
	}
	// The guest stops a script that writes more than it was allowed.
	if _, _, err := s.guestSharedInput(ctx, "head -c 5000 /dev/zero", nil, 1024); err == nil {
		t.Fatal("an answer over its limit was accepted")
	}
	if starts.Load() != 1 {
		t.Fatalf("%d control connections were opened", starts.Load())
	}
}

// Both run once a minute while the environment is up; neither may open an
// SSH session, with the user's shell startup, each time.
func TestMinuteTasksUseSharedControlSession(t *testing.T) {
	s := testServer(t)
	_, starts := sharedGuest(t, s)
	ctx := t.Context()
	for round := 0; round < 3; round++ {
		if _, err := readTokenUsage(ctx, s.link(), 0, false); err != nil {
			t.Fatalf("usage round %d: %v", round, err)
		}
		if err := writeHostToolsConfig(ctx, s.link(), "token", "add"); err != nil {
			t.Fatalf("tools round %d: %v", round, err)
		}
	}
	if starts.Load() != 1 {
		t.Fatalf("%d control connections were opened", starts.Load())
	}
}

// Without the shared connection the script travels as one SSH argument,
// quoted once more; Windows limits a command line to 32767 characters.
func TestMinuteTasksFitAWindowsCommandLineWithoutTheSharedSession(t *testing.T) {
	s := testServer(t)
	for name, script := range map[string]string{"usage": "exec " + tokenUsageCommand(), "tools": "exec python3 - computer add"} {
		cmd := s.link().inputCommand(t.Context(), script)
		if length := len(strings.Join(cmd.Args, " ")); length > 30000 {
			t.Errorf("%s: %d characters", name, length)
		}
	}
}
