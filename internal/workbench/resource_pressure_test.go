package workbench

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
)

func TestBrowserObservationFailureDetailRecordsStageAndPressure(t *testing.T) {
	s := testServer(t)
	now := time.Now()
	status := cage.ResourceStatus{
		Version: 1, UpdatedAt: now, ObservedAt: now, Pressure: true,
		Guest: &cage.ResourceSample{
			Total: 8 << 30, Available: 300 << 20, SwapTotal: 1900 << 20, SwapFree: 20 << 20,
			Stall: 12.5, MemoryStall300: 40, IOStall: 20, IOStall300: 50,
		},
	}
	if err := writePrivate(filepath.Join(s.instanceDir(), "cage-resources.json"), status); err != nil {
		t.Fatal(err)
	}
	secret := errors.New("Browser command timed out: Target.attachToTarget /home/cage/secret-token")
	detail := browserObservationFailureDetail(s.instanceDir(), browserProbeError{withAuditClass(secret, "attach_target", "cdp_timeout")})
	for _, want := range []string{
		"failure_stage=attach_target", "failure_code=cdp_timeout", "resource_sample=current",
		"guest_pressure=true", "guest_available_kib=307200", "io_stall_avg300=50.00", "memory_stall_avg10=12.50",
	} {
		if !strings.Contains(detail, want) {
			t.Fatalf("missing %s in %s", want, detail)
		}
	}
	if strings.Contains(detail, "secret-token") || strings.Contains(detail, "/home") {
		t.Fatalf("raw audit text entered the diagnostic: %s", detail)
	}
	old := browserObservationFailureDetail(s.instanceDir(), browserProbeError{secret})
	if !strings.Contains(old, "failure_stage=unknown") || !strings.Contains(old, "failure_code=browser_control_unavailable") || strings.Contains(old, "secret-token") {
		t.Fatalf("older guest error was not reduced to a fixed code: %s", old)
	}
	status.ObservedAt = now.Add(-time.Minute)
	status.UpdatedAt = now.Add(-time.Minute)
	if err := writePrivate(filepath.Join(s.instanceDir(), "cage-resources.json"), status); err != nil {
		t.Fatal(err)
	}
	stale := resourcePressureDetail(s.instanceDir())
	if !strings.Contains(stale, "resource_sample=stale") || !strings.Contains(stale, "io_stall_avg300=50.00") {
		t.Fatalf("stale sample was dropped: %s", stale)
	}
	if missing := resourcePressureDetail(t.TempDir()); !strings.Contains(missing, "resource_sample=unavailable") {
		t.Fatalf("missing sample was described as a measurement: %s", missing)
	}
}
