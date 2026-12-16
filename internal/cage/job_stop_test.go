package cage

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// #1702: a setup launched outside a Workbench job records no job ID. The
// reserved instance must still be reported running while the recorded process
// is the live owner, and stale or unreadable records must not guess.
func TestInstanceOwnerRunningWithoutJobID(t *testing.T) {
	self := os.Getpid()
	started := processStartToken(self)
	write := func(t *testing.T, state, content string) {
		t.Helper()
		dir := filepath.Join(state, "lima", "base-building")
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "cage-running.json"), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	record := func(r runningProfile) string { b, _ := json.Marshal(r); return string(b) }

	t.Run("missing", func(t *testing.T) {
		running, job, err := InstanceOwnerRunning(t.TempDir(), "base-building")
		if running || job != "" || err != nil {
			t.Fatalf("missing record reported an owner: %v %q %v", running, job, err)
		}
	})
	t.Run("untracked live owner", func(t *testing.T) {
		state := t.TempDir()
		write(t, state, record(runningProfile{PID: self, Started: started, Fingerprint: "f"}))
		running, job, err := InstanceOwnerRunning(state, "base-building")
		if !running || job != "" || err != nil {
			t.Fatalf("untracked live hostagent not reported: %v %q %v", running, job, err)
		}
		if InstanceJobID(state, "base-building") != "" {
			t.Fatal("fixture unexpectedly carries a job ID")
		}
	})
	t.Run("job owned", func(t *testing.T) {
		state := t.TempDir()
		write(t, state, record(runningProfile{PID: self, Started: started, Fingerprint: "f", JobID: "0123456789ab"}))
		running, job, err := InstanceOwnerRunning(state, "base-building")
		if !running || job != "0123456789ab" || err != nil {
			t.Fatalf("job-owned record: %v %q %v", running, job, err)
		}
	})
	t.Run("stale reused pid", func(t *testing.T) {
		if started == "" {
			t.Skip("process start times are unavailable on this platform")
		}
		state := t.TempDir()
		write(t, state, record(runningProfile{PID: self, Started: started + "0", Fingerprint: "f"}))
		running, _, err := InstanceOwnerRunning(state, "base-building")
		if running || err != nil {
			t.Fatalf("reused PID treated as the hostagent: %v %v", running, err)
		}
	})
	t.Run("truncated record cannot confirm liveness", func(t *testing.T) {
		state := t.TempDir()
		write(t, state, `{"pid":`)
		running, _, err := InstanceOwnerRunning(state, "base-building")
		if running || !errors.Is(err, ErrInstanceRecordInvalid) {
			t.Fatalf("truncated record: %v %v", running, err)
		}
	})
	t.Run("no usable pid", func(t *testing.T) {
		state := t.TempDir()
		write(t, state, `{"pid":0,"fingerprint":"f"}`)
		if _, _, err := InstanceOwnerRunning(state, "base-building"); !errors.Is(err, ErrInstanceRecordInvalid) {
			t.Fatalf("undeterminable liveness was not reported: %v", err)
		}
	})
	t.Run("path names", func(t *testing.T) {
		for _, name := range []string{"", ".", "..", "../base-building", "a/b"} {
			if _, _, err := InstanceOwnerRunning(t.TempDir(), name); err == nil {
				t.Fatalf("accepted instance name %q", name)
			}
		}
	})
}

func TestJobStopCoversLateAndRunningHostagents(t *testing.T) {
	profile := t.TempDir()
	id := "0123456789ab"
	called := make(chan struct{}, 1)
	stop, err := WatchJobStop(profile, id, func() { called <- struct{}{} })
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	if err = RequestJobStop(profile, id); err != nil {
		t.Fatal(err)
	}
	select {
	case <-called:
	case <-time.After(2 * time.Second):
		t.Fatal("running hostagent did not observe cancellation")
	}
	if _, err = WatchJobStop(profile, id, func() { t.Error("late startup callback") }); err == nil {
		t.Fatal("cancelled job could start a detached hostagent")
	}
	fresh, err := WatchJobStop(profile, "abcdef012345", func() { t.Error("new job was cancelled") })
	if err != nil {
		t.Fatal(err)
	}
	fresh()
	if err = RequestJobStop(profile, "../../unrelated"); err == nil {
		t.Fatal("accepted a path as job ID")
	}
}
