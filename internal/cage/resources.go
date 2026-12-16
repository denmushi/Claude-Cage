package cage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
	"github.com/Lee-xeo/Claude-Cage/internal/host"
	"github.com/Lee-xeo/Claude-Cage/internal/usererror"
)

// ResourceLimits keeps the existing host-share policy while replacing the fixed
// 4 GiB / 2 CPU defaults. Zero hardware observations keep those legacy defaults.
func ResourceLimits() (memoryGiB, cpus int) {
	memoryGiB, cpus = host.MemGiB(), host.CPUs()
	if memoryGiB <= 0 {
		memoryGiB = 4
	}
	if cpus <= 0 {
		cpus = 2
	}
	return host.Cap("memory", memoryGiB, io.Discard), vmCPULimit(runtime.GOOS, host.Cap("cpus", cpus, io.Discard))
}

// WindowsMaxCPUs bounds every VM on a Windows host, manual allocations
// included. QEMU's Windows event loop waits on all virtio queue notifiers with
// one WaitForMultipleObjects call (at most 64 handles), and the boot disk and
// the cloud-init SCSI controller each get one queue per vCPU: from 31 vCPUs
// QEMU aborts with "aio-win32.c: assertion failed: (count < 64)".
const WindowsMaxCPUs = 16

func vmCPULimit(goos string, cpus int) int {
	if goos == "windows" {
		return min(cpus, WindowsMaxCPUs)
	}
	return cpus
}

const resourceProbe = `LC_ALL=C; export LC_ALL
awk '/^(MemTotal|MemAvailable|SwapTotal|SwapFree):/ {print $1,$2}' /proc/meminfo
awk '/^(oom_kill|balloon_inflate|balloon_deflate) / {print $1,$2}' /proc/vmstat
printf 'page_size '; getconf PAGESIZE
awk 'NR==1 {print "memory_psi", $0}' /proc/pressure/memory 2>/dev/null || true
awk 'NR==1 {print "io_psi", $0}' /proc/pressure/io 2>/dev/null || true
head -n 1 /proc/stat
df -B1 --output=size,used,avail / 2>/dev/null | awk 'NR==2 {print "disk_root",$1,$2,$3}'
printf 'boot '; cat /proc/sys/kernel/random/boot_id`

type ResourceSample struct {
	Total             uint64  `json:"total_bytes"`
	Available         uint64  `json:"available_bytes"`
	SwapTotal         uint64  `json:"swap_total_bytes"`
	SwapFree          uint64  `json:"swap_free_bytes"`
	OOMKills          uint64  `json:"oom_kills"`
	Balloon           uint64  `json:"balloon_bytes"`
	Stall             float64 `json:"memory_stall_percent"`
	MemoryStall300    float64 `json:"memory_stall_300_percent,omitempty"`
	IOStall           float64 `json:"io_stall_percent,omitempty"`
	IOStall300        float64 `json:"io_stall_300_percent,omitempty"`
	DiskTotal         uint64  `json:"disk_total_bytes,omitempty"`
	DiskUsed          uint64  `json:"disk_used_bytes,omitempty"`
	DiskAvail         uint64  `json:"disk_avail_bytes,omitempty"`
	Boot              string  `json:"boot_id"`
	cpuTotal, cpuIdle uint64
}

func psiAverage(fields []string, name string) (float64, bool) {
	prefix := name + "="
	for _, value := range fields {
		if !strings.HasPrefix(value, prefix) {
			continue
		}
		v, err := strconv.ParseFloat(strings.TrimPrefix(value, prefix), 64)
		if err != nil || math.IsNaN(v) || v < 0 || v > 100 {
			return 0, false
		}
		return v, true
	}
	return 0, false
}

