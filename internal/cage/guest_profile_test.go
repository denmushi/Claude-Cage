package cage

import (
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/guestprofile"
)

func TestConfiguredGuestScripts(t *testing.T) {
	skipGuestScriptOnWindows(t)
	p, e := guestprofile.New(guestprofile.Options{Username: "alex", BrowserUsername: "web", AudioName: "speaker123", AudioDescription: "USB Speakers", ExtensionName: "My Tab Layout", DisplayWidth: 1920, DisplayHeight: 1080, BrowserWidth: 1280, BrowserHeight: 720, WebGL: "disabled", Canvas: "blocked"})
	if e != nil {
		t.Fatal(e)
	}
	c := DefaultConfig()
	c.GuestProfile = p
	for name, script := range map[string]string{"setup": c.SetupScript(), "start": c.StartScript()} {
		for _, bad := range []string{"/home/cage", "User=cage\n", "User=cage-browser\n", "-u cage-browser ", "-u cage ", "cage-browser ALL=", "getpwnam('cage')", "getpwnam('cage-browser')", "cage_output", "cage_input", "2880x1800", "--window-size=1440,900", "Cage browser panes"} {
			if strings.Contains(script, bad) {
				t.Fatalf("%s retains %q", name, bad)
			}
		}
		for _, want := range []string{`"-u", "alex", "/usr/local/libexec/native-input"`, "sudo -H -u web xdg-mime", "User=web\n", "/home/alex", "--window-size=1280,720", "--disable-reading-from-canvas", "--disable-webgl", "browser-panes-" + p.ExtensionSuffix, `"name": "My Tab Layout"`, "source_name=speaker123_input", `source_properties="device.description='USB Speakers'"`, "set-default-source speaker123_input", "/usr/local/libexec/audio-input", "1920x1080"} {
			if !strings.Contains(script, want) {
				t.Fatalf("%s misses %q", name, want)
			}
		}
		cmd := exec.Command("bash", "-n")
		cmd.Stdin = strings.NewReader(script)
		if b, e := cmd.CombinedOutput(); e != nil {
			t.Fatalf("%s invalid: %v %s", name, e, b)
		}
	}
}

func TestVirGLProvisioningAndCustomHomes(t *testing.T) {
	skipGuestScriptOnWindows(t)
	p, err := guestprofile.New(guestprofile.Options{Username: "alex", BrowserUsername: "web", WorkHome: "/home/projects", BrowserHome: "/home/browsing", GPUBackend: "virgl", GraphicsBackend: "opengl"})
	if err != nil {
		t.Fatal(err)
	}
	c := DefaultConfig()
	c.GuestProfile = p
	if !strings.Contains(c.SetupScript(), "--home-dir /home/browsing") {
		t.Fatal("initial browser account does not use the selected home")
	}
	for name, script := range map[string]string{"setup": c.SetupScript(), "start": c.StartScript()} {
		beforeDRI, _, found := strings.Cut(script, "# CAGE_VIRGL_SETUP")
		if !found {
			t.Fatalf("%s is missing the DRI3 check", name)
		}
		// Match the desktop services installation by its package and action.
		// A declaration of the package list or a diagnostic is not an install.
		installed := false
		for line := range strings.SplitSeq(beforeDRI, "\n") {
			args := strings.Fields(line)
			if len(args) > 0 && (args[0] == "cage_apt_get" || args[0] == "apt-get" || (args[0] == "sudo" && slices.Contains(args, "apt-get"))) &&
				slices.Contains(args, "install") && slices.Contains(args, "tigervnc-standalone-server") {
				installed = true
				break
			}
		}
		if !installed {
			t.Fatalf("%s has no TigerVNC installation before the DRI3 check", name)
		}
		for _, want := range []string{"/home/projects", "/home/browsing", "--use-angle=gl", "/usr/bin/Xtigervnc :77 -rendernode /dev/dri/renderD128"} {
			if !strings.Contains(script, want) {
				t.Fatalf("%s misses the configured graphics/home path %q", name, want)
			}
		}
		if p.Linux(script) != script {
			t.Fatalf("%s changes on repeated profile rendering", name)
		}
		cmd := exec.Command("bash", "-n")
		cmd.Stdin = strings.NewReader(script)
		if data, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s invalid shell: %v %s", name, err, data)
		}
	}
	desktop := p.Linux(ClaudeDesktopProvisionScript())
	if !strings.Contains(desktop, `Xtigervnc "$DISPLAY" -rendernode /dev/dri/renderD128`) || p.Linux(desktop) != desktop {
		t.Fatal("Desktop display does not retain the chosen render node")
	}
	cmd := exec.Command("bash", "-n")
	cmd.Stdin = strings.NewReader(desktop)
	if data, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("invalid Desktop provision shell: %v %s", err, data)
	}
}
