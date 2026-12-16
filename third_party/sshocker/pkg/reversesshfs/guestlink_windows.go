package reversesshfs

import (
	"encoding/binary"
	"errors"
	"os"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"github.com/pkg/sftp"
	"golang.org/x/sys/windows"
)

// A guest link is a regular file on Windows. FILE_ATTRIBUTE_SYSTEM is a
// cheap hint for directory scans. The named EA holds the unmodified POSIX
// target and is set atomically with FILE_CREATE, so it moves and is deleted
// along with the file. The SFTP client cannot read or write EAs as file data.
const (
	guestLinkEA        = "SSHFS.SYMLINK"
	guestExecEA        = "SSHFS.EXEC"
	guestLinkMaxTarget = 4095
	fullEAHeader       = 8
)

var (
	queryGuestEA    = windows.NewLazySystemDLL("ntdll.dll").NewProc("NtQueryEaFile")
	setGuestEA      = windows.NewLazySystemDLL("ntdll.dll").NewProc("NtSetEaFile")
	reopenGuestFile = windows.NewLazySystemDLL("kernel32.dll").NewProc("ReOpenFile")
)

func (h *rootedHandlers) symlink(r *sftp.Request) error {
	if h.cloud {
		return sftp.ErrSSHFxOpUnsupported
	}
	// pkg/sftp puts the name of the new entry in Target and the opaque
	// symlink target in Filepath. The Linux client resolves the latter.
	target := r.Filepath
	if target == "" || len(target) > guestLinkMaxTarget || strings.ContainsRune(target, 0) {
		return &os.PathError{Op: "symlink", Path: r.Target, Err: os.ErrInvalid}
	}
	rel, err := h.writableRel(r.Target, true)
	if err != nil {
		return err
	}
	parent, base, err := h.openParent(rel)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(parent)
	if err := h.guardAt(parent, base, true); err != nil {
		return err
	}
	ea := guestAttribute(guestLinkEA, []byte(target))
	fh, err := ntCreateWithEA(parent, base, windows.FILE_READ_ATTRIBUTES|windows.FILE_WRITE_EA,
		windows.FILE_ATTRIBUTE_SYSTEM, windows.FILE_CREATE, windows.FILE_NON_DIRECTORY_FILE,
		windows.OBJ_DONT_REPARSE, ea)
	if err != nil {
		return &os.PathError{Op: "symlink", Path: r.Target, Err: err}
	}
	return windows.CloseHandle(fh)
}

// Do not open reparse points (including cloud placeholders) to look
// for local execution metadata during a stat or directory scan.
func guestRegularFile(fi os.FileInfo) bool {
	info, ok := fi.Sys().(*syscall.Win32FileAttributeData)
	return ok && fi.Mode().IsRegular() && info.FileAttributes&(windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DEVICE) == 0
}

func isGuestLinkCandidate(fi os.FileInfo) bool {
	info, ok := fi.Sys().(*syscall.Win32FileAttributeData)
	return ok && fi.Mode().IsRegular() &&
		info.FileAttributes&(windows.FILE_ATTRIBUTE_SYSTEM|windows.FILE_ATTRIBUTE_REPARSE_POINT) == windows.FILE_ATTRIBUTE_SYSTEM
}

func guestAttribute(key string, data []byte) []byte {
	ea := make([]byte, fullEAHeader+len(key)+1+len(data))
	ea[5] = byte(len(key))
	binary.LittleEndian.PutUint16(ea[6:8], uint16(len(data)))
	copy(ea[fullEAHeader:], key)
	copy(ea[fullEAHeader+len(key)+1:], data)
	return ea
}

func readGuestAttribute(fh windows.Handle, key string, result []byte) ([]byte, error) {
	value, err := queryAttribute(fh, key, result)
	if !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		return value, err
	}
	// A write-only FSTAT or SETSTAT handle lacks FILE_READ_EA. Reopen
	// the same object, even if its original name now points elsewhere.
	reopened, _, callErr := reopenGuestFile.Call(uintptr(fh), uintptr(windows.FILE_READ_EA),
		uintptr(fileShareAll), uintptr(windows.FILE_FLAG_OPEN_REPARSE_POINT))
	if windows.Handle(reopened) == windows.InvalidHandle {
		return nil, callErr
	}
	defer windows.CloseHandle(windows.Handle(reopened))
	return queryAttribute(windows.Handle(reopened), key, result)
}

func queryAttribute(fh windows.Handle, key string, result []byte) ([]byte, error) {
	// FILE_GET_EA_INFORMATION contains a 4-byte next offset, a byte name
	// length and the NUL-terminated name. Request only the named EA.
	name := make([]byte, 5+len(key)+1)
	name[4] = byte(len(key))
	copy(name[5:], key)
	var status windows.IO_STATUS_BLOCK
	code, _, _ := queryGuestEA.Call(uintptr(fh), uintptr(unsafe.Pointer(&status)),
		uintptr(unsafe.Pointer(&result[0])), uintptr(len(result)), 1,
		uintptr(unsafe.Pointer(&name[0])), uintptr(len(name)), 0, 1)
	runtime.KeepAlive(name)
	runtime.KeepAlive(result)
	runtime.KeepAlive(&status)
	switch e := windows.NTStatus(code); e {
	case 0:
	case windows.STATUS_NO_EAS_ON_FILE, windows.STATUS_NONEXISTENT_EA_ENTRY, windows.STATUS_EAS_NOT_SUPPORTED:
		return nil, nil
	default:
		return nil, ntError(e)
	}
	start := fullEAHeader + len(key) + 1
	end := start + int(binary.LittleEndian.Uint16(result[6:8]))
	if int(result[5]) != len(key) ||
		string(result[fullEAHeader:start-1]) != key || result[start-1] != 0 ||
		end > len(result) || uintptr(end) > status.Information {
		return nil, os.ErrInvalid
	}
	// An absent name may have length zero when the file has other EAs.
	return result[start:end], nil
}

