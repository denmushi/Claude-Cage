package managedproxy

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestPreflightCoreHelper(t *testing.T) {
	if os.Getenv("GO_TEST_PREFLIGHT_CORE") != "1" {
		return
	}
	_, _ = os.Stdout.Write([]byte{1})
	time.Sleep(time.Minute)
}

func longRunningProcess(t *testing.T) (*exec.Cmd, string, <-chan struct{}) {
	t.Helper()
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), path, "-test.run=^TestPreflightCoreHelper$")
	cmd.Env = append(os.Environ(), "GO_TEST_PREFLIGHT_CORE=1")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// Start may return before Linux exposes the child's image in /proc.
	// Only inspect its identity after the helper itself has run.
	var ready [1]byte
	if _, err := io.ReadFull(stdout, ready[:]); err != nil || ready[0] != 1 {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatalf("preflight helper did not start: ready=%v err=%v", ready, err)
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-exited })
	return cmd, path, exited
}

func TestStopPreflightProcessKillsOnlyTheRecordedCore(t *testing.T) {
	switch runtime.GOOS {
	case "linux", "darwin", "windows":
	default:
		t.Skip("no preflight process support")
	}
	cmd, core, exited := longRunningProcess(t)
	started, bootID, err := preflightProcessStart(cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	record := preflightCoreRecord{PID: cmd.Process.Pid, Started: started, BootID: bootID}
	alive := func() bool {
		select {
		case <-exited:
			return false
		case <-time.After(200 * time.Millisecond):
			return true
		}
	}

	reused := record
	reused.Started++
	other := filepath.Join(t.TempDir(), "other-core")
	if err := os.WriteFile(other, nil, 0700); err != nil {
		t.Fatal(err)
	}
	attempts := map[string]func() error{
		"start time": func() error { return stopPreflightProcess(reused, core) },
		"executable": func() error { return stopPreflightProcess(record, other) },
	}
	if bootID != "" {
		otherBoot := record
		otherBoot.BootID = "previous-boot"
		attempts["boot"] = func() error { return stopPreflightProcess(otherBoot, core) }
	}
	for name, attempt := range attempts {
		if err := attempt(); err != nil || !alive() {
			t.Fatalf("%s mismatch: err=%v alive=%v", name, err, alive())
		}
	}

	resolved, err := filepath.EvalSymlinks(core)
	if err != nil {
		t.Fatal(err)
	}
	if err := stopPreflightProcess(record, resolved); err != nil {
		t.Fatal(err)
	}
	select {
	case <-exited:
	case <-time.After(5 * time.Second):
		t.Fatal("recorded core was not stopped")
	}
}
