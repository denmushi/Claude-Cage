//go:build linux || darwin || windows

package reversesshfs

import (
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/pkg/sftp"
)

// rootedHandlers serves only the files under rootPath.
//
// Reads go through os.Root, which follows symlinks but never outside the root.
// Writes open the parent directory without following any symlink,
// and are denied when any path component matches readonlyNames.
// Following no symlink on writes is what prevents the client from
// swapping a directory for a symlink into a read-only one.
// The OS-specific part is in rootedSys.
type rootedHandlers struct {
	rootPath      string // slash-separated, cleaned
	root          *os.Root
	cloud         bool // stricter checks for the remote desktop project transport
	readonly      bool
	readonlyNames []string
	foldedNames   []string // readonlyNames as FoldName gives them
	guardRoot     string   // the served directory as Guard is told
	owner         *Owner   // 客端看到的文件属主；nil 表示未呈现为其他身份
	rootedSys

	mu    sync.Mutex // protects relay
	relay *relay
	now   func() time.Time
}

// maxHandles bounds the files and directories a client keeps open.
const maxHandles = 4096

func newRootedServer(rwc io.ReadWriteCloser, localPath string, readonly bool, readonlyNames []string) (*sftp.RequestServer, *rootedHandlers, error) {
	return newRootedServerAt(rwc, localPath, slashPath(localPath), readonly, readonlyNames)
}

func newRootedServerAt(rwc io.ReadWriteCloser, localPath, exportedPath string, readonly bool, readonlyNames []string) (*sftp.RequestServer, *rootedHandlers, error) {
	root, err := os.OpenRoot(localPath)
	if err != nil {
		return nil, nil, err
	}
	sys, err := openRootedSys(localPath)
	if err != nil {
		root.Close()
		return nil, nil, err
	}
	h := &rootedHandlers{
		rootPath:      exportedPath,
		root:          root,
		readonly:      readonly,
		readonlyNames: readonlyNames,
		guardRoot:     filepath.Clean(localPath),
		rootedSys:     sys,
		relay:         newRelay(),
		now:           time.Now,
	}
	for _, n := range readonlyNames {
		h.foldedNames = append(h.foldedNames, FoldName(n))
	}
	handlers := sftp.Handlers{FileGet: h, FilePut: h, FileCmd: h, FileList: h}
	// Serialize writes and handle lifecycle behind a full barrier while allowing
	// read-only metadata queries and reads to run concurrently across workers.
	srv := sftp.NewRequestServer(rwc, handlers, sftp.WithStartDirectory(startDirectory(h.rootPath)), sftp.WithRSSequentialWrites(),
		// Each handle holds a file descriptor of this process, which may be the one running the VM.
		sftp.WithRSMaxHandles(maxHandles),
		// sshfs reads up to 64 KiB (max_read), and takes a shorter answer for the end of the file.
		sftp.WithRSMaxTxPacket(64*1024))
	return srv, h, nil
}

// presentAs 记录客端挂载时把文件呈现成的属主（sshfs -o uid=,gid=）。
func (h *rootedHandlers) presentAs(o Owner) { h.owner = &o }

// unchangedID 是 SFTP 中 UID 或 GID 的 -1：保持不变。
const unchangedID = ^uint32(0)

// keepsOwner 报告 chown 请求的 UID 与 GID 是否各自等于呈现属主或为 -1。客端只是把文件
// 交给它本来看到的属主，宿主上的属主无需改变，chown 可以跳过。其他 ID 不在此列，照旧处理。
func (h *rootedHandlers) keepsOwner(attrs *sftp.FileStat) bool {
	if h.owner == nil || attrs == nil {
		return false
	}
	return (attrs.UID == h.owner.UID || attrs.UID == unchangedID) &&
		(attrs.GID == h.owner.GID || attrs.GID == unchangedID)
}

func (h *rootedHandlers) Close() error {
	return errors.Join(h.root.Close(), h.rootedSys.close())
}

// rel maps a request path to a path relative to the root.
// The result has no "." or ".." component, except "." for the root itself.
func (h *rootedHandlers) rel(p string) (string, error) {
	if !path.IsAbs(p) {
		p = path.Join(h.rootPath, p)
	}
	p = path.Clean(p)
	if p == h.rootPath {
		return ".", nil
	}
	prefix := h.rootPath
	if prefix != "/" {
		prefix += "/"
	}
	if r, ok := strings.CutPrefix(p, prefix); ok {
		return r, nil
	}
	return "", errDenied
}