func parseResources(data []byte) (ResourceSample, error) {
	var s ResourceSample
	var inflated, deflated, pageSize uint64
	seen := map[string]bool{}
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		key := strings.TrimSuffix(f[0], ":")
		n, err := strconv.ParseUint(f[1], 10, 64)
		switch key {
		case "balloon_inflate", "balloon_deflate", "page_size":
			if err != nil || n > 1<<40 {
				return s, errors.New("invalid balloon observation")
			}
			if key == "balloon_inflate" {
				inflated = n
			}
			if key == "balloon_deflate" {
				deflated = n
			}
			if key == "page_size" {
				pageSize = n
			}
		case "MemTotal", "MemAvailable", "SwapTotal", "SwapFree", "oom_kill":
			if err != nil || n > 1<<40 {
				return s, errors.New("invalid guest resource observation")
			}
			seen[key] = true
			switch key {
			case "MemTotal":
				s.Total = n << 10
			case "MemAvailable":
				s.Available = n << 10
			case "SwapTotal":
				s.SwapTotal = n << 10
			case "SwapFree":
				s.SwapFree = n << 10
			case "oom_kill":
				s.OOMKills = n
			}
		case "some":
			if avg, ok := psiAverage(f[1:], "avg10"); ok {
				s.Stall = avg
			}
		case "memory_psi":
			if avg, ok := psiAverage(f[1:], "avg10"); ok {
				s.Stall = avg
			}
			if avg, ok := psiAverage(f[1:], "avg300"); ok {
				s.MemoryStall300 = avg
			}
		case "io_psi":
			if avg, ok := psiAverage(f[1:], "avg10"); ok {
				s.IOStall = avg
			}
			if avg, ok := psiAverage(f[1:], "avg300"); ok {
				s.IOStall300 = avg
			}
		case "boot":
			s.Boot = f[1]
		case "disk_root":
			if len(f) >= 4 {
				total, e1 := strconv.ParseUint(f[1], 10, 64)
				used, e2 := strconv.ParseUint(f[2], 10, 64)
				avail, e3 := strconv.ParseUint(f[3], 10, 64)
				if e1 == nil && e2 == nil && e3 == nil && total > 0 && used <= total {
					s.DiskTotal, s.DiskUsed, s.DiskAvail = total, used, avail
				}
			}
		case "cpu":
			// guest/guest_nice are already included in user/nice.
			for i := 1; i < len(f) && i <= 8; i++ {
				v, e := strconv.ParseUint(f[i], 10, 64)
				if e != nil {
					return s, e
				}
				s.cpuTotal += v
				if i == 4 || i == 5 {
					s.cpuIdle += v
				}
			}
		}
	}
	if !seen["MemAvailable"] || !seen["oom_kill"] || s.Total < 256<<20 || s.Available > s.Total || s.SwapFree > s.SwapTotal || len(s.Boot) != 36 || math.IsNaN(s.Stall) || s.Stall < 0 || s.Stall > 100 {
		return s, errors.New("incomplete guest resource observation")
	}
	if inflated != 0 || deflated != 0 {
		if inflated < deflated || pageSize < 4096 || pageSize > 65536 || pageSize&(pageSize-1) != 0 {
			return s, errors.New("invalid balloon counters")
		}
		s.Balloon = (inflated - deflated) * pageSize
	}
	return s, nil
}

type ResourceStatus struct {
	AutomaticAtStart bool            `json:"automatic_at_start,omitempty"`
	Version          int             `json:"version"`
	PID              int             `json:"pid"`
	UpdatedAt        time.Time       `json:"updated_at"`
	ObservedAt       time.Time       `json:"observed_at"`
	Maximum          uint64          `json:"maximum_bytes"`
	Target           uint64          `json:"target_bytes"`
	CPUs             int             `json:"cpus"`
	CPUPercent       float64         `json:"cpu_percent"`
	Guest            *ResourceSample `json:"guest,omitempty"`
	Pressure         bool            `json:"pressure"`
	HostPressure     bool            `json:"host_pressure"`
	Error            string          `json:"error,omitempty"`
}

const (
	// Require sustained host memory pressure before shrinking the guest balloon,
	// so transient host spikes do not cap guest headroom.
	hostPressureReclaimDelay = 10 * time.Second
	// Require host pressure to stay clear briefly before restoring an idle guest
	// to its full maximum, avoiding oscillation around the host pressure threshold.
	hostCalmRestoreDelay = 10 * time.Second
)

