package cage

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lima-vm/lima/v2/pkg/limatype/filenames"
	"github.com/lima-vm/lima/v2/pkg/store"
)

// The hostagent launch record holds a PID and a start token, written by the
// VM layer. Moving storage must block only while that launch is alive: a
// record whose process has exited, or one cut off by an interrupted write,
// must not block the move or the next start.
func TestStorageCheckReadsHostAgentLaunchRecord(t *testing.T) {
	dir := t.TempDir()
	instance := filepath.Join(dir, "lima", "working")
	if err := os.MkdirAll(instance, 0o700); err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(instance, filenames.HostAgentStartingPID)

	if err := store.RecordHostAgentLaunch(instance, os.Getpid()); err != nil {
		t.Fatal(err)
	}
	if err := stoppedStorage(dir); err == nil || !strings.Contains(err.Error(), "请先停止虚拟机 working") {
		t.Fatalf("live launch did not block the storage move: %v", err)
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	child := exec.Command(exe, "-test.run=^$")
	stdin, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	recordErr := store.RecordHostAgentLaunch(instance, child.Process.Pid)
	stdin.Close()
	_ = child.Wait()
	if recordErr != nil {
		t.Fatal(recordErr)
	}
	if err := stoppedStorage(dir); err != nil {
		t.Fatalf("record of an exited hostagent blocked the storage move: %v", err)
	}

	for _, content := range []string{"", "12"} {
		if err := os.WriteFile(record, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := stoppedStorage(dir); err != nil {
			t.Fatalf("cut-off record %q blocked the storage move: %v", content, err)
		}
		if err := store.CheckHostAgentLaunch(instance); err != nil {
			t.Fatalf("cut-off record %q blocked the next start: %v", content, err)
		}
	}
}