// writableRel is the path relative to the root of the request path p, if it may be written.
// entry: see Guard.
func (h *rootedHandlers) writableRel(p string, entry bool) (string, error) {
	if h.readonly {
		return "", errDenied
	}
	r, err := h.rel(p)
	if err != nil {
		return "", err
	}
	if h.isReadonlyName(r) || !writableName(r) || (h.cloud && r == ".") {
		return "", errDenied
	}
	if lexicalGuard {
		if err := h.guard(r, entry); err != nil {
			return "", err
		}
	}
	return r, nil
}

// Guard, when set by the program running the server, is asked before every
// write that the read-only names allow, with the served directory and the
// path relative to it: false refuses the write (EACCES). It may block, to ask
// the user; the client's requests wait meanwhile.
//
// entry is true when rel is a name being created, removed, moved or linked, as opposed to
// a file whose content or attributes change: then a directory that holds protected paths
// matters as well, since creating or moving it creates or moves them.
//
// rel is spelled as the file system has it where the server can tell (Windows: the
// normalized name, in which 8.3 short names are replaced by long ones), otherwise as the client sent it.
var Guard func(root, rel string, entry bool) bool

func (h *rootedHandlers) guard(rel string, entry bool) error {
	if !h.cloud && Guard != nil && !Guard(h.guardRoot, rel, entry) {
		return errDenied
	}
	return nil
}

func (h *rootedHandlers) isReadonlyName(rel string) bool {
	for _, c := range strings.Split(rel, "/") {
		fc := FoldName(c)
		if slices.Contains(h.foldedNames, fc) {
			return true
		}
	}
	return false
}

// sameName reports whether a file name may refer to the same entry as name
// on a case-insensitive (APFS, HFS+, NTFS, casefold ext4) file system.
func sameName(s, name string) bool {
	return FoldName(s) == FoldName(name)
}

// Fileread implements sftp.FileReader.
func (h *rootedHandlers) Fileread(r *sftp.Request) (io.ReaderAt, error) {
	rel, err := h.rel(r.Filepath)
	if err != nil {
		return nil, err
	}
	f, err := h.openRead(rel)
	if err != nil {
		return nil, err
	}
	return f, nil
}

