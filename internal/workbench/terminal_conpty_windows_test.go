package workbench

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// TestBundledConPTYInputResizeAndExit loads the OpenConsole pair produced by
// build-windows.ps1 and runs the same input, resize, and exit flow as the
// inbox session test. windows-2022 and windows-2025 are build 20348 or newer,
// so startTerminal keeps the system host and would never call this module.
// OpenConsole itself runs on those images. This does not scroll a Windows 10
// fullscreen transcript and does not measure the Windows 10 open delay.
func TestBundledConPTYInputResizeAndExit(t *testing.T) {
	dir := windowsBuildConPTYDir(t)
	host, err := loadBundledConPTY(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !host.bundled {
		t.Fatal("loadBundledConPTY did not return the bundled host")
	}
	runWindowsTerminalSession(t, func(cmd *exec.Cmd) (terminalPTY, error) {
		started := time.Now()
		terminal, err := startWindowsTerminal(cmd, 80, 24, func(size windows.Coord, in, out windows.Handle) (windows.Handle, conptyHost, error) {
			console, createErr := host.create(size, in, out, 0)
			if createErr != nil {
				return 0, conptyHost{}, createErr
			}
			return console, host, nil
		})
		if err == nil {
			t.Logf("bundled OpenConsole session opened in %s", time.Since(started))
		}
		return terminal, err
	}, func(terminalPTY) {
		assertBundledOpenConsoleRunning(t, dir)
	})
}

func windowsBuildConPTYDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(moduleRoot(t), "_output", "windows-amd64", "app", "resources", "runtime", "conpty")
	if !conptyBundleReady(dir) {
		t.Fatalf("built runtime/conpty is missing at %s; Windows CI runs this after build-windows.ps1", dir)
	}
	return dir
}

func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, statErr := os.Stat(filepath.Join(dir, "go.mod")); statErr == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("could not find go.mod from the test working directory")
		}
		dir = parent
	}
}

func assertBundledOpenConsoleRunning(t *testing.T, dir string) {
	t.Helper()
	want := filepath.Join(dir, "OpenConsole.exe")
	cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command",
		`(Get-CimInstance Win32_Process -Filter "Name='OpenConsole.exe'").ExecutablePath`)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("list OpenConsole.exe: %v", err)
	}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line != "" && strings.EqualFold(filepath.Clean(line), filepath.Clean(want)) {
			return
		}
	}
	t.Fatalf("bundled OpenConsole.exe %s was not running; processes: %q", want, strings.TrimSpace(string(out)))
}
