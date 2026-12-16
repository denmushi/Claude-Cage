//go:build !windows

package workbench

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestDesktopResizeScriptAppliesTheViewersDensity(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if runtime.GOOS != "linux" || err != nil {
		t.Skip("the script identifies its settings manager through /proc")
	}
	// go test already executes its test binary from this filesystem. Both
	// TMPDIR and /dev/shm can be mounted noexec independently of the Go build directory.
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.MkdirTemp(filepath.Dir(executable), "cage-resize-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	desktop, phone, bin := filepath.Join(root, "desktop"), filepath.Join(root, "phone"), filepath.Join(root, "bin")
	for _, directory := range []string{desktop, phone, bin} {
		if err := os.Mkdir(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path, content string, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	read := func(path string) string {
		data, _ := os.ReadFile(path)
		return string(data)
	}
	t.Setenv("CAGE_RESIZE_FIXTURE", root)
	write(filepath.Join(bin, "xrandr"), "#!/bin/sh\necho \"$*\" >> \"$CAGE_RESIZE_FIXTURE/modes\"\n", 0o700)
	// The script signals a process named xsettingsd.
	write(filepath.Join(bin, "xsettingsd"), "#!/bin/sh\ntrap 'echo reload >> \"$CAGE_RESIZE_FIXTURE/reloads\"' HUP\nwhile :; do sleep 1 & wait $!; done\n", 0o700)
	resize := func(scale string) string {
		t.Helper()
		script := strings.NewReplacer("/run/desktop-session", desktop, "/run/phone-desktop", phone).Replace(desktopResizeScript(1000, 800, scale))
		cmd := exec.Command(bash, "--noprofile", "--norc", "-c", script)
		cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("resize %q: %v\n%s", scale, err, output)
		}
		return string(output)
	}
	reloads := func(want int) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for strings.Count(read(filepath.Join(root, "reloads")), "reload") < want && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
		}
		// A reload that should not happen would arrive within this pause.
		time.Sleep(150 * time.Millisecond)
		if got := strings.Count(read(filepath.Join(root, "reloads")), "reload"); got != want {
			t.Fatalf("settings reloads: %d, want %d", got, want)
		}
	}

	// A fixed-density session keeps its density and reports none.
	if output := resize("1.25"); output != "" || read(filepath.Join(desktop, "desktop-size")) != "1000 800 \n" || read(filepath.Join(desktop, "xsettings.conf")) != "" {
		t.Fatalf("fixed density changed: %q", output)
	}
	if !strings.Contains(read(filepath.Join(root, "modes")), "--output VNC-0 --mode mode-1000x800") {
		t.Fatal("size not applied")
	}

	manager := exec.Command(filepath.Join(bin, "xsettingsd"))
	if err := manager.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Process.Kill(); _, _ = manager.Process.Wait() })
	for attempt := 0; read("/proc/"+strconv.Itoa(manager.Process.Pid)+"/comm") != "xsettingsd\n"; attempt++ {
		if attempt == 100 {
			t.Skip("the stand-in manager is not visible under its name")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// The trap is installed shortly after the shell reports its name.
	time.Sleep(200 * time.Millisecond)
	write(filepath.Join(desktop, "xsettings.pid"), strconv.Itoa(manager.Process.Pid)+"\n", 0o600)
	write(filepath.Join(desktop, "base-display-scale"), "2\n", 0o600)
	write(filepath.Join(desktop, "display-scale"), "2\n", 0o600)

	if output := resize("1.25"); output != "scale 1.25\n" {
		t.Fatalf("applied density not reported: %q", output)
	}
	// A session of an earlier version keeps the one setting it had plus explicit Xft font rendering.
	if conf := read(filepath.Join(desktop, "xsettings.conf")); conf != "Xft/DPI 122880\nGdk/WindowScalingFactor 1\nGdk/UnscaledDPI 122880\nXft/Antialias 1\nXft/Hinting 1\nXft/HintStyle \"hintslight\"\nXft/RGBA \"none\"\nGtk/DecorationLayout \":\"\n" {
		t.Fatalf("settings: %q", conf)
	}
	if read(filepath.Join(desktop, "display-scale")) != "1.25\n" || read(filepath.Join(desktop, "desktop-size")) != "1000 800 1.25\n" {
		t.Fatal("density not recorded")
	}
	reloads(1)
	// An unchanged density leaves the application alone.
	resize("1.25")
	reloads(1)

	// A density change keeps the session's other settings, such as reduced animations.
	write(filepath.Join(desktop, "xsettings.fixed"), "Gtk/DecorationLayout \":\"\nGtk/EnableAnimations 0\n", 0o600)
	resize("1.5")
	if conf := read(filepath.Join(desktop, "xsettings.conf")); conf != "Xft/DPI 147456\nGdk/WindowScalingFactor 1\nGdk/UnscaledDPI 147456\nXft/Antialias 1\nXft/Hinting 1\nXft/HintStyle \"hintslight\"\nXft/RGBA \"none\"\nGtk/DecorationLayout \":\"\nGtk/EnableAnimations 0\n" {
		t.Fatalf("settings: %q", conf)
	}
	reloads(2)

	// A viewer that names no density gets the configured one back.
	if output := resize(""); output != "" || !strings.HasPrefix(read(filepath.Join(desktop, "xsettings.conf")), "Xft/DPI 196608\n") {
		t.Fatalf("configured density not restored: %q", output)
	}
	reloads(3)

	// While a phone holds the display the request is kept for its release.
	write(filepath.Join(phone, "layout.json"), "{}", 0o600)
	modes := read(filepath.Join(root, "modes"))
	if output := resize("1"); output != "scale 1\n" || read(filepath.Join(desktop, "desktop-size")) != "1000 800 1\n" {
		t.Fatalf("deferred request: %q", output)
	}
	if read(filepath.Join(desktop, "display-scale")) != "2\n" || read(filepath.Join(root, "modes")) != modes {
		t.Fatal("a held display was changed")
	}
	reloads(3)
}
