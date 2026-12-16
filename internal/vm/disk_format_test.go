package vm

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

// #1653: Get reads which format the disk a driver made has, so setup can
// tell a build another driver began.
func TestDiskFormatOfInstanceFolder(t *testing.T) {
	dir := t.TempDir()
	if got := diskFormat(dir); got != "" {
		t.Fatalf("no disk yet: %q", got)
	}
	// A qcow2 v2 header, as QEMU's disk from the downloaded image has: one
	// 64 KiB cluster, its one-entry L1 table in the next.
	header := make([]byte, 72)
	copy(header, "QFI\xfb")
	binary.BigEndian.PutUint32(header[4:], 2)      // version
	binary.BigEndian.PutUint32(header[20:], 16)    // cluster bits
	binary.BigEndian.PutUint64(header[24:], 1<<20) // size
	binary.BigEndian.PutUint32(header[36:], 1)     // L1 size
	binary.BigEndian.PutUint64(header[40:], 1<<16) // L1 table offset
	disk := make([]byte, 1<<16+8)
	copy(disk, header)
	if err := os.WriteFile(filepath.Join(dir, "disk"), disk, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := diskFormat(dir); got != "qcow2" {
		t.Fatalf("qcow2 disk read as %q", got)
	}
	if err := os.WriteFile(filepath.Join(dir, "disk"), make([]byte, 1<<16), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := diskFormat(dir); got != "raw" {
		t.Fatalf("raw disk read as %q", got)
	}
}

func TestDiskFromOtherDriver(t *testing.T) {
	for _, c := range []struct {
		vmType, format string
		other          bool
	}{
		{"vz", "qcow2", true},
		{"vz", "raw", false},
		{"vz", "asif", false},
		{"qemu", "qcow2", false},
		{"qemu", "raw", true},
		{"vz", "", false},
		{"qemu", "", false},
		{"wsl2", "raw", false},
	} {
		if got := (&Instance{VMType: c.vmType, DiskFormat: c.format}).DiskFromOtherDriver(); got != c.other {
			t.Errorf("%s with a %q disk: %v, want %v", c.vmType, c.format, got, c.other)
		}
	}
}