func queryLinkTarget(fh windows.Handle) (string, bool, error) {
	var result [fullEAHeader + len(guestLinkEA) + 1 + guestLinkMaxTarget]byte
	data, err := readGuestAttribute(fh, guestLinkEA, result[:])
	if err != nil || len(data) == 0 {
		return "", false, err
	}
	target := string(data)
	if strings.ContainsRune(target, 0) {
		return "", false, os.ErrInvalid
	}
	return target, true, nil
}

func rejectGuestLinkTarget(fh windows.Handle) error {
	_, ok, err := queryLinkTarget(fh)
	if ok {
		return errDenied
	}
	return err
}

func rejectGuestLinkFile(f *os.File, fi os.FileInfo) error {
	if !isGuestLinkCandidate(fi) {
		return nil
	}
	err := rejectGuestLinkTarget(windows.Handle(f.Fd()))
	runtime.KeepAlive(f)
	return err
}

func rejectGuestLinkHandle(fh windows.Handle) error {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(fh, &info); err != nil {
		return err
	}
	if info.FileAttributes&(windows.FILE_ATTRIBUTE_SYSTEM|windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DIRECTORY) != windows.FILE_ATTRIBUTE_SYSTEM {
		return nil
	}
	return rejectGuestLinkTarget(fh)
}

// The file owns the three execute bits, never a path or a mount session.
// Do not infer execution from an extension, content, or Windows ACL.
func execAttribute(mode uint32) []byte {
	if bits := byte(mode & 0o111); bits != 0 {
		return guestAttribute(guestExecEA, []byte{bits})
	}
	return guestAttribute(guestExecEA, nil) // zero length deletes only this EA
}

func setGuestExecute(fh windows.Handle, mode uint32) error {
	ea := execAttribute(mode)
	var status windows.IO_STATUS_BLOCK
	code, _, _ := setGuestEA.Call(uintptr(fh), uintptr(unsafe.Pointer(&status)),
		uintptr(unsafe.Pointer(&ea[0])), uintptr(len(ea)))
	runtime.KeepAlive(ea)
	runtime.KeepAlive(&status)
	switch e := windows.NTStatus(code); e {
	case 0:
		return nil
	case windows.STATUS_NO_EAS_ON_FILE, windows.STATUS_NONEXISTENT_EA_ENTRY, windows.STATUS_EAS_NOT_SUPPORTED:
		if mode&0o111 == 0 {
			return nil
		}
	}
	return ntError(windows.NTStatus(code))
}

type guestExecInfo struct {
	os.FileInfo
	bits os.FileMode
}

func (fi guestExecInfo) Mode() os.FileMode { return fi.FileInfo.Mode() | fi.bits }

func guestExec(fh windows.Handle, fi os.FileInfo) os.FileInfo {
	var result [fullEAHeader + len(guestExecEA) + 1 + 1]byte
	b, err := readGuestAttribute(fh, guestExecEA, result[:])
	if err != nil || len(b) != 1 || b[0]&^0o111 != 0 {
		return fi
	}
	return guestExecInfo{fi, os.FileMode(b[0])}
}

func guestFstat(f *os.File, fi os.FileInfo) os.FileInfo {
	if guestRegularFile(fi) {
		fi = guestExec(windows.Handle(f.Fd()), fi)
		runtime.KeepAlive(f)
	}
	return fi
}

func guestInfo(fh windows.Handle, fi os.FileInfo) (os.FileInfo, error) {
	if isGuestLinkCandidate(fi) {
		target, ok, err := queryLinkTarget(fh)
		if err != nil {
			return nil, err
		}
		if ok {
			return guestLinkInfo{fi, target}, nil
		}
	}
	return guestExec(fh, fi), nil
}

func (h *rootedHandlers) guestStat(rel string, fi os.FileInfo) (os.FileInfo, error) {
	if !guestRegularFile(fi) {
		return fi, nil
	}
	f, err := h.root.Open(rel)
	if err != nil {
		if !isGuestLinkCandidate(fi) {
			return fi, nil // cannot establish execute permission
		}
		return nil, err
	}
	defer f.Close()
	current, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(fi, current) {
		return nil, os.ErrNotExist
	}
	return guestInfo(windows.Handle(f.Fd()), fi)
}

func presentGuestEntries(dir *os.File, entries []os.FileInfo) error {
	for i, fi := range entries {
		if !guestRegularFile(fi) {
			continue
		}
		fh, err := ntCreate(windows.Handle(dir.Fd()), fi.Name(), windows.FILE_READ_EA, 0,
			windows.FILE_OPEN, windows.FILE_NON_DIRECTORY_FILE, windows.OBJ_DONT_REPARSE)
		if err != nil {
			if !isGuestLinkCandidate(fi) || errors.Is(err, os.ErrNotExist) {
				continue
			}
			return err
		}
		entries[i], err = guestInfo(fh, fi)
		windows.CloseHandle(fh)
		if err != nil {
			return err
		}
	}
	runtime.KeepAlive(dir)
	return nil
}