// openRead opens rel for reading, if it is a regular file or a directory.
// Opening a FIFO, or a device, could block the server, which handles one request at a time.
func (h *rootedHandlers) openRead(rel string) (*os.File, error) {
	f, err := h.root.OpenFile(rel, os.O_RDONLY|openNonblock, 0)
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if !fi.Mode().IsRegular() && !fi.IsDir() {
		f.Close()
		return nil, &os.PathError{Op: "open", Path: rel, Err: errDenied}
	}
	if err := rejectGuestLinkFile(f, fi); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// writableFile is a file opened by openFile: checked against readonlyNames, without following symlinks.
// FSETSTAT applies to it directly. Files opened for reading only may have been opened through a symlink
// to a read-only name, so FSETSTAT on them goes through the path checks of setstat.
type writableFile struct {
	*os.File
	appends bool // opened with SSH_FXF_APPEND
}

// WriteAt ignores off for a file opened with SSH_FXF_APPEND, and writes at the end of the file
// as it is on the host, as OpenSSH's sftp-server does: the client computed off from the size it
// knew, and the host may have grown the file since. Requests are processed in order, so writes keep theirs.
func (f writableFile) WriteAt(b []byte, off int64) (int, error) {
	if f.appends {
		return appendWrite(f.File, b)
	}
	return f.File.WriteAt(b, off)
}

func (h *rootedHandlers) openWritable(r *sftp.Request) (writableFile, error) {
	if !h.cloud && r.Pflags().Creat {
		h.creating(r.Filepath)
	}
	f, err := h.openFile(r)
	if err != nil {
		return writableFile{}, err
	}
	return writableFile{File: f, appends: r.Pflags().Append}, nil
}

// Filewrite implements sftp.FileWriter.
func (h *rootedHandlers) Filewrite(r *sftp.Request) (io.WriterAt, error) {
	f, err := h.openWritable(r)
	if err != nil {
		return nil, err
	}
	return f, nil
}

// OpenFile implements sftp.OpenFileWriter.
func (h *rootedHandlers) OpenFile(r *sftp.Request) (sftp.WriterAtReaderAt, error) {
	f, err := h.openWritable(r)
	if err != nil {
		return nil, err
	}
	return f, nil
}

// permMask is the part of a mode the client may set: never setuid, setgid or sticky, which
// would give a file the host runs the privileges of its owner.
const permMask = 0o777

// openMode returns the permissions sent with an Open request.
// For Open, pkg/sftp puts the open flags in r.Flags and drops the attribute flags,
// so r.AttrFlags and r.Attributes must not be used: SSH_FXF_APPEND reads as permissions.
// Permissions alone are the only 4-byte attributes, which is what sshfs always sends.
func openMode(r *sftp.Request) (uint32, bool) {
	if len(r.Attrs) != 4 {
		return 0, false
	}
	return binary.BigEndian.Uint32(r.Attrs) & permMask, true
}

// Filecmd implements sftp.FileCmder.
func (h *rootedHandlers) Filecmd(r *sftp.Request) error {
	switch r.Method {
	case "Setstat":
		// FSETSTAT: r.Filepath is where the file was opened, which may now be another file.
		if f, ok := r.HandleFile().(writableFile); ok {
			return h.fsetstat(f.File, r)
		}
		// A read handle keeps the path checks, but only for the file it is open on.
		if f, ok := r.HandleFile().(*os.File); ok && !h.isOpenAt(f, r.Filepath) {
			return &os.PathError{Op: "setstat", Path: r.Filepath, Err: os.ErrNotExist}
		}
		if h.isNoopTimes(r) {
			return nil
		}
		return h.setstat(r)
	case "Rename":
		return h.renaming(r, true)
	case "Link":
		h.creating(r.Target)
		return h.link(r)
	case "Remove", "Rmdir":
		// The guest agent removes a path deleted on the host, so that the guest emits IN_DELETE.
		// The path may have been created again on the host since, so it must not be removed.
		if h.consumeNoopRemoval(r.Filepath) {
			return nil
		}
		h.removing(r.Filepath)
		return h.removalFailed(r.Filepath, h.remove(r))
	case "Mkdir":
		h.creating(r.Filepath)
		return h.mkdir(r)
	case "Symlink":
		h.creating(r.Target)
		return h.symlink(r)
	}
	return sftp.ErrSSHFxOpUnsupported
}

// PosixRename implements sftp.PosixRenameFileCmder.
func (h *rootedHandlers) PosixRename(r *sftp.Request) error {
	return h.renaming(r, false)
}

func (h *rootedHandlers) renaming(r *sftp.Request, noReplace bool) error {
	h.removing(r.Filepath)
	h.creating(r.Target)
	return h.removalFailed(r.Filepath, h.rename(r, noReplace))
}

// isOpenAt reports whether f is the file at p, a request path, without following a symlink at p.
func (h *rootedHandlers) isOpenAt(f *os.File, p string) bool {
	rel, err := h.rel(p)
	if err != nil {
		return false
	}
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	at, err := h.root.Lstat(rel)
	return err == nil && os.SameFile(fi, at)
}

// isNoopTimes reports whether r only sets the access and modification times of a
// read-only name to its current modification time. Such a request is answered
// without touching the file, so that the guest kernel still emits IN_ATTRIB:
// this is how the guest agent relays host inotify events (mountInotify).
func (h *rootedHandlers) isNoopTimes(r *sftp.Request) bool {
	flags := r.AttrFlags()
	if h.readonly || flags.Size || flags.UidGid || flags.Permissions || !flags.Acmodtime {
		return false
	}
	rel, err := h.rel(r.Filepath)
	if err != nil || !h.isReadonlyName(rel) {
		return false
	}
	fi, err := h.root.Lstat(rel)
	if err != nil {
		return false
	}
	// SFTP v3 times are in seconds.
	mtime := uint32(fi.ModTime().Unix())
	attrs := r.Attributes()
	return attrs != nil && attrs.Atime == mtime && attrs.Mtime == mtime
}

// Filelist implements sftp.FileLister.
func (h *rootedHandlers) Filelist(r *sftp.Request) (sftp.ListerAt, error) {
	rel, err := h.rel(r.Filepath)
	if err != nil {
		return nil, err
	}
	switch r.Method {
	case "List":
		f, err := h.openRead(rel)
		if err != nil {
			return nil, err
		}
		return &dirLister{f: f}, nil
	case "Stat":
		// FSTAT: r.Filepath is where the file was opened, which may now be another file.
		var f *os.File
		switch hf := r.HandleFile().(type) {
		case writableFile:
			f = hf.File
		case *os.File:
			f = hf
		}
		if f != nil {
			fi, err := f.Stat()
			if err != nil {
				return nil, err
			}
			return listerAt{guestFstat(f, fi)}, nil
		}
		fi, err := h.root.Stat(rel)
		if err != nil {
			return nil, err
		}
		if fi, err = h.guestStat(rel, fi); err != nil {
			return nil, err
		} else if _, ok := fi.(guestLinkInfo); ok {
			// A guest-only target cannot be followed by host-side SFTP STAT.
			return nil, sftp.ErrSSHFxOpUnsupported
		}
		return listerAt{fi}, nil
	}
	return nil, sftp.ErrSSHFxOpUnsupported
}

// Lstat implements sftp.LstatFileLister.
func (h *rootedHandlers) Lstat(r *sftp.Request) (sftp.ListerAt, error) {
	rel, err := h.rel(r.Filepath)
	if err != nil {
		return nil, err
	}
	fi, err := h.root.Lstat(rel)
	if err != nil {
		return nil, err
	}
	fi, err = h.guestStat(rel, fi)
	if err != nil {
		return nil, err
	}
	return listerAt{fi}, nil
}

// Readlink implements sftp.ReadlinkFileLister.
func (h *rootedHandlers) Readlink(p string) (string, error) {
	rel, err := h.rel(p)
	if err != nil {
		return "", err
	}
	if fi, err := h.root.Lstat(rel); err != nil {
		return "", err
	} else if fi, err = h.guestStat(rel, fi); err != nil {
		return "", err
	} else if link, ok := fi.(guestLinkInfo); ok {
		return link.target, nil
	}
	return h.root.Readlink(rel)
}

type guestLinkInfo struct {
	os.FileInfo
	target string
}

func (fi guestLinkInfo) Mode() os.FileMode { return os.ModeSymlink | 0o777 }
func (fi guestLinkInfo) Size() int64       { return int64(len(fi.target)) }

// RealPath implements sftp.RealPathFileLister.
// It does not resolve symlinks, and does not access the file system.
func (h *rootedHandlers) RealPath(p string) (string, error) {
	return realPath(h.rootPath, p), nil
}

// dirLister reads a directory as the client lists it, instead of all of it when it is opened:
// a huge directory takes neither the memory nor the time of a full read up front.
// pkg/sftp lists sequentially from offset 0, and closes it with the handle.
//
// Readdir looks the entries up relative to the open directory f (Go 1.26.9 and later: before,
// by the path f was opened with, which the client could have made a symlink to a folder
// outside the root), so the entries are those of f whatever it was renamed to.
type dirLister struct {
	cloud bool
	mu    sync.Mutex
	f     *os.File
	buf   []os.FileInfo // read, not listed yet
	next  int64         // offset of buf[0]
	eof   bool
}

func (d *dirLister) ListAt(ls []os.FileInfo, offset int64) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if offset != d.next {
		return 0, &os.PathError{Op: "readdir", Path: d.f.Name(), Err: errors.ErrUnsupported}
	}
	for len(d.buf) < len(ls) && !d.eof {
		fis, err := d.f.Readdir(len(ls) - len(d.buf))
		// Cloud grants expose host files, just like cloudHandlers.Lstat.
		if !d.cloud {
			if err := presentGuestEntries(d.f, fis); err != nil {
				return 0, err
			}
		}
		d.buf = append(d.buf, fis...)
		if errors.Is(err, io.EOF) {
			d.eof = true
		} else if err != nil {
			return 0, err
		}
	}
	n := copy(ls, d.buf)
	d.buf = d.buf[n:]
	d.next += int64(n)
	if n < len(ls) && d.eof {
		return n, io.EOF
	}
	return n, nil
}

func (d *dirLister) Close() error {
	err := d.f.Close()
	if d.cloud {
		<-cloudSlots
	}
	return err
}

type listerAt []os.FileInfo

func (l listerAt) ListAt(ls []os.FileInfo, offset int64) (int, error) {
	if offset >= int64(len(l)) {
		return 0, io.EOF
	}
	n := copy(ls, l[offset:])
	if n < len(ls) {
		return n, io.EOF
	}
	return n, nil
}
