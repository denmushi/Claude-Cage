package cage

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lima-vm/lima/v2/pkg/limatype/filenames"
	"github.com/lima-vm/lima/v2/pkg/store"
)

const JobEnv = "CLAUDE_CAGE_JOB_ID"

var jobIDPattern = regexp.MustCompile(`^[a-f0-9]{12,64}$`)

// RequestJobStop covers detached hostagents which may initialize after their
// launching command was cancelled. The private marker belongs to one job;
// it cannot cancel a subsequent start with a fresh ID.
func RequestJobStop(profile, id string) error {
	if !jobIDPattern.MatchString(id) {
		return errors.New("invalid Cage job identifier")
	}
	dir := filepath.Join(profile, "stopped-jobs")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, id), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if os.IsExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	return f.Close()
}

func InstanceJobID(state, name string) string {
	if filepath.Base(name) != name {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(state, "lima", name, "cage-running.json"))
	if err != nil || len(data) > 4096 {
		return ""
	}
	var record runningProfile
	if json.Unmarshal(data, &record) != nil || !jobIDPattern.MatchString(record.JobID) {
		return ""
	}
	return record.JobID
}

// ErrInstanceRecordInvalid reports a running record that names no verifiable
// owner process, so whether the instance still runs cannot be determined.
var ErrInstanceRecordInvalid = errors.New("invalid Cage instance running record")

// InstanceOwnerRunning includes a launching hostagent and drivers that
// outlive their Cage owner. A job ID identifies a job, not a live process.
func InstanceOwnerRunning(state, name string) (running bool, jobID string, err error) {
	if name == "" || filepath.Base(name) != name || name == "." || name == ".." {
		return false, "", errors.New("invalid cage instance name")
	}
	return instanceRunning(filepath.Join(state, "lima", name), false)
}

func instanceRunning(dir string, allowTruncated bool) (running bool, jobID string, err error) {
	data, err := os.ReadFile(filepath.Join(dir, "cage-running.json"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, "", err
	}
	// Storage recovery historically tolerates an interrupted legacy write,
	// but must still check the separate hostagent and driver records.
	if err == nil && !(allowTruncated && !json.Valid(data)) {
		var record runningProfile
		if len(data) > 4096 || json.Unmarshal(data, &record) != nil || record.PID <= 0 {
			return false, "", ErrInstanceRecordInvalid
		}
		if jobIDPattern.MatchString(record.JobID) {
			jobID = record.JobID
		}
		if record.alive() {
			return true, jobID, nil
		}
	}
	running, err = limaProcessesRunning(dir)
	return running, jobID, err
}

// A launch record is retired after ha.pid is published. Check in that order
// so the transition cannot hide a live process from stop or storage migration.
func limaProcessesRunning(dir string) (bool, error) {
	if err := store.CheckHostAgentLaunch(dir); err != nil {
		var pathErr *os.PathError
		if errors.As(err, &pathErr) {
			return false, err
		}
		return true, nil
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == filenames.HostAgentStartingPID || !strings.HasSuffix(name, ".pid") {
			continue
		}
		path := filepath.Join(dir, name)
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, err
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
		if err != nil || pid < 1 {
			return false, ErrInstanceRecordInvalid
		}
		// ReadPIDFile also checks boot identity and PID reuse, but removes
		// dead records. Avoid that cleanup during ordinary status polling.
		if !profileProcessAlive(pid) {
			continue
		}
		owner, err := store.ReadPIDFile(path)
		if err != nil || owner > 0 {
			return owner > 0, err
		}
	}
	return false, nil
}

// WatchJobStop is installed before starting the VM driver. onStop signals
// this hostagent itself; it never guesses or signals another process's PID.
func WatchJobStop(profile, id string, onStop func()) (func(), error) {
	if id == "" {
		return func() {}, nil
	}
	if !jobIDPattern.MatchString(id) {
		return nil, errors.New("invalid Cage job identifier")
	}
	path := filepath.Join(profile, "stopped-jobs", id)
	stopped := func() bool { _, err := os.Lstat(path); return err == nil || !os.IsNotExist(err) }
	if stopped() {
		return nil, errors.New("Cage startup was cancelled")
	}
	done := make(chan struct{})
	var once sync.Once
	stop := func() { once.Do(func() { close(done) }) }
	go func() {
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				if stopped() {
					onStop()
					return
				}
			}
		}
	}()
	return stop, nil
}
