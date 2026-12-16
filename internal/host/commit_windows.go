package host

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

var getPerformanceInfo = windows.NewLazySystemDLL("kernel32.dll").NewProc("K32GetPerformanceInfo")

// performanceInformation is PERFORMANCE_INFORMATION from psapi.h. The
// commit and physical counters are in pages of PageSize bytes.
type performanceInformation struct {
	cb                uint32
	CommitTotal       uintptr
	CommitLimit       uintptr
	CommitPeak        uintptr
	PhysicalTotal     uintptr
	PhysicalAvailable uintptr
	SystemCache       uintptr
	KernelTotal       uintptr
	KernelPaged       uintptr
	KernelNonpaged    uintptr
	PageSize          uintptr
	HandleCount       uint32
	ProcessCount      uint32
	ThreadCount       uint32
}

// windowsCommitAvailable reads the system commit counters; it changes
// nothing.
func windowsCommitAvailable() (uint64, bool) {
	if getPerformanceInfo.Find() != nil {
		return 0, false
	}
	var info performanceInformation
	info.cb = uint32(unsafe.Sizeof(info))
	if r, _, _ := getPerformanceInfo.Call(uintptr(unsafe.Pointer(&info)), uintptr(info.cb)); r == 0 {
		return 0, false
	}
	return commitHeadroom(uint64(info.CommitLimit), uint64(info.CommitTotal), uint64(info.PageSize))
}
