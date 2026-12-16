package host

import (
	"runtime"
	"testing"
)

func TestCommitHeadroom(t *testing.T) {
	const page = 4096
	for _, tc := range []struct {
		name               string
		limit, total, size uint64
		want               uint64
		known              bool
	}{
		// Issue #1395: a 33.78 GiB commit limit with ~2.1 GiB left.
		{"reported host", 34591 << 20 / page, (34591 - 2150) << 20 / page, page, 2150 << 20, true},
		{"exhausted is a real zero", 100, 100, page, 0, true},
		{"over the limit is a real zero", 100, 101, page, 0, true},
		{"no limit is unknown", 0, 0, page, 0, false},
		{"no page size is unknown", 100, 10, 0, 0, false},
	} {
		got, known := commitHeadroom(tc.limit, tc.total, tc.size)
		if got != tc.want || known != tc.known {
			t.Errorf("%s: got %d/%v, want %d/%v", tc.name, got, known, tc.want, tc.known)
		}
	}
}

// The real read-only sample: present on Windows, absent elsewhere.
func TestWindowsCommitAvailableSample(t *testing.T) {
	got, known := WindowsCommitAvailable()
	if runtime.GOOS != "windows" {
		if known || got != 0 {
			t.Fatalf("non-Windows host reported commit headroom %d/%v", got, known)
		}
		return
	}
	if !known {
		t.Fatal("GetPerformanceInfo commit counters were not readable")
	}
	t.Logf("commit headroom %.1f GiB", float64(got)/(1<<30))
}
