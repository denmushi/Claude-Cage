package guestprofile

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestLinuxAccountsAndRoles(t *testing.T) {
	p, e := New(Options{Username: "alex", BrowserUsername: "web"})
	if e != nil {
		t.Fatal(e)
	}
	s := p.Linux("User=cage-browser\nGroup=cage-audio\nUser=cage\nsudo -H -u cage cat /home/cage/file\nsudo useradd --create-home --shell /bin/bash cage-browser\ncage-browser ALL=(cage) NOPASSWD: /usr/local/bin/tool\nsystemctl restart browser-session.service\nmessage['source'] = 'cage-browser'\naccount = pwd.getpwnam(user)\n")
	for _, want := range []string{"User=web\n", "Group=cage-audio\n", "User=alex\n", "-u alex cat /home/alex/file", "/bin/bash web", "web ALL=(alex)", "restart browser-session.service", "message['source'] = 'cage-browser'", "'cage': 'alex', 'cage-browser': 'web'"} {
		if !strings.Contains(s, want) {
			t.Fatalf("missing %q", want)
		}
	}
	if p.Linux(s) != s {
		t.Fatal("rendering is not idempotent")
	}
}

func TestLinuxDimensionsAndBrowser(t *testing.T) {
	p, e := New(Options{AudioName: "speakers", AudioDescription: "My Audio", ExtensionName: "My Tabs", WebGL: "disabled", Canvas: "blocked"})
	if e != nil {
		t.Fatal(e)
	}
	s := p.Linux(`load-module module-null-sink sink_name=null rate=48000 channels=2 format=s16le
load-module module-pipe-source source_name=null_input file=/run/audio-output/input.fifo format=s16le rate=48000 channels=1
set-default-sink null
set-default-source null_input
exec /usr/local/libexec/audio-input null_input
--device=null.monitor
const flags = ["--no-first-run", "--window-size=1440,900"];
const directory = "/usr/local/lib/cage-split";
{"name": "Cage browser panes"}
`)
	for _, want := range []string{"sink_name=speakers", "device.description='My Audio'", "source_name=speakers_input", `source_properties="device.description='My Audio'"`, "set-default-source speakers_input", "audio-input speakers_input", "--device=speakers.monitor", "--disable-webgl", "--disable-reading-from-canvas", "browser-panes-" + p.ExtensionSuffix, `"name": "My Tabs"`} {
		if !strings.Contains(s, want) {
			t.Fatalf("missing %q", want)
		}
	}
	if p.Linux(s) != s {
		t.Fatal("browser flags duplicated")
	}
	usb, err := New(Options{AudioModel: "scarlett-solo-4"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(usb.AudioInputName(), "alsa_input.usb-Focusrite_Scarlett_Solo_") {
		t.Fatalf("unexpected USB audio input name: %q", usb.AudioInputName())
	}
}

func TestLiteralOptionsDoNotChangeShellGrammar(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the profile script runs only in the Linux guest")
	}
	p, e := New(Options{Username: "alpha", BrowserUsername: "beta", AudioDescription: "Desktop (USB)", ExtensionName: "Tab Tools"})
	if e != nil {
		t.Fatal(e)
	}
	s := p.Linux("sudo -u cage-browser true\ncat <<'PULSE'\nload-module module-null-sink sink_name=cage_output sink_properties=device.description=Cage\nPULSE\n")
	cmd := exec.Command("bash", "-n")
	cmd.Stdin = strings.NewReader(s)
	if b, e := cmd.CombinedOutput(); e != nil {
		t.Fatalf("invalid generated shell: %v %s", e, b)
	}
}

func TestVirGLSetupRefreshesIndexesOnlyWhenPackagesMissing(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the profile script runs only in the Linux guest")
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash unavailable")
	}
	p, err := New(Options{Username: "alex", BrowserUsername: "web", GPUBackend: "virgl", GraphicsBackend: "opengl"})
	if err != nil {
		t.Fatal(err)
	}
	rendered := p.Linux("# New website passwords belong to the host vault. Keep existing browser data.")
	virgl, _, ok := strings.Cut(rendered, "\n# New website passwords belong to the host vault.")
	if !ok || !strings.Contains(virgl, "# CAGE_VIRGL_SETUP") {
		t.Fatalf("VirGL setup block not rendered: %s", rendered)
	}

	apt, err := os.ReadFile("../cage/guest-apt.sh")
	if err != nil {
		t.Fatal(err)
	}
	hostTools := []string{"cat", "env", "find", "grep", "sh", "sleep", "test"}
	hostPaths := make(map[string]string, len(hostTools))
	for _, name := range hostTools {
		path, err := exec.LookPath(name)
		if err != nil {
			t.Skipf("%s unavailable: %v", name, err)
		}
		hostPaths[name] = path
	}

	for _, mode := range []string{"all-installed", "multiarch-installed", "foreign-arch-only", "missing-package", "update-failure", "install-failure"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			bin := filepath.Join(dir, "bin")
			lists := filepath.Join(dir, "lists")
			if err := os.MkdirAll(bin, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(lists, 0o700); err != nil {
				t.Fatal(err)
			}
			for name, contents := range map[string]string{
				"security_Packages.lz4": "",
				"archive_Packages":      "package index",
				"lock":                  "",
			} {
				if err := os.WriteFile(filepath.Join(lists, name), []byte(contents), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			for name, target := range hostPaths {
				if err := os.Symlink(target, filepath.Join(bin, name)); err != nil {
					t.Fatal(err)
				}
			}

			tools := map[string]string{
				"Xtigervnc": `echo "  -rendernode path"`,
				"stat":      `echo render`,
				"getent":    `exit 0`,
				"usermod":   `exit 0`,
				"sudo":      `if [ "${1:-}" = -u ]; then shift 2; fi; exec "$@"`,
				"dpkg": `[ "${1:-}" = --print-architecture ]
printf 'amd64\n'`,
				"dpkg-query": `pkg=""
fmt=""
for arg in "$@"; do
  case "$arg" in
    -f=*) fmt="${arg#-f=}";;
  esac
  pkg="$arg"
done
render_entry() {
  arch="$1"
  status="$2"
  case "$fmt" in
    '${Architecture}:${Status}\n') printf '%s:%s\n' "$arch" "$status";;
    '${Status}\n') printf '%s\n' "$status";;
    '${Status}') printf '%s' "$status";;
    *) echo "unexpected dpkg-query format: $fmt" >&2; exit 93;;
  esac
}
case "$MODE" in
  all-installed)
    render_entry amd64 'install ok installed'
    exit 0;;
  multiarch-installed)
    render_entry amd64 'install ok installed'
    if [ "$pkg" = libegl1 ]; then
      # 分开写入两条记录，让测试覆盖读取方在第二次写入前关闭管道的情况。
      sleep 0.2
      render_entry i386 'install ok installed'
    fi
    exit 0;;
  foreign-arch-only)
    if [ "$pkg" = libgl1-mesa-dri ]; then
      render_entry amd64 'deinstall ok config-files'
      render_entry i386 'install ok installed'
      exit 0
    fi
    render_entry amd64 'install ok installed'
    exit 0;;
  *)
    if [ "$pkg" != mesa-vulkan-drivers ]; then
      render_entry amd64 'install ok installed'
      exit 0
    fi
    exit 1;;
esac`,
				"apt-get": `set -eu
cat >/dev/null
[ "${DEBIAN_FRONTEND:-}" = noninteractive ]
[ "${APT_CONFIG:-}" = "$FIXTURE/apt.conf" ]
action=""
for arg in "$@"; do
  case "$arg" in
    update|install) action="$arg"; break;;
  esac
done
printf '%s:%s\n' "$action" "$*" >> "$FIXTURE/requests"
case "$action" in
  update)
    has_pre_invoke=0
    has_error_mode=0
    prev=""
    for arg in "$@"; do
      if [ "$prev" = -o ]; then
        case "$arg" in
          APT::Update::Pre-Invoke::=*)
            sh -ec "${arg#*=}"
            has_pre_invoke=1;;
          APT::Update::Error-Mode=any)
            has_error_mode=1;;
        esac
      fi
      prev="$arg"
    done
    [ "$has_pre_invoke" = 1 ]
    [ "$has_error_mode" = 1 ]
    [ ! -e "$FIXTURE/lists/security_Packages.lz4" ]
    [ -s "$FIXTURE/lists/archive_Packages" ]
    [ -f "$FIXTURE/lists/lock" ]
    if [ "$MODE" = update-failure ]; then
      echo "E: Failed to fetch index" >&2
      exit 100
    fi
    printf 'fresh index\n' > "$FIXTURE/lists/security_Packages.lz4"
    ;;
  install)
    if [ ! -s "$FIXTURE/lists/security_Packages.lz4" ]; then
      echo "E: Unable to locate package mesa-vulkan-drivers" >&2
      exit 100
    fi
    if [ "$MODE" = install-failure ]; then
      echo "E: Failed to fetch archive" >&2
      exit 100
    fi
    ;;
  *)
    exit 91;;
esac`,
			}
			for name, body := range tools {
				if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
					t.Fatal(err)
				}
			}

			script := "cage_apt_lock_wait=3\n" + string(apt) + "\n" + virgl
			script = strings.ReplaceAll(script, "/usr/bin/Xtigervnc", `"$FIXTURE/bin/Xtigervnc"`)
			script = strings.ReplaceAll(script, "/dev/dri/renderD128", "/dev/null")
			script = strings.ReplaceAll(script, "/var/lib/apt/lists", `"$FIXTURE/lists"`)

			cmd := exec.Command(bash, "-s")
			cmd.Env = []string{
				"PATH=" + bin,
				"FIXTURE=" + dir,
				"MODE=" + mode,
				"CAGE_APT_CONFIG=" + filepath.Join(dir, "apt.conf"),
			}
			cmd.Stdin = strings.NewReader("set -euo pipefail\n" + script + "\nprintf 'AFTER_STEP\\n'\n")
			out, err := cmd.CombinedOutput()
			requestsBytes, _ := os.ReadFile(filepath.Join(dir, "requests"))
			requests := strings.TrimSpace(string(requestsBytes))

			switch mode {
			case "all-installed", "multiarch-installed":
				if err != nil {
					t.Fatalf("unexpected error: %v\n%s", err, out)
				}
				if requests != "" {
					t.Fatalf("apt-get should not run when native VirGL packages are already installed, got:\n%s", requests)
				}
				if !strings.Contains(string(out), "AFTER_STEP") {
					t.Fatalf("trailing stdin line did not run:\n%s", out)
				}
			case "missing-package", "foreign-arch-only":
				if err != nil {
					t.Fatalf("virGL setup failed: %v\noutput:\n%s\nrequests:\n%s", err, out, requests)
				}
				lines := strings.Split(requests, "\n")
				if len(lines) != 2 || !strings.HasPrefix(lines[0], "update:") || !strings.HasPrefix(lines[1], "install:") {
					t.Fatalf("expected update then install, got:\n%s", requests)
				}
				for _, pkg := range []string{"libgl1-mesa-dri", "libegl1", "mesa-vulkan-drivers"} {
					if !strings.Contains(lines[1], pkg) {
						t.Fatalf("install missing %q: %s", pkg, lines[1])
					}
				}
				if !strings.Contains(string(out), "AFTER_STEP") {
					t.Fatalf("apt-get consumed script stdin:\n%s", out)
				}
			case "update-failure":
				if err == nil {
					t.Fatalf("update failure unexpectedly succeeded:\n%s", out)
				}
				if !strings.Contains(string(out), "E: Failed to fetch index") {
					t.Fatalf("missing simulated apt-get update failure output in:\n%s", out)
				}
				if !strings.HasPrefix(requests, "update:") || strings.Contains(requests, "\ninstall:") {
					t.Fatalf("expected only update before failure, got:\n%s", requests)
				}
				if strings.Contains(string(out), "AFTER_STEP") {
					t.Fatalf("script continued after failed update:\n%s", out)
				}
			case "install-failure":
				if err == nil {
					t.Fatalf("install failure unexpectedly succeeded:\n%s", out)
				}
				if !strings.Contains(string(out), "E: Failed to fetch archive") {
					t.Fatalf("missing simulated apt-get install failure output in:\n%s", out)
				}
				lines := strings.Split(requests, "\n")
				if len(lines) != 2 || !strings.HasPrefix(lines[0], "update:") || !strings.HasPrefix(lines[1], "install:") {
					t.Fatalf("expected update then failed install, got:\n%s", requests)
				}
				if strings.Contains(string(out), "AFTER_STEP") {
					t.Fatalf("script continued after failed install:\n%s", out)
				}
			}
		})
	}
}
