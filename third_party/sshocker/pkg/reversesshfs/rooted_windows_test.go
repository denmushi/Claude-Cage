package reversesshfs

import (
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"unsafe"

	"github.com/pkg/sftp"
	"golang.org/x/sys/windows"
)

func ctime(t *testing.T, p string) int64 {
	t.Helper()
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var info fileBasicInformation
	if err := windows.GetFileInformationByHandleEx(windows.Handle(f.Fd()), windows.FileBasicInfo,
		(*byte)(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		t.Fatal(err)
	}
	return info.ChangeTime
}

func TestSlashPath(t *testing.T) {
	for in, want := range map[string]string{
		`C:\Users\foo`:       "/C:/Users/foo",
		`C:/Users/foo`:       "/C:/Users/foo",
		`/C:/Users/foo/`:     "/C:/Users/foo",
		`C:\`:                "/C:",
		`\\server\share\foo`: "/server/share/foo",
	} {
		if got := slashPath(in); got != want {
			t.Errorf("slashPath(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{
		"C:/Users/foo/bar":  "/C:/Users/foo/bar",
		"/C:/Users/foo/bar": "/C:/Users/foo/bar",
		"bar":               "/C:/Users/foo/bar",
		".":                 "/C:/Users/foo",
	} {
		if got := realPath("/C:/Users/foo", in); got != want {
			t.Errorf("realPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func shortBase(t *testing.T, p string) string {
	t.Helper()
	p16, err := windows.UTF16PtrFromString(p)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]uint16, windows.MAX_PATH)
	n, err := windows.GetShortPathName(p16, &buf[0], uint32(len(buf)))
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Base(windows.UTF16ToString(buf[:n]))
}

// TestRootedDeniesShortNames writes through the 8.3 short name of .git (CVE-2019-1353),
// which passes the lexical check.
func TestRootedDeniesShortNames(t *testing.T) {
	type env struct {
		c         *sftp.Client
		root, git string // git is the short name of .git
		gitfile   string // the short name of src/.git
	}
	p := func(e env, s string) string { return filepath.Join(e.root, s) }
	open := func(e env, s string, flags int) error {
		f, err := e.c.OpenFile(p(e, s), flags)
		if err == nil {
			f.Close()
		}
		return err
	}
	attempts := []struct {
		name string
		f    func(e env) error
	}{
		{"create hook", func(e env) error { return open(e, e.git+"/hooks/pre-commit", os.O_RDWR|os.O_CREATE|os.O_TRUNC) }},
		{"open config for write", func(e env) error { return open(e, e.git+"/config", os.O_WRONLY) }},
		{"truncate on open", func(e env) error { return open(e, e.git+"/config", os.O_WRONLY|os.O_TRUNC) }},
		{"remove config", func(e env) error { return e.c.Remove(p(e, e.git+"/config")) }},
		{"rmdir hooks", func(e env) error { return e.c.RemoveDirectory(p(e, e.git+"/hooks")) }},
		{"rename .git away", func(e env) error { return e.c.PosixRename(p(e, e.git), p(e, "old")) }},
		{"rename into .git", func(e env) error { return e.c.PosixRename(p(e, "src/main.go"), p(e, e.git+"/hooks/x")) }},
		{"hardlink into hooks", func(e env) error { return e.c.Link(p(e, "src/main.go"), p(e, e.git+"/hooks/x")) }},
		{"chmod config", func(e env) error { return e.c.Chmod(p(e, e.git+"/config"), 0o444) }},
		{"truncate config", func(e env) error { return e.c.Truncate(p(e, e.git+"/config"), 0) }},
		{"write gitfile", func(e env) error { return open(e, "src/"+e.gitfile, os.O_WRONLY|os.O_TRUNC) }},
		{"replace gitfile", func(e env) error { return e.c.PosixRename(p(e, "src/main.go"), p(e, "src/"+e.gitfile)) }},
		{"remove gitfile", func(e env) error { return e.c.Remove(p(e, "src/"+e.gitfile)) }},
	}
	for _, a := range attempts {
		t.Run(a.name, func(t *testing.T) {
			c, root := setupRooted(t, false)
			gitfileLong := filepath.Join(root, "src", ".git")
			if err := os.WriteFile(gitfileLong, []byte("gitdir: x"), 0o644); err != nil {
				t.Fatal(err)
			}
			e := env{c: c, root: root, git: shortBase(t, filepath.Join(root, ".git")), gitfile: shortBase(t, gitfileLong)}
			if strings.EqualFold(e.git, ".git") || strings.EqualFold(e.gitfile, ".git") {
				t.Skip("8.3 names are not created on this volume")
			}
			if err := a.f(e); err == nil {
				t.Error("expected an error")
			}
			assertUnchanged(t, root)
			if b, err := os.ReadFile(gitfileLong); err != nil || string(b) != "gitdir: x" {
				t.Fatalf("src/.git changed: %q, %v", b, err)
			}
		})
	}
}

func TestRootedDeniesWindowsNames(t *testing.T) {
	junction := func(t *testing.T, root string) {
		t.Helper()
		// Unlike a symlink, a junction needs no privilege.
		out, err := exec.Command("cmd", "/c", "mklink", "/J", filepath.Join(root, "jn"), filepath.Join(root, ".git")).CombinedOutput()
		if err != nil {
			t.Fatalf("mklink: %v: %s", err, out)
		}
	}
	attempts := []struct {
		name  string
		setup func(t *testing.T, root string)
		path  string
	}{
		{"stream of .git", nil, ".git::$INDEX_ALLOCATION/hooks/pre-commit"},
		{"stream of a file", nil, "src/main.go:x"},
		{"backslashes", nil, `src\..\.git\hooks\pre-commit`},
		{"via junction", junction, "jn/hooks/pre-commit"},
		{"via junction to a file", junction, "jn/config"},
	}
	for _, a := range attempts {
		t.Run(a.name, func(t *testing.T) {
			c, root := setupRooted(t, false)
			if a.setup != nil {
				a.setup(t, root)
			}
			if f, err := c.OpenFile(root+`\`+a.path, os.O_RDWR|os.O_CREATE|os.O_TRUNC); err == nil {
				f.Close()
				t.Error("expected an error")
			}
			assertUnchanged(t, root)
			if fis, err := os.ReadDir(filepath.Join(root, "src")); err != nil || len(fis) != 1 {
				t.Fatalf("src entries changed: %v, %v", fis, err)
			}
		})
	}
}

// Names NtCreateFile creates but Win32 tools cannot open or delete.
func TestWritableNameWin32(t *testing.T) {
	for _, rel := range []string{"src/a.", "src/a ", "a./b", "NUL", "src/nul.txt", "aux", "Con .txt", "COM1", "lpt9.log", "COM¹", "CONIN$"} {
		if writableName(rel) {
			t.Errorf("%q: writable", rel)
		}
	}
	for _, rel := range []string{".", "src/main.go", "src/.a", "console", "COM10", "COMx", "nulx", "src/a.b"} {
		if !writableName(rel) {
			t.Errorf("%q: not writable", rel)
		}
	}
}

func TestRootedGuestSymlink(t *testing.T) {
	c, root := setupRooted(t, false)
	p := func(rel string) string { return filepath.Join(root, rel) }
	link := p("src/link")
	check := func(path, target string) {
		t.Helper()
		fi, err := c.Lstat(path)
		if err != nil || fi.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("Lstat %s: %v, %v", path, fi, err)
		}
		if got, err := c.ReadLink(path); err != nil || got != target {
			t.Fatalf("ReadLink %s: %q, %v; want %q", path, got, err, target)
		}
	}
	if err := c.Symlink("main.go", link); err != nil {
		t.Fatal(err)
	}
	check(link, "main.go")
	entries, err := c.ReadDir(p("src"))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, entry := range entries {
		if entry.Name() == "link" {
			found = entry.Mode()&os.ModeSymlink != 0
		}
	}
	if !found {
		t.Fatalf("guest link missing from directory listing: %v", entries)
	}
	if err := c.Symlink("different", link); err == nil {
		t.Fatal("symlink unexpectedly replaced an existing entry")
	}
	for _, flags := range []int{os.O_RDONLY, os.O_WRONLY | os.O_TRUNC} {
		if file, err := c.OpenFile(link, flags); err == nil {
			file.Close()
			t.Fatalf("unexpectedly opened a guest link with flags %d", flags)
		}
	}
	if err := c.Link(link, p("src/hardlink")); err == nil {
		t.Fatal("unexpectedly created a hard link to a guest link")
	}
	if err := c.Chmod(link, 0o444); err == nil {
		t.Fatal("unexpectedly changed a guest link with SETSTAT")
	}
	if err := c.Symlink("anything", p(".git/blocked")); err == nil {
		t.Fatal("unexpectedly created a link in the protected directory")
	}

	if err := c.Mkdir(p("other")); err != nil {
		t.Fatal(err)
	}
	crossDirectory := p("other/cross-dir")
	if err := c.Symlink("../src/main.go", crossDirectory); err != nil {
		t.Fatal(err)
	}
	check(crossDirectory, "../src/main.go")
	if err := c.Rename(crossDirectory, p("src/moved")); err != nil {
		t.Fatal(err)
	}
	check(p("src/moved"), "../src/main.go")
	for _, target := range []string{"/usr/bin/python3", "/d/shared/data", "../missing"} {
		tmp := p("src/replacement")
		if err := c.Symlink(target, tmp); err != nil {
			t.Fatal(err)
		}
		if err := c.PosixRename(tmp, link); err != nil {
			t.Fatal(err)
		}
		check(link, target)
	}
	if err := c.Remove(link); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Lstat(link); !os.IsNotExist(err) {
		t.Fatalf("removed guest link still exists: %v", err)
	}
	if got, err := os.ReadFile(p("src/main.go")); err != nil || string(got) != "orig" {
		t.Fatalf("ordinary target changed: %q, %v", got, err)
	}

	readonly, sharedRoot := setupRooted(t, true)
	if err := readonly.Symlink("main.go", filepath.Join(sharedRoot, "src", "blocked")); err == nil {
		t.Fatal("unexpectedly created a link on a read-only share")
	}
}

func TestCloudListingKeepsLocalLinkPrivate(t *testing.T) {
	local, root := setupRooted(t, false)
	if err := local.Symlink("/usr/bin/python3", filepath.Join(root, "src", "python")); err != nil {
		t.Fatal(err)
	}
	_, remote := cloudClient(t, root, true)
	if _, err := remote.ReadLink("/src/python"); err == nil {
		t.Fatal("remote share revealed a local link target")
	}
	info, err := remote.Lstat("/src/python")
	if err != nil {
		t.Fatal(err)
	}
	entries, err := remote.ReadDir("/src")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() == "python" {
			if e.Mode().Type() != info.Mode().Type() || e.Size() != info.Size() {
				t.Fatalf("remote listing exposes local link (%v, %d), stat returned (%v, %d)", e.Mode(), e.Size(), info.Mode(), info.Size())
			}
			return
		}
	}
	t.Fatal("missing entry in remote listing")
}

func TestRootedGuestSymlinkKeepsOrdinarySystemFile(t *testing.T) {
	c, root, h := setupRootedHandlers(t, false)
	name := filepath.Join(root, "src", "ordinary")
	parent, base, err := h.openParent(filepath.Join("src", "ordinary"))
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(parent)
	ea := []byte{0, 0, 0, 0, 0, 5, 1, 0, 'O', 'T', 'H', 'E', 'R', 0, 'X'}
	fh, err := ntCreateWithEA(parent, base, windows.FILE_WRITE_EA,
		windows.FILE_ATTRIBUTE_SYSTEM, windows.FILE_CREATE, windows.FILE_NON_DIRECTORY_FILE,
		windows.OBJ_DONT_REPARSE, ea)
	if err != nil {
		t.Fatal(err)
	}
	windows.CloseHandle(fh)
	fi, err := c.Lstat(name)
	if err != nil || !fi.Mode().IsRegular() {
		t.Fatalf("ordinary SYSTEM file Lstat: %v, %v", fi, err)
	}
	if _, err := c.ReadDir(filepath.Dir(name)); err != nil {
		t.Fatalf("directory listing with an ordinary SYSTEM file: %v", err)
	}
	file, err := c.OpenFile(name, os.O_WRONLY|os.O_TRUNC)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := file.Write([]byte("ordinary content"))
	if closeErr := file.Close(); writeErr != nil || closeErr != nil {
		t.Fatalf("write or close: %v, %v", writeErr, closeErr)
	}
	if got, err := os.ReadFile(name); err != nil || string(got) != "ordinary content" {
		t.Fatalf("ordinary SYSTEM file content: %q, %v", got, err)
	}
}

func TestRootedChownPresentedOwner(t *testing.T) {
	c, root, h := setupRootedHandlers(t, false)
	owner := Owner{UID: 1000, GID: 1000}
	p := filepath.Join(root, "src", "main.go")
	// 未告知呈现属主时照旧报错。
	if err := c.Chown(p, int(owner.UID), int(owner.GID)); err == nil {
		t.Fatal("chown without a presented owner: no error")
	}
	h.presentAs(owner)
	for _, ids := range [][2]int{{int(owner.UID), int(owner.GID)}, {-1, -1}, {int(owner.UID), -1}} {
		if err := c.Chown(p, ids[0], ids[1]); err != nil {
			t.Fatalf("SETSTAT chown %v: %v", ids, err)
		}
	}
	for _, ids := range [][2]int{{0, 0}, {int(owner.UID), 0}, {-1, int(owner.GID) + 1}} {
		if err := c.Chown(p, ids[0], ids[1]); err == nil {
			t.Fatalf("SETSTAT chown %v: no error", ids)
		}
	}
	f, err := c.OpenFile(p, os.O_WRONLY)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Chown(int(owner.UID), int(owner.GID)); err != nil {
		t.Fatalf("FSETSTAT chown: %v", err)
	}
	if err := f.Chown(0, 0); err == nil {
		t.Fatal("FSETSTAT chown 0:0: no error")
	}
	f.Close()
	// 与权限同时设置时权限照常生效：去掉属主写位即只读属性。
	if err := h.Filecmd(ownerSetstat(p, owner.UID, owner.GID, 0o444)); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(p); err != nil || fi.Mode().Perm()&0o200 != 0 {
		t.Fatalf("mode: %v, %v", fi, err)
	}
	// 恢复可写，TempDir 清理才能删除它。
	if err := h.Filecmd(ownerSetstat(p, unchangedID, unchangedID, 0o644)); err != nil {
		t.Fatal(err)
	}
	if err := h.Filecmd(ownerSetstat(p, 0, owner.GID, 0o444)); err == nil {
		t.Fatal("SETSTAT to uid 0 with mode: no error")
	}
	if err := c.Chown(filepath.Join(root, ".git", "config"), int(owner.UID), int(owner.GID)); err == nil {
		t.Fatal("chown under a read-only name succeeded")
	}
	assertUnchanged(t, root)
}

// Run without requiring Windows symlink privileges. A fresh server must see
// the same bits after remount, even when the original path has been reused.
func TestRootedGuestExecute(t *testing.T) {
	c, root, _ := serveRooted(t, t.TempDir(), false)
	p := filepath.Join(root, "script.sh")
	if err := os.WriteFile(p, []byte("original"), 0o666); err != nil {
		t.Fatal(err)
	}
	check := func(c *sftp.Client, name string, want os.FileMode) {
		t.Helper()
		for _, stat := range []func(string) (os.FileInfo, error){c.Lstat, c.Stat} {
			if fi, err := stat(name); err != nil || fi.Mode()&0o111 != want {
				t.Fatalf("stat %s: %v, %v, want x=%#o", name, fi, err, want)
			}
		}
		entries, err := c.ReadDir(root)
		if err != nil {
			t.Fatal(err)
		}
		for _, fi := range entries {
			if fi.Name() == filepath.Base(name) && fi.Mode()&0o111 == want {
				return
			}
		}
		t.Fatalf("read dir: %s missing or wrong execute bits, want %#o", name, want)
	}
	check(c, p, 0)
	if err := c.Chmod(p, 0o740); err != nil {
		t.Fatal(err)
	}
	check(c, p, 0o100)
	f, err := c.OpenFile(p, os.O_WRONLY)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	moved := filepath.Join(root, "moved")
	if err := c.Rename(p, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("replacement"), 0o666); err != nil {
		t.Fatal(err)
	}
	if err := f.Chmod(0o651); err != nil {
		t.Fatal(err)
	}
	if fi, err := f.Stat(); err != nil || fi.Mode()&0o111 != 0o011 {
		t.Fatalf("FSTAT after rename: %v, %v", fi, err)
	}
	check(c, p, 0)
	remount, _, _ := serveRooted(t, root, true)
	check(remount, moved, 0o011)
	if err := remount.Chmod(moved, 0o777); err == nil {
		t.Fatal("read-only mount granted execution")
	}
	_, cloud := cloudClient(t, root, true)
	if fi, err := cloud.Stat("/moved"); err != nil || fi.Mode()&0o111 != 0 {
		t.Fatalf("local mode visible on cloud grant: %v, %v", fi, err)
	}
	if err := c.Chmod(moved, 0o555); err != nil {
		t.Fatal(err)
	}
	check(remount, moved, 0o111)
	if fi, err := os.Stat(moved); err != nil || fi.Mode()&0o200 != 0 {
		t.Fatalf("missing Windows read-only attribute: %v, %v", fi, err)
	}
	if err := c.Chmod(moved, 0o644); err != nil {
		t.Fatal(err)
	}
	check(remount, moved, 0)
	if got, err := os.ReadFile(moved); err != nil || string(got) != "original" {
		t.Fatalf("content after chmod: %q, %v", got, err)
	}
}

func TestRootedGuestExecuteCreate(t *testing.T) {
	c, root, h := serveRooted(t, t.TempDir(), false)
	name := filepath.Join(root, "tool")
	open := func(mode uint32, want os.FileMode) {
		t.Helper()
		r := sftp.NewRequest("Put", name)
		r.Flags = 0x2 | 0x8 // SSH_FXF_WRITE | SSH_FXF_CREAT
		r.Attrs = binary.BigEndian.AppendUint32(nil, mode)
		f, err := h.openFile(r)
		if err != nil {
			t.Fatal(err)
		}
		f.Close()
		if fi, err := c.Stat(name); err != nil || fi.Mode()&0o111 != want || fi.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
			t.Fatalf("after open with %#o: %v, %v, want x=%#o", mode, fi, err, want)
		}
	}
	open(0o7755, 0o111)
	open(0o644, 0o111)
	if err := c.Remove(name); err != nil {
		t.Fatal(err)
	}
	open(0o644, 0)
	open(0o755, 0)
}