// memoryPolicy keeps the guest at its full configured maximum during normal
// operation so sudden bursts (such as opening multiple browser windows) use
// available capacity immediately without waiting on polling. It only shrinks
// the traditional balloon after sustained host memory pressure, and restores
// the full maximum in one step once host pressure clears.
// The requested target is not a measurement of the guest or host's resident RAM.
type memoryPolicy struct {
	maximum, target   uint64
	hostPressureSince time.Time
	hostCalmSince     time.Time
}

func (p *memoryPolicy) resetTimers() {
	p.hostPressureSince = time.Time{}
	p.hostCalmSince = time.Time{}
}

func (p *memoryPolicy) next(now time.Time, s ResourceSample, hostPressure bool) uint64 {
	const mib = uint64(1 << 20)
	used := s.Total - s.Available + s.SwapTotal - s.SwapFree
	reserve := max(uint64(1<<30), used/4)
	// Kernel bookkeeping and balloon pages are absent from MemTotal.
	desired := min(p.maximum, max(min(uint64(2<<30), p.maximum), ((used+reserve+256*mib+255*mib)/(256*mib))*(256*mib)))
	pressure := s.Available < max(uint64(512*mib), s.Total/8) || s.Stall >= 1
	if !hostPressure {
		p.hostPressureSince = time.Time{}
		if p.target >= p.maximum {
			p.hostCalmSince = time.Time{}
			return p.maximum
		}
		if pressure || desired > p.target {
			return p.maximum
		}
		if p.hostCalmSince.IsZero() {
			p.hostCalmSince = now
		}
		if now.Sub(p.hostCalmSince) >= hostCalmRestoreDelay {
			return p.maximum
		}
		return p.target
	}
	p.hostCalmSince = time.Time{}
	if pressure || desired+512*mib > p.target {
		p.hostPressureSince = time.Time{}
		return p.target
	}
	if p.hostPressureSince.IsZero() {
		p.hostPressureSince = now
	}
	if now.Sub(p.hostPressureSince) < hostPressureReclaimDelay {
		return p.target
	}
	// Never request another reclamation until the guest reflects the prior one.
	if s.Balloon < p.maximum-p.target {
		return p.target
	}
	// Reclaim a quarter of the excess per probe (at least 256 MiB) while the
	// host remains under sustained memory pressure.
	step := max(256*mib, (p.target-desired)/4/(256*mib)*(256*mib))
	return max(desired, p.target-step)
}

