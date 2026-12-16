package cage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
	"github.com/Lee-xeo/Claude-Cage/internal/host"
)

func TestResourceLimitsUseExistingHostShare(t *testing.T) {
	oldMem, oldCPU := host.MemGiB, host.CPUs
	t.Cleanup(func() { host.MemGiB, host.CPUs = oldMem, oldCPU })
	for _, tc := range []struct{ memory, cpu, wantMemory, wantCPU int }{{24, 10, 12, 5}, {8, 4, 4, 2}, {4, 2, 2, 1}, {0, 0, 4, 2}} {
		host.MemGiB = func() int { return tc.memory }
		host.CPUs = func() int { return tc.cpu }
		t.Setenv("AGENT_VM_HOST_SHARE", "2")
		memory, cpus := ResourceLimits()
		if memory != tc.wantMemory || cpus != tc.wantCPU {
			t.Fatal(tc, memory, cpus)
		}
	}
}

func TestWindowsVMCPUsStayBelowQEMUEventLimit(t *testing.T) {
	for _, tc := range []struct {
		goos       string
		share, cpu int
	}{{"windows", 96, 16}, {"windows", 32, 16}, {"windows", 16, 16}, {"windows", 4, 4}, {"linux", 96, 96}, {"darwin", 32, 32}} {
		if got := vmCPULimit(tc.goos, tc.share); got != tc.cpu {
			t.Fatalf("%s host with a %d CPU share: %d vCPUs", tc.goos, tc.share, got)
		}
	}
	oldMem, oldCPU := host.MemGiB, host.CPUs
	t.Cleanup(func() { host.MemGiB, host.CPUs = oldMem, oldCPU })
	t.Setenv("AGENT_VM_HOST_SHARE", "2")
	host.MemGiB = func() int { return 64 }
	host.CPUs = func() int { return 192 }
	want := vmCPULimit(runtime.GOOS, 96)
	for _, a := range []ResourceAllocation{{Automatic: true}, {MemoryGiB: 8, CPUs: want}} {
		if _, cpus, err := a.Limits(HostMemory{}); err != nil || cpus != want {
			t.Fatalf("%+v on a 192-thread host: %d %v", a, cpus, err)
		}
	}
	// A larger value saved earlier never reaches the VM, and still starts it.
	if _, cpus, err := (ResourceAllocation{MemoryGiB: 8, CPUs: want + 1}).Limits(HostMemory{}); err != nil || cpus != want {
		t.Fatalf("a saved %d vCPUs gave %d %v, want the host's %d", want+1, cpus, err, want)
	}
}

