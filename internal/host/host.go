// Package host is what this machine can give a VM.
package host

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"

	"github.com/Lee-xeo/Claude-Cage/internal/paths"
	"github.com/pbnjay/memory"
)

// Executable returns the path for launching Cage again and locating its
// bundled resources. On macOS os.Executable can name the install-cli link,
// which may be removed or repointed while a controller is running. Linux
// already resolves the executable and Windows adds the app directory to PATH.
func Executable() (string, error) {
	exe, err := os.Executable()
	if err != nil || runtime.GOOS != "darwin" {
		return exe, err
	}
	return paths.Resolve(exe)
}

// A VM handed more CPU or RAM than the host can spare makes the host
// unusable while the agent runs, unattended, for a while. So a --cpus or
// --memory above this host's share is clamped to it, out loud. The share is
// half the host by default: a policy, which AGENT_VM_HOST_SHARE overrides
// (1: the whole host).

// CPUs is the host's CPU count, 0 when it cannot be told.
var CPUs = func() int { return runtime.NumCPU() }

// MemGiB is the host's RAM in GiB, 0 when it cannot be told.
var MemGiB = func() int { return int(memory.TotalMemory() >> 30) }

// WindowsAvailableMemory returns the physical bytes available for a new QEMU
// process. A zero observation leaves the normal host-share policy in effect.
var WindowsAvailableMemory = func() uint64 {
	if runtime.GOOS == "windows" {
		return memory.FreeMemory()
	}
	return 0
}

// WindowsCommitAvailable returns the bytes Windows can still commit system
// wide (commit limit minus commit charge) and whether they could be read.
// It is separate from physical memory: QEMU commits the guest RAM up front,
// so a host with plenty of free RAM still fails to start a guest when the
// commit limit is nearly reached. Known with 0 bytes is a real, exhausted
// headroom; not known leaves the physical sample alone in effect.
var WindowsCommitAvailable = windowsCommitAvailable

// commitHeadroom converts GetPerformanceInfo page counts to bytes.
func commitHeadroom(limitPages, totalPages, pageSize uint64) (uint64, bool) {
	if limitPages == 0 || pageSize == 0 {
		return 0, false
	}
	if totalPages >= limitPages {
		return 0, true
	}
	return (limitPages - totalPages) * pageSize, true
}

var positiveRe = regexp.MustCompile(`^[1-9][0-9]*$`)

// Divisor is the number the host's resources are divided by to get a VM's
// share: AGENT_VM_HOST_SHARE, or 2 when it is unset or is not a positive
// integer. In the second case invalid is true and bad is what the variable
// holds.
func Divisor() (div int, bad string, invalid bool) {
	s, ok := os.LookupEnv("AGENT_VM_HOST_SHARE")
	if !ok {
		return 2, "", false
	}
	if n, err := strconv.Atoi(s); err == nil && positiveRe.MatchString(s) {
		return n, "", false
	}
	return 2, s, true
}

// share is the share of total this host gives a VM, never below floor.
func share(total, floor int, warn io.Writer) int {
	div, bad, invalid := Divisor()
	if invalid {
		fmt.Fprintf(warn, "Warning: AGENT_VM_HOST_SHARE='%s' is not a positive integer; using 2.\n", bad)
	}
	return max(total/div, floor)
}

// Cap is the value of --cpus (kind "cpus") or --memory ("memory", GiB) to
// apply: above this host's share, clamped, with a notice; else as asked. 0
// (nothing asked) and a host that cannot be read leave it alone: guessing
// low would hand a 1-CPU VM to a 64-core host.
func Cap(kind string, val int, warn io.Writer) int {
	if val == 0 {
		return 0
	}
	total, floor := 0, 0
	switch kind {
	case "cpus":
		total, floor = CPUs(), 1
	case "memory":
		total, floor = MemGiB(), 2
	default:
		return val
	}
	if total <= 0 {
		return val
	}
	if s := share(total, floor, warn); val > s {
		fmt.Fprintf(warn, "Note: --%s %d exceeds this host's share (%d detected); using %d.\n", kind, val, total, s)
		return s
	}
	return val
}

// FreeGiB reports available space on the physical volume where dir will
// be created. A first-run Lima home can be a missing child of a junction.
func FreeGiB(dir string) (int, bool) {
	for {
		real, err := paths.Resolve(dir)
		if err == nil {
			return freeGiB(real)
		}
		if !os.IsNotExist(err) {
			return 0, false
		}
		if _, err = os.Lstat(dir); !os.IsNotExist(err) {
			return 0, false
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return 0, false
		}
		dir = parent
	}
}

// WarnDiskSpace warns when the file system of dir has less free space than
// a disk of want GiB. Disks are sparse, allocated as they fill: a warning,
// not an error.
func WarnDiskSpace(dir string, want int, warn io.Writer) {
	if want == 0 {
		return
	}
	free, ok := FreeGiB(dir)
	if ok && free < want {
		fmt.Fprintf(warn, "Warning: ~%d GiB free for a %d GiB VM disk (sparse: allocated as used).\n", free, want)
	}
}