// StartResourceManager belongs to the VM hostagent, so closing a window cannot
// strand a small balloon target. stop joins the loop before the driver stops.
func StartResourceManager(parent context.Context, dir string, maximum uint64, cpus int, read func(context.Context, string) ([]byte, error), set func(context.Context, uint64) error) func() {
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	go func() {
		defer close(done)
		p := memoryPolicy{maximum: maximum, target: maximum}
		status := ResourceStatus{Version: 1, PID: os.Getpid(), Maximum: maximum, Target: maximum, CPUs: cpus}
		if configPath := os.Getenv(ConfigEnv); runtime.GOOS == "windows" && configPath != "" {
			allocation, err := LoadResourceAllocation(configPath)
			status.AutomaticAtStart = err == nil && allocation.Automatic
		}
		var previous ResourceSample
		var bootTotal uint64
		var lastError string
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			probeCtx, finish := context.WithTimeout(ctx, 3*time.Second)
			data, err := read(probeCtx, resourceProbe)
			finish()
			var sample ResourceSample
			if err == nil {
				sample, err = parseResources(data)
				if err == nil && sample.Total > maximum {
					err = errors.New("guest memory exceeds VM capacity")
				}
				if err == nil {
					if previous.Boot != sample.Boot {
						bootTotal = sample.Total
					}
					// Some Linux kernels keep MemTotal constant while balloon pages
					// count as used. Subtract them once, also accepting kernels that
					// reduce MemTotal. Balloon counters acknowledge each reclamation.
					if sample.Balloon >= bootTotal {
						err = errors.New("invalid balloon size")
					} else {
						sample.Total = min(sample.Total, bootTotal-sample.Balloon)
						if sample.Available > sample.Total {
							err = errors.New("inconsistent available memory")
						}
					}
				}
			}
			now := time.Now()
			detail := ""
			status.UpdatedAt, status.HostPressure = now, host.MemoryPressure()
			target := p.target
			if err != nil {
				p.resetTimers()
				cause := usererror.Reason(err)
				if cause == "" {
					cause = "环境未能返回完整有效的内存与 CPU 数据"
				}
				status.Error = "读取资源用量失败：" + cause + "。自动回收内存已暂停；若持续出现，请在设置中导出诊断包。"
				detail = fmt.Sprintf("%s: %v", status.Error, err)
				// A stalled guest may itself be out of memory. Restore its budget
				// without relying on a command that needs guest RAM to execute.
				if !status.HostPressure {
					target = maximum
				}
			} else {
				status.Error = ""
				status.ObservedAt, status.Guest = now, &sample
				status.Pressure = sample.Available < max(uint64(512<<20), sample.Total/8) || sample.Stall >= 1
				if previous.Boot == sample.Boot && sample.cpuTotal > previous.cpuTotal && sample.cpuIdle >= previous.cpuIdle {
					total, idle := sample.cpuTotal-previous.cpuTotal, sample.cpuIdle-previous.cpuIdle
					status.CPUPercent = 100 * float64(total-min(idle, total)) / float64(total)
				}
				if previous.Boot == sample.Boot && sample.OOMKills > previous.OOMKills {
					diagnostics.Log("warn", "resources", fmt.Sprintf("guest OOM kills increased by %d; available=%d target=%d maximum=%d", sample.OOMKills-previous.OOMKills, sample.Available, p.target, maximum))
				}
				if previous.Boot != sample.Boot {
					p.resetTimers()
				}
				target = p.next(now, sample, status.HostPressure)
				previous = sample
			}
			if ctx.Err() != nil {
				return
			}
			if target != p.target {
				changeCtx, finish := context.WithTimeout(ctx, 3*time.Second)
				e := set(changeCtx, target)
				finish()
				if e != nil {
					status.Error = "调整环境内存失败：虚拟机没有接受新的内存目标，当前分配保持不变。请在设置中导出诊断包。"
					detail = fmt.Sprintf("%s: %v", status.Error, e)
				} else {
					p.target, status.Target = target, target
					diagnostics.Log("info", "resources", fmt.Sprintf("memory target=%d maximum=%d", target, maximum))
				}
			}
			if detail != lastError {
				if detail != "" {
					diagnostics.Log("warn", "resources", detail)
				}
				lastError = detail
			}
			if e := writeResourceStatus(dir, status); e != nil && lastError != "status write failed" {
				diagnostics.Log("warn", "resources", "resource status write failed")
				lastError = "status write failed"
			}
		}
	}()
	return func() { cancel(); <-done }
}

func writeResourceStatus(dir string, status ResourceStatus) error {
	data, err := json.Marshal(status)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".resources-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = host.ProtectFile(f.Name()); err != nil {
		f.Close()
		return err
	}
	_, err = f.Write(data)
	err = errors.Join(err, f.Close())
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(dir, "cage-resources.json"))
}

func ReadResourceStatus(dir string) (ResourceStatus, error) {
	var status ResourceStatus
	f, err := os.Open(filepath.Join(dir, "cage-resources.json"))
	if err != nil {
		return status, err
	}
	defer f.Close()
	err = json.NewDecoder(io.LimitReader(f, 16384)).Decode(&status)
	if err == nil && (status.Version != 1 || time.Since(status.UpdatedAt) > 10*time.Second || time.Until(status.UpdatedAt) > 5*time.Second) {
		err = errors.New("resource observation expired")
	}
	return status, err
}
