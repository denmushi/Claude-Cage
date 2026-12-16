package workbench

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
)

// browserObservationFailureDetail is the redacted evidence recorded when a
// browser settings check cannot confirm timezone or language. It keeps a
// fixed failure stage and the guest memory and I/O sample from that moment.
func browserObservationFailureDetail(dir string, err error) string {
	stage, code := "unknown", "unclassified"
	var class classifiedBrowserError
	if errors.As(err, &class) {
		if class.stage != "" {
			stage = class.stage
		}
		if class.code != "" {
			code = class.code
		}
	} else if err != nil {
		code = strings.ReplaceAll(browserControlCode(err), ".", "_")
	}
	return fmt.Sprintf("failure_stage=%s failure_code=%s %s", stage, code, resourcePressureDetail(dir))
}

func resourcePressureDetail(dir string) string {
	status, err := cage.ReadResourceStatus(dir)
	return formatResourcePressure(status, err)
}

func formatResourcePressure(status cage.ResourceStatus, readErr error) string {
	if status.Guest == nil || status.ObservedAt.IsZero() {
		return fmt.Sprintf("resource_sample=unavailable host_pressure=%t", status.HostPressure)
	}
	age := time.Since(status.ObservedAt)
	freshness := "current"
	if readErr != nil || age > 15*time.Second || age < -5*time.Second {
		freshness = "stale"
	}
	if age < 0 {
		age = 0
	}
	guest := status.Guest
	return fmt.Sprintf("resource_sample=%s sample_age_ms=%d guest_available_kib=%d guest_total_kib=%d swap_free_kib=%d swap_total_kib=%d memory_stall_avg10=%s memory_stall_avg300=%s io_stall_avg10=%s io_stall_avg300=%s guest_pressure=%t host_pressure=%t",
		freshness, age.Milliseconds(), guest.Available>>10, guest.Total>>10, guest.SwapFree>>10, guest.SwapTotal>>10,
		formatPSI(guest.Stall), formatPSI(guest.MemoryStall300), formatPSI(guest.IOStall), formatPSI(guest.IOStall300),
		status.Pressure, status.HostPressure)
}

func formatPSI(v float64) string {
	if math.IsNaN(v) || v < 0 {
		v = 0
	}
	if v > 100 {
		v = 100
	}
	return strconv.FormatFloat(v, 'f', 2, 64)
}
