package workbench

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
)

func monitorTimingRecords(t *testing.T, s *Server, kind string) []map[string]string {
	t.Helper()
	dir := filepath.Join(s.profile, "logs")
	// Rotation compares the event clock with the filesystem modification time,
	// which still uses wall time when the monitor runs under synctest.
	rotated, err := filepath.Glob(filepath.Join(dir, "events-*.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var contents []byte
	for _, path := range append(rotated, filepath.Join(dir, "events.jsonl")) {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		contents = append(contents, data...)
	}
	var records []map[string]string
	scanner := bufio.NewScanner(bytes.NewReader(contents))
	for scanner.Scan() {
		var event diagnostics.Event
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
			t.Fatal(err)
		}
		if event.Source != "network-monitor" {
			continue
		}
		fields := make(map[string]string)
		for _, field := range strings.Fields(event.Message) {
			key, value, _ := strings.Cut(field, "=")
			fields[key] = value
		}
		if fields["monitor"] == kind {
			records = append(records, fields)
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	return records
}

func TestNetworkMonitorRecordsRepeatedLockSkips(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := testServer(t)
		previous := physicalProxyInterface
		physicalProxyInterface = func(context.Context) (string, error) { return "en0", nil }
		defer func() { physicalProxyInterface = previous }()
		s.ready = true
		s.safety.VerifiedAt = time.Now().Add(-85 * time.Second)
		s.safety.Gate = &cage.GateStatus{Mode: cage.GateOpen, Until: time.Now().Add(5 * time.Second)}
		s.op.Lock()
		defer s.op.Unlock()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go s.monitorNetwork(ctx)
		synctest.Wait()
		time.Sleep(5 * time.Second)
		synctest.Wait()
		cancel()
		synctest.Wait()
		records := monitorTimingRecords(t, s, "network")
		if len(records) != 2 {
			t.Fatalf("expected both skipped ticks, got %v", records)
		}
		for i, record := range records {
			if record["result"] != "operation_lock_busy" || record["consecutive_lock_skips"] != strconv.Itoa(i+1) {
				t.Fatalf("missing lock skip evidence: %v", record)
			}
			age, _ := strconv.Atoi(record["verified_age_ms"])
			if age < 85000 {
				t.Fatalf("missing late verification age: %v", record)
			}
		}
	})
}

func TestSafetyMonitorRunsWhileOperationLockIsHeld(t *testing.T) {
	s := testServer(t)
	s.ready = true
	s.safety.VerifiedAt = time.Now()
	s.op.Lock()
	s.startMonitors()
	deadline := time.Now().Add(2 * time.Second)
	var found bool
	for time.Now().Before(deadline) {
		if _, err := os.Stat(filepath.Join(s.profile, "logs", "events.jsonl")); err == nil {
			for _, record := range monitorTimingRecords(t, s, "safety") {
				found = found || record["result"] == "not_due"
			}
		}
		if found {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	s.op.Unlock()
	s.closeBackground()
	if !found {
		t.Fatal("safety monitoring was blocked by an unrelated operation")
	}
}

func TestConcurrentSafetyMonitorKeepsManualPause(t *testing.T) {
	s, gate := grantedToolUpdateServer(t)
	s.setJobForTest(Job{})
	s.safety.VerifiedAt = time.Now().Add(-time.Minute)
	started := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		s.monitorSafetyWithProbe(func(ctx context.Context, _ cage.Config) (string, error) {
			close(started)
			<-ctx.Done()
			return "", ctx.Err()
		})
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("monitor did not start")
	}
	s.monitorSafetyWithProbe(func(context.Context, cage.Config) (string, error) {
		t.Error("overlapping monitor started a second probe")
		return "", nil
	})
	if err := s.pauseNetworkNow("user pause"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-finished:
	case <-time.After(3 * time.Second):
		t.Fatal("paused monitor did not stop")
	}
	if gate.Status().Mode != cage.GateClosed {
		t.Fatal("monitor reopened networking after manual pause")
	}
}

func TestMonitorTimingAttributesSlowProbe(t *testing.T) {
	s, gate := grantedToolUpdateServer(t)
	s.setJobForTest(Job{})
	s.safety.VerifiedAt = time.Now().Add(-85 * time.Second)
	s.monitorSafetyWithProbe(func(context.Context, cage.Config) (string, error) {
		time.Sleep(30 * time.Millisecond)
		return "", errors.New("synthetic probe failed token=private-probe-secret")
	})
	if gate.Status().Mode != cage.GateClosed {
		t.Fatal("failed probe retained an open gate")
	}
	records := monitorTimingRecords(t, s, "safety")
	if len(records) != 1 {
		t.Fatalf("missing safety round: %v", records)
	}
	record := records[0]
	duration, err := strconv.Atoi(record["exit_ip_ms"])
	if err != nil || duration < 30 || record["result"] != "observation_failed" {
		t.Fatalf("slow probe was not attributed: %v", record)
	}
	if _, present := record["guest_settings_ms"]; present {
		t.Fatalf("recorded an unexecuted stage: %v", record)
	}
	data, err := os.ReadFile(filepath.Join(s.profile, "logs", "events.jsonl"))
	if err != nil || strings.Contains(string(data), "private-probe-secret") {
		t.Fatal("diagnostics could not be read or contained a probe secret")
	}
}

func TestMonitorTimingRecordsRenewalAndSkips(t *testing.T) {
	s, gate := grantedToolUpdateServer(t)
	client, err := s.gateClient()
	if err != nil {
		t.Fatal(err)
	}
	before := gate.Status()
	s.finishSafetyMonitor(context.Background(), client, before, "192.0.2.1", "")
	records := monitorTimingRecords(t, s, "renewal")
	if len(records) != 1 || records[0]["result"] != "renewed" || records[0]["gate_renew_ms"] == "" || records[0]["safety_lock_ms"] == "" {
		t.Fatalf("missing renewal timing: %v", records)
	}
	remaining, err := strconv.Atoi(records[0]["lease_remaining_end_ms"])
	if err != nil || remaining < 0 || remaining > int(cage.GateLease.Milliseconds()) {
		t.Fatalf("invalid old lease margin: %v", records[0])
	}
	s.monitorSafety()
	s.networkPaused = true
	s.monitorSafety()
	s.monitorSafety()
	records = monitorTimingRecords(t, s, "safety")
	if len(records) != 2 || records[0]["result"] != "not_due" || records[1]["result"] != "network_paused" {
		t.Fatalf("skip reasons were lost: %v", records)
	}
}

func TestClosedGateLogsEachGenerationAndFault(t *testing.T) {
	s, gate := grantedToolUpdateServer(t)
	s.safety.VerifiedAt = time.Time{}
	gate.Close("offline")
	s.monitorSafety()
	s.monitorSafety()
	gate.Close("new offline decision")
	s.monitorSafety()
	records := monitorTimingRecords(t, s, "safety")
	if len(records) != 2 || records[1]["result"] != "gate_closed" || records[1]["unrecorded_steady_rounds"] != "1" {
		t.Fatalf("stable closed gate and a new generation: %v", records)
	}
	if err := gate.BeginCheck(); err != nil {
		t.Fatal(err)
	}
	if err := gate.SetFault(true); err != nil {
		t.Fatal(err)
	}
	s.monitorSafety()
	s.monitorSafety()
	records = monitorTimingRecords(t, s, "safety")
	if len(records) != 4 || records[2]["result"] != "gate_not_open" || records[3]["result"] != "gate_not_open" {
		t.Fatalf("fault rounds must be recorded: %v", records)
	}
}

func TestNetworkMonitorRecordsAllOuterStages(t *testing.T) {
	s := testServer(t)
	markTestVMRunning(t, s)
	previous := physicalProxyInterface
	physicalProxyInterface = func(context.Context) (string, error) {
		time.Sleep(30 * time.Millisecond)
		return "en0", nil
	}
	defer func() { physicalProxyInterface = previous }()
	var skipped int
	s.runNetworkMonitorTick(context.Background(), &skipped)
	records := monitorTimingRecords(t, s, "network")
	if len(records) != 1 {
		t.Fatalf("missing network round: %v", records)
	}
	for _, stage := range []string{"physical_interface", "physical_interface_apply", "proxy_health", "recovery", "subscriptions"} {
		if records[0][stage+"_ms"] == "" {
			t.Fatalf("missing %s timing: %v", stage, records[0])
		}
	}
	duration, err := strconv.Atoi(records[0]["physical_interface_ms"])
	if err != nil || duration < 30 {
		t.Fatalf("slow interface check was not attributed: %v", records[0])
	}
}

func TestSteadyMonitorRoundsAreSummarized(t *testing.T) {
	s := testServer(t)
	round := func(result string, duration time.Duration, until time.Time) {
		timing := &monitorTiming{started: time.Now().Add(-duration), result: result, until: until}
		s.recordMonitorTiming("network", timing)
	}
	for i := 0; i < 5; i++ {
		round("completed", 0, time.Time{})
	}
	round("operation_lock_busy", 0, time.Time{})
	round("operation_lock_busy", 0, time.Time{})
	round("completed", 0, time.Time{})
	round("completed", 0, time.Time{})
	round("completed", 3*time.Second, time.Time{})        // slow
	round("completed", 0, time.Now().Add(10*time.Second)) // short lease margin
	round("completed", 0, time.Now().Add(cage.GateLease)) // healthy, same result
	s.monitorTimingMu.Lock()
	last := s.monitorTimingLogs["network"]
	last.recorded = time.Now().Add(-monitorTimingQuietInterval)
	s.monitorTimingLogs["network"] = last
	s.monitorTimingMu.Unlock()
	round("completed", 0, time.Time{}) // periodic summary
	records := monitorTimingRecords(t, s, "network")
	var got []string
	for _, record := range records {
		got = append(got, record["result"]+":"+record["unrecorded_steady_rounds"])
	}
	want := []string{"completed:0", "operation_lock_busy:4", "operation_lock_busy:0", "completed:0", "completed:1", "completed:0", "completed:1"}
	if !slices.Equal(got, want) {
		t.Fatalf("records %v, want %v", got, want)
	}
}
