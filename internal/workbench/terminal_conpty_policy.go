package workbench

import (
	"errors"
	"os"
	"path/filepath"
)

// inboxConPTYForwardsMouseBuild is the first Windows build whose inbox
// conhost forwards DEC mouse-mode sequences and SGR mouse reports. That
// line starts with Windows Server 2022 (20348). Windows 10, including
// 22H2 build 19045, is older and consumes those sequences inside ConPTY.
const inboxConPTYForwardsMouseBuild = 20348

type conptyHostKind int

const (
	conptyHostInbox conptyHostKind = iota
	conptyHostBundled
)

// errConPTYBundleRequired is returned for a Windows build older than
// inboxConPTYForwardsMouseBuild when runtime/conpty is missing either
// conpty.dll or OpenConsole.exe. A packaged install always contains both:
// the Windows build copies the pair and stops if either file is absent or
// not signed by Microsoft, and the install test checks both paths. A bare
// go build of cage.exe is not a supported Windows layout. Opening the inbox
// host instead would recreate the dropped-wheel bug, so this is an error
// rather than a fallback.
var errConPTYBundleRequired = errors.New("Windows 10 fullscreen mouse tracking requires runtime/conpty/conpty.dll and OpenConsole.exe beside cage.exe")

// selectConPTYHost chooses the pseudoconsole implementation for a terminal.
//
// Builds at or after 20348 already forward mouse tracking. They always use
// the inbox host, whether or not the bundle sits beside cage.exe. That is
// the Windows 11 and Windows Server 2022 path, not a fallback for a missing
// component.
//
// Older builds use the bundled OpenConsole. A missing pair returns
// errConPTYBundleRequired. There is no supported session that substitutes
// the inbox host on those builds.
//
// macOS and Linux never call this function. Their terminal is a POSIX PTY
// (terminal_unix.go) that forwards the same sequences unchanged, so they
// do not ship or load ConPTY.
func selectConPTYHost(build uint32, bundled bool) (conptyHostKind, error) {
	if build >= inboxConPTYForwardsMouseBuild {
		return conptyHostInbox, nil
	}
	if !bundled {
		return 0, errConPTYBundleRequired
	}
	return conptyHostBundled, nil
}

// conptyBundleReady reports whether dir contains the side-by-side pair the
// DLL requires. OpenConsole.exe has to sit next to conpty.dll; without it
// the DLL silently hosts System32\conhost.exe and mouse tracking is dropped
// again.
func conptyBundleReady(dir string) bool {
	if dir == "" {
		return false
	}
	for _, name := range []string{"conpty.dll", "OpenConsole.exe"} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			return false
		}
	}
	return true
}