func TestResourceFailuresKeepDiagnosticCausePrivate(t *testing.T) {
	profile := t.TempDir()
	previous := diagnostics.Default()
	diagnostics.SetDefault(diagnostics.New(profile))
	t.Cleanup(func() { diagnostics.SetDefault(previous) })
	dir := t.TempDir()
	var attempts int
	stop := StartResourceManager(context.Background(), dir, 4<<30, 2, func(context.Context, string) ([]byte, error) {
		attempts++
		if attempts <= 2 {
			return nil, errors.New("resource probe execution failed: exit status 255; stderr=getsockname failed: Not a socket; token=private-probe-token")
		}
		return []byte("invalid metrics"), nil
	}, func(context.Context, uint64) error { t.Error("failed sample changed memory target"); return nil })
	defer stop()
	deadline := time.Now().Add(9 * time.Second)
	var log []byte
	for time.Now().Before(deadline) {
		log, _ = os.ReadFile(filepath.Join(profile, "logs", "events.jsonl"))
		if strings.Contains(string(log), "incomplete guest resource observation") {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !strings.Contains(string(log), "Not a socket") || !strings.Contains(string(log), "incomplete guest resource observation") {
		t.Fatalf("failure causes missing from diagnostics: %s", log)
	}
	if strings.Contains(string(log), "private-probe-token") || strings.Count(string(log), "Not a socket") != 1 {
		t.Fatalf("secret leaked or repeated failure flooded log: %s", log)
	}
	status, err := ReadResourceStatus(dir)
	if err != nil || !strings.Contains(status.Error, "自动回收内存已暂停") || strings.Contains(status.Error, "Not a socket") || strings.Contains(status.Error, "private-probe-token") {
		t.Fatalf("technical detail escaped to resource status: %+v %v", status, err)
	}
}

func TestMemoryPolicyKeepsMaximumWhenHostIsCalmAndReclaimsUnderHostPressure(t *testing.T) {
	now := time.Now()
	gib := uint64(1 << 30)
	p := memoryPolicy{maximum: 12 * gib, target: 12 * gib}
	idle := ResourceSample{Total: 12*gib - 128<<20, Available: 10 * gib}

	// Regression: an idle guest must never be shrunk when the host is not under
	// memory pressure, so sudden bursts (e.g. launching multiple Chrome windows)
	// immediately use the full VM budget instead of hitting a balloon wall.
	for _, elapsed := range []time.Duration{0, 30 * time.Second, 5 * time.Minute, time.Hour} {
		if got := p.next(now.Add(elapsed), idle, false); got != p.maximum {
			t.Fatalf("idle guest shrunk to %d after %v without host pressure", got, elapsed)
		}
	}

	// Sustained host memory pressure reclaims excess guest headroom after the
	// grace window, gated on guest balloon acknowledgement.
	pressureStart := now.Add(time.Hour)
	if got := p.next(pressureStart, idle, true); got != p.maximum {
		t.Fatalf("immediate shrink under host pressure: %d", got)
	}
	if got := p.next(pressureStart.Add(hostPressureReclaimDelay-time.Second), idle, true); got != p.maximum {
		t.Fatalf("premature shrink under host pressure: %d", got)
	}
	next := p.next(pressureStart.Add(hostPressureReclaimDelay), idle, true)
	if next >= p.maximum-256<<20 || next < 2*gib {
		t.Fatalf("unexpected reclamation step under host pressure: %d", next)
	}
	p.target = next
	if got := p.next(pressureStart.Add(hostPressureReclaimDelay+2*time.Second), idle, true); got != next {
		t.Fatalf("repeated shrink before guest acknowledgement: %d", got)
	}
	idle.Total -= p.maximum - next
	idle.Available -= p.maximum - next
	idle.Balloon = p.maximum - next
	further := p.next(pressureStart.Add(hostPressureReclaimDelay+4*time.Second), idle, true)
	if further >= next {
		t.Fatalf("no further reclamation after acknowledgement: %d >= %d", further, next)
	}
	p.target = further

	// While the host remains under pressure, a busy guest must neither grow nor
	// shrink further, and guest pressure resets the host-pressure shrink timer.
	busy := ResourceSample{Total: p.target - 128<<20, Available: 128 << 20, Balloon: p.maximum - p.target}
	if got := p.next(pressureStart.Add(hostPressureReclaimDelay+6*time.Second), busy, true); got != p.target {
		t.Fatalf("busy guest changed target under host pressure: got %d want %d", got, p.target)
	}
	idle.Total = p.target - 128<<20
	idle.Available = p.target - 2*gib
	idle.Balloon = p.maximum - p.target
	if got := p.next(pressureStart.Add(hostPressureReclaimDelay+8*time.Second), idle, true); got != p.target {
		t.Fatalf("shrunk immediately after guest burst subsided: got %d want %d", got, p.target)
	}
}

func TestResourcesRejectIncompleteOrImpossibleObservation(t *testing.T) {
	valid := "MemTotal: 4000000\nMemAvailable: 2000000\nSwapTotal: 1000\nSwapFree: 500\noom_kill 3\nsome avg10=0.50 avg60=0.0 total=2\ncpu 10 0 5 20 2 0 0 0 0 0\nboot 12345678-1234-1234-1234-123456789012\n"
	s, err := parseResources([]byte(valid))
	if err != nil || s.Available != 2000000<<10 || s.OOMKills != 3 || s.Stall != .5 {
		t.Fatal(s, err)
	}
	withIO := valid + "memory_psi some avg10=1.25 avg60=4.00 avg300=40.50 total=9\nio_psi some avg10=12.00 avg60=20.00 avg300=50.00 total=3\n"
	ioSample, err := parseResources([]byte(withIO))
	if err != nil || ioSample.Stall != 1.25 || ioSample.MemoryStall300 != 40.5 || ioSample.IOStall != 12 || ioSample.IOStall300 != 50 {
		t.Fatalf("memory and I/O pressure were not kept: %+v %v", ioSample, err)
	}
	if _, err := parseResources([]byte(withIO + "io_psi some avg10=nope avg300=400\n")); err != nil {
		t.Fatal("optional I/O pressure rejected the memory sample", err)
	}
	balloon, err := parseResources([]byte(valid + "balloon_inflate 131072\nballoon_deflate 65536\npage_size 4096\n"))
	if err != nil || balloon.Balloon != 256<<20 {
		t.Fatal("balloon acknowledgement lost", balloon, err)
	}
	for _, invalid := range []string{strings.Replace(valid, "MemAvailable: 2000000", "MemAvailable: 5000000", 1), strings.Replace(valid, "MemAvailable: 2000000\n", "", 1), strings.Replace(valid, "oom_kill 3\n", "", 1), strings.Replace(valid, "SwapFree: 500", "SwapFree: 1001", 1)} {
		if _, err := parseResources([]byte(invalid)); err == nil {
			t.Fatal("accepted invalid sample")
		}
	}
}

func TestResourceManagerCancellationAndFreshness(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	stop := StartResourceManager(ctx, t.TempDir(), 4<<30, 2, func(context.Context, string) ([]byte, error) {
		t.Error("read after cancellation")
		return nil, fmt.Errorf("unused")
	}, func(context.Context, uint64) error { t.Error("change after cancellation"); return nil })
	done := make(chan struct{})
	go func() { stop(); stop(); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("stop did not join")
	}
	dir := t.TempDir()
	for _, age := range []time.Duration{0, 11 * time.Second} {
		if err := writeResourceStatus(dir, ResourceStatus{Version: 1, UpdatedAt: time.Now().Add(-age)}); err != nil {
			t.Fatal(err)
		}
		_, err := ReadResourceStatus(dir)
		if (err != nil) != (age > 0) {
			t.Fatal(age, err)
		}
	}
}

func TestAutomaticAllocationIsCappedButManualKeepsHostShare(t *testing.T) {
	oldMem, oldCPU := host.MemGiB, host.CPUs
	t.Cleanup(func() { host.MemGiB, host.CPUs = oldMem, oldCPU })
	t.Setenv("AGENT_VM_HOST_SHARE", "2")
	host.CPUs = func() int { return 10 }
	for _, tc := range []struct{ host, automatic, share int }{{64, 8, 32}, {24, 8, 12}, {16, 8, 8}, {8, 4, 4}, {4, 2, 2}} {
		host.MemGiB = func() int { return tc.host }
		memory, _, err := ResourceAllocation{Automatic: true}.Limits(HostMemory{})
		if err != nil || memory != tc.automatic {
			t.Fatalf("automatic on %d GiB host: %d %v", tc.host, memory, err)
		}
		if share, _ := ResourceLimits(); share != tc.share {
			t.Fatalf("share on %d GiB host: %d", tc.host, share)
		}
		memory, _, err = ResourceAllocation{MemoryGiB: tc.share, CPUs: 2}.Limits(HostMemory{})
		if err != nil || memory != tc.share {
			t.Fatalf("manual allocation up to the host share rejected: %d %v", memory, err)
		}
	}
}

// fakeHostMemory stands in for both Windows samples until the test ends.
type fakeHostMemory struct {
	physical, commit uint64
	commitKnown      bool
}

func setHostMemory(t *testing.T) *fakeHostMemory {
	t.Helper()
	oldAvailable, oldCommit := host.WindowsAvailableMemory, host.WindowsCommitAvailable
	t.Cleanup(func() { host.WindowsAvailableMemory, host.WindowsCommitAvailable = oldAvailable, oldCommit })
	f := &fakeHostMemory{}
	host.WindowsAvailableMemory = func() uint64 { return f.physical }
	host.WindowsCommitAvailable = func() (uint64, bool) { return f.commit, f.commitKnown }
	return f
}

func TestWindowsStartMemoryAt16VCPUs(t *testing.T) {
	oldMem, oldCPU := host.MemGiB, host.CPUs
	t.Cleanup(func() { host.MemGiB, host.CPUs = oldMem, oldCPU })
	t.Setenv("AGENT_VM_HOST_SHARE", "2")
	host.MemGiB = func() int { return 15 }
	host.CPUs = func() int { return 32 }
	sample := setHostMemory(t)
	auto := ResourceAllocation{Automatic: true}
	for _, tc := range []struct {
		available uint64
		want      int
	}{
		{10 << 30, 7}, {6042 << 20, 4}, {3 << 30, 2}, {0, 7},
	} {
		sample.physical = tc.available
		if mem, cpu, err := auto.StartLimits(io.Discard); err != nil || mem != tc.want || cpu != 16 {
			t.Fatalf("available %d: got %d GiB / %d vCPU, %v", tc.available, mem, cpu, err)
		}
	}
	sample.physical = 3<<30 - 1
	if _, _, err := auto.StartLimits(io.Discard); err == nil || !strings.HasPrefix(err.Error(), WindowsStartupMemoryLow) {
		t.Fatalf("minimum allocation would consume the reserve, got %v", err)
	}
	if mem, cpu, err := (ResourceAllocation{MemoryGiB: 7, CPUs: 16}).StartLimits(io.Discard); err != nil || mem != 7 || cpu != 16 {
		t.Fatalf("manual allocation changed: %d GiB / %d vCPU, %v", mem, cpu, err)
	}
}

// #1737: a manual retry may use the host reserve, but it must never
// be offered when the guest itself won't fit or commit headroom is uncertain.
func TestWindowsManualMemorySuggestion(t *testing.T) {
	for _, tc := range []struct {
		physical, commit uint64
		known, suggest   bool
	}{
		{2 << 30, 3 << 30, true, true},
		{3<<30 - 1, 20 << 30, true, true},
		{2<<30 - 1, 20 << 30, true, false},
		{2 << 30, 3<<30 - 1, true, false},
		{2 << 30, 20 << 30, false, false},
	} {
		m := HostMemory{Physical: tc.physical, Commit: tc.commit, CommitKnown: tc.known}
		err := m.StartupShortfall()
		if err == nil || !strings.HasPrefix(err.Error(), WindowsStartupMemoryLow) || strings.Contains(err.Error(), "手动") != tc.suggest {
			t.Errorf("wrong automatic startup advice for %+v: %v", m, err)
		}
	}
}

// Issue #1395: 31.78 GiB host, 17.83 GiB physical available but only about
// 2.1 GiB commit headroom; the automatic 8 GiB guest failed in QEMU.
func TestWindowsStartMemoryFollowsCommitHeadroom(t *testing.T) {
	oldMem, oldCPU := host.MemGiB, host.CPUs
	t.Cleanup(func() { host.MemGiB, host.CPUs = oldMem, oldCPU })
	t.Setenv("AGENT_VM_HOST_SHARE", "2")
	host.MemGiB = func() int { return 31 }
	host.CPUs = func() int { return 16 }
	sample := setHostMemory(t)
	auto := ResourceAllocation{Automatic: true}
	const physical = 18257 << 20 // 17.83 GiB

	sample.physical, sample.commit, sample.commitKnown = physical, 2150<<20, true
	_, _, err := auto.StartLimits(io.Discard)
	if err == nil || !strings.HasPrefix(err.Error(), WindowsCommitLow) {
		t.Fatalf("reported host must stop before QEMU on commit headroom, got %v", err)
	}
	for _, part := range []string{"瞬时采样", "可用物理内存 17.8 GiB", "系统提交余量", "2.1 GiB"} {
		if !strings.Contains(err.Error(), part) {
			t.Fatalf("error does not name %q: %v", part, err)
		}
	}

	for _, tc := range []struct {
		name     string
		physical uint64
		commit   uint64
		known    bool
		want     int
	}{
		{"after the page file grew", physical, 12 << 30, true, 8},
		{"commit is the smaller sample", physical, 6656 << 20, true, 5},
		{"physical is the smaller sample", 6042 << 20, 20 << 30, true, 4},
		{"exactly the minimum plus reserve", physical, 3 << 30, true, 2},
		{"commit not readable falls back to physical", physical, 0, false, 8},
		{"commit not readable, physical small", 6042 << 20, 0, false, 4},
		{"physical not readable falls back to commit", 0, 6656 << 20, true, 5},
		{"nothing readable keeps the old ceiling", 0, 0, false, 8},
	} {
		sample.physical, sample.commit, sample.commitKnown = tc.physical, tc.commit, tc.known
		if mem, _, err := auto.StartLimits(io.Discard); err != nil || mem != tc.want {
			t.Errorf("%s: got %d GiB, %v; want %d GiB", tc.name, mem, err, tc.want)
		}
	}

	for _, tc := range []struct {
		name             string
		physical, commit uint64
		known            bool
		want             string
	}{
		{"commit below minimum plus reserve", physical, 3<<30 - 1, true, WindowsCommitLow},
		{"commit really zero", physical, 0, true, WindowsCommitLow},
		{"commit zero, physical not readable", 0, 0, true, WindowsCommitLow},
		{"physical low is reported as physical", 2 << 30, 20 << 30, true, WindowsStartupMemoryLow},
		{"physical low first when both are low", 2 << 30, 1 << 30, true, WindowsStartupMemoryLow},
	} {
		sample.physical, sample.commit, sample.commitKnown = tc.physical, tc.commit, tc.known
		if _, _, err := auto.StartLimits(io.Discard); err == nil || !strings.HasPrefix(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want %s", tc.name, err, tc.want)
		}
	}

	// A manual limit is the user's: never lowered or refused by the sample,
	// only noted when the sample looks too small for it.
	manual := ResourceAllocation{MemoryGiB: 8, CPUs: 4}
	for _, tc := range []struct {
		name             string
		physical, commit uint64
		known            bool
		note             bool
	}{
		{"reported host", physical, 2150 << 20, true, true},
		{"commit really zero", physical, 0, true, true},
		{"enough of both", physical, 12 << 30, true, false},
		{"nothing readable", 0, 0, false, false},
	} {
		sample.physical, sample.commit, sample.commitKnown = tc.physical, tc.commit, tc.known
		var warn strings.Builder
		mem, cpus, err := manual.StartLimits(&warn)
		if err != nil || mem != 8 || cpus != 4 {
			t.Errorf("%s: manual allocation changed to %d GiB / %d vCPU, %v", tc.name, mem, cpus, err)
		}
		if got := strings.Contains(warn.String(), "Note:"); got != tc.note {
			t.Errorf("%s: note %v, want %v: %q", tc.name, got, tc.note, warn.String())
		}
	}

	// The settings page recommends from the same comparison.
	share, _ := ResourceLimits()
	if got := AutomaticMemoryGiB(share, HostMemory{Physical: physical, Commit: 0, CommitKnown: true}); got != MinGuestMemoryGiB {
		t.Fatalf("exhausted commit recommended %d GiB", got)
	}
	if got := AutomaticMemoryGiB(share, HostMemory{Physical: physical}); got != AutomaticMemoryCapGiB {
		t.Fatalf("unknown commit recommended %d GiB", got)
	}
}

func TestMemoryPolicyRestoresMaximumInOneStepAfterHostPressureClears(t *testing.T) {
	now := time.Now()
	gib := uint64(1 << 30)
	maximum := 16 * gib

	// Once host pressure clears, any guest pressure or growing usage restores the
	// full maximum immediately in one step instead of ramping across multiple probes.
	for _, tc := range []struct {
		name   string
		sample ResourceSample
	}{
		{"mild stall", ResourceSample{Total: 4*gib - 128<<20, Available: 600 << 20, Stall: 1.5, Balloon: 12 * gib}},
		{"low available", ResourceSample{Total: 4*gib - 128<<20, Available: 400 << 20, Balloon: 12 * gib}},
		{"growing demand", ResourceSample{Total: 4*gib - 128<<20, Available: 900 << 20, Balloon: 12 * gib}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := memoryPolicy{maximum: maximum, target: 4 * gib}
			if got := p.next(now, tc.sample, false); got != maximum {
				t.Fatalf("got %d, want full maximum %d in one step", got, maximum)
			}
		})
	}

	// Even when the guest stays idle after host pressure clears, the policy waits
	// out the calm hysteresis window and then restores the full maximum automatically.
	p := memoryPolicy{maximum: maximum, target: 4 * gib}
	idle := ResourceSample{Total: 4*gib - 128<<20, Available: 2500 << 20, Balloon: 12 * gib}
	if got := p.next(now, idle, false); got != 4*gib {
		t.Fatalf("restored before calm hysteresis: %d", got)
	}
	if got := p.next(now.Add(hostCalmRestoreDelay-time.Second), idle, false); got != 4*gib {
		t.Fatalf("restored prematurely during calm hysteresis: %d", got)
	}
	// A transient return of host pressure resets the calm hysteresis timer.
	if got := p.next(now.Add(hostCalmRestoreDelay-time.Second), idle, true); got != 4*gib {
		t.Fatalf("changed target on brief host pressure return: %d", got)
	}
	calmAgain := now.Add(hostCalmRestoreDelay)
	if got := p.next(calmAgain, idle, false); got != 4*gib {
		t.Fatalf("restored immediately after host pressure flickered: %d", got)
	}
	if got := p.next(calmAgain.Add(hostCalmRestoreDelay), idle, false); got != maximum {
		t.Fatalf("did not restore maximum after sustained calm: got %d want %d", got, maximum)
	}

	// Sustained host pressure still reclaims idle memory steadily toward desired.
	p = memoryPolicy{maximum: maximum, target: maximum}
	balloon, elapsed := uint64(0), 0
	for ; elapsed <= 60 && p.target > 3*gib; elapsed += 2 {
		total := maximum - balloon
		target := p.next(now.Add(time.Duration(elapsed)*time.Second), ResourceSample{Total: total, Available: total - gib, Balloon: balloon}, true)
		p.target, balloon = target, maximum-target
	}
	if p.target > 3*gib || elapsed > 60 {
		t.Fatalf("host pressure reclamation left %d after %d seconds", p.target, elapsed)
	}
}
