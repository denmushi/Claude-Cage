package cage

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// #1509: an account's standalone browser unlocks its keyring with
// gnome-keyring-daemon and gdbus, in a guest that never installed Claude
// Desktop. The base services step must install them when either is missing.
func TestGuestServicesInstallAccountBrowserKeyringTools(t *testing.T) {
	skipGuestScriptOnWindows(t)
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash unavailable")
	}
	start := strings.Index(guestServices, "if ! command -v ip >/dev/null")
	if start < 0 {
		t.Fatal("dependency step not found in guest-services.sh")
	}
	end := strings.Index(guestServices[start:], "\nfi\n")
	if end < 0 {
		t.Fatal("dependency step not found in guest-services.sh")
	}
	for _, tc := range []struct {
		name, missing string
		install       bool
	}{
		{"keyring daemon missing", "gnome-keyring-daemon", true},
		{"gdbus missing", "gdbus", true},
		{"all present", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := t.TempDir()
			tools := map[string]string{
				// Drops `env NAME=value…` and runs the command.
				"sudo":    `shift; while case "$1" in *=*) true ;; *) false ;; esac; do shift; done; exec "$@"`,
				"apt-get": `printf '%s\n' "$*" > "$FIXTURE/apt"`,
			}
			for _, name := range []string{"ip", "iptables", "Xtigervnc", "openbox", "xrandr", "xdotool", "ibus-daemon", "python3", "gnome-keyring-daemon", "gdbus"} {
				if name != tc.missing {
					tools[name] = "exit 0"
				}
			}
			for name, body := range tools {
				if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			step := guestServices[start : start+end+4]
			step = strings.ReplaceAll(step, "/usr/sbin/iptables", filepath.Join(bin, "iptables"))
			step = strings.ReplaceAll(step, "/usr/bin/python3", filepath.Join(bin, "python3"))
			cmd := exec.Command(bash, "-c", "set -euo pipefail\n"+guestTools+"\n"+step)
			// Only the stand-ins are on PATH, so the host's own tools do not count.
			cmd.Env = []string{"PATH=" + bin, "FIXTURE=" + bin}
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			args, err := os.ReadFile(filepath.Join(bin, "apt"))
			if installed := err == nil; installed != tc.install {
				t.Fatalf("apt-get ran=%t, want %t: %s", installed, tc.install, args)
			}
			for _, pkg := range []string{" gnome-keyring", " libglib2.0-bin"} {
				if tc.install && !strings.Contains(string(args), pkg) {
					t.Fatalf("install lacks%s: %s", pkg, args)
				}
			}
		})
	}
}

func TestGuestAPTInstallStepsRefreshIndexesAndPreserveStdin(t *testing.T) {
	skipGuestScriptOnWindows(t)
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash unavailable")
	}

	extractIf := func(script, prefix string) string {
		t.Helper()
		start := strings.Index(script, prefix)
		if start < 0 {
			t.Fatalf("step %q not found", prefix)
		}
		end := strings.Index(script[start:], "\nfi\n")
		if end < 0 {
			t.Fatalf("step %q unterminated", prefix)
		}
		return script[start : start+end+4]
	}

	setupEnd := strings.Index(guestDependencies, "\nif ! id cage-browser")
	if setupEnd < 0 {
		t.Fatal("guest-setup.sh browser account step not found")
	}

	type stepCase struct {
		name     string
		raw      string
		wantPkg  string
		softFail string
	}

	steps := []stepCase{
		{
			name:    "guest-services/base",
			raw:     extractIf(guestServices, "if ! command -v ip >/dev/null"),
			wantPkg: "iptables",
		},
		{
			name:    "guest-services/xdg-utils",
			raw:     extractIf(guestServices, "if ! command -v xdg-mime >/dev/null"),
			wantPkg: "xdg-utils",
		},
		{
			name:     "phone-desktop",
			raw:      extractIf(PhoneDesktopProvisionScript(), "if [ -x /usr/bin/claude-desktop ]"),
			wantPkg:  "python3-pil",
			softFail: "手机 Desktop 组件暂未就绪，可在电脑上修复 Desktop 安装。",
		},
		{
			name:    "guest-setup",
			raw:     guestDependencies[:setupEnd] + "\n",
			wantPkg: "iptables",
		},
	}

	// Host utilities required by the shell harness without exposing host desktop/network binaries.
	hostTools := []string{"cat", "env", "find", "grep", "sh"}
	hostPaths := make(map[string]string, len(hostTools))
	for _, name := range hostTools {
		p, err := exec.LookPath(name)
		if err != nil {
			t.Skipf("%s unavailable: %v", name, err)
		}
		hostPaths[name] = p
	}

	for _, sc := range steps {
		for _, mode := range []string{"empty-lists-and-stdin", "update-failure", "install-failure", "unset-apt-config", "already-installed"} {
			if mode == "unset-apt-config" && sc.name != "guest-services/base" {
				continue
			}
			if mode == "install-failure" && sc.name != "phone-desktop" && sc.name != "guest-services/base" {
				continue
			}
			if mode == "already-installed" && sc.name == "guest-setup" {
				continue
			}
			t.Run(sc.name+"/"+mode, func(t *testing.T) {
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
					"sudo": `exec "$@"`,
					"apt-get": `set -eu
cat >/dev/null
[ "${DEBIAN_FRONTEND:-}" = noninteractive ]
[ "${APT_CONFIG:-}" = "$WANT_APT_CONFIG" ]
[ "$1" = -o ]
case "$2" in DPkg::Lock::Timeout=*) ;; *) exit 92;; esac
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
      echo "E: Unable to locate package" >&2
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

				switch sc.name {
				case "guest-services/base":
					for _, name := range []string{"ip", "Xtigervnc", "openbox", "xrandr", "xdotool", "ibus-daemon", "python3", "gnome-keyring-daemon", "gdbus"} {
						tools[name] = "exit 0"
					}
					if mode == "already-installed" {
						tools["iptables"] = "exit 0"
					}
				case "guest-services/xdg-utils":
					if mode == "already-installed" {
						tools["xdg-mime"] = "exit 0"
					}
				case "phone-desktop":
					tools["claude-desktop"] = "exit 0"
					tools["python3"] = "exit 0"
					if mode == "already-installed" {
						tools["xsettingsd"] = "exit 0"
					}
				}

				for name, body := range tools {
					if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
						t.Fatal(err)
					}
				}

				step := guestTools + "\n" + sc.raw
				step = strings.ReplaceAll(step, "/var/lib/apt/lists", `"$FIXTURE/lists"`)
				step = strings.ReplaceAll(step, "/usr/sbin/iptables", `"$FIXTURE/bin/iptables"`)
				step = strings.ReplaceAll(step, "/usr/bin/python3", `"$FIXTURE/bin/python3"`)
				step = strings.ReplaceAll(step, "/usr/bin/claude-desktop", `"$FIXTURE/bin/claude-desktop"`)

				wantAptConfig := filepath.Join(dir, "apt.conf")
				envVars := []string{"PATH=" + bin, "FIXTURE=" + dir, "MODE=" + mode}
				if mode == "unset-apt-config" {
					wantAptConfig = "/dev/null"
				} else {
					envVars = append(envVars, "CAGE_APT_CONFIG="+wantAptConfig)
				}
				envVars = append(envVars, "WANT_APT_CONFIG="+wantAptConfig)

				cmd := exec.Command(bash, "-s")
				cmd.Env = envVars
				cmd.Stdin = strings.NewReader("set -euo pipefail\n" + step + "\nprintf 'AFTER_STEP\\n'\n")
				out, err := cmd.CombinedOutput()
				requestsBytes, _ := os.ReadFile(filepath.Join(dir, "requests"))
				requests := strings.TrimSpace(string(requestsBytes))

				if action, failed := strings.CutSuffix(mode, "-failure"); failed && !strings.Contains(string(out), "APT_FAILED exit=100 command=apt-get "+action) {
					t.Fatalf("missing APT failure marker: %s", out)
				}
				switch mode {
				case "already-installed":
					if err != nil {
						t.Fatalf("unexpected error: %v\n%s", err, out)
					}
					if requests != "" {
						t.Fatalf("apt-get should not run when already installed, got:\n%s", requests)
					}
					if !strings.Contains(string(out), "AFTER_STEP") {
						t.Fatalf("trailing stdin line did not run:\n%s", out)
					}
				case "update-failure":
					if !strings.Contains(string(out), "E: Failed to fetch index") {
						t.Fatalf("missing simulated apt-get update failure output in:\n%s", out)
					}
					if sc.softFail != "" {
						if err != nil {
							t.Fatalf("soft-fail step aborted script: %v\n%s", err, out)
						}
						if !strings.Contains(string(out), sc.softFail) {
							t.Fatalf("missing soft-fail warning %q in:\n%s", sc.softFail, out)
						}
						if !strings.Contains(string(out), "AFTER_STEP") {
							t.Fatalf("soft-fail step lost trailing stdin:\n%s", out)
						}
					} else {
						if err == nil {
							t.Fatalf("update failure unexpectedly succeeded:\n%s", out)
						}
						if strings.Contains(string(out), "AFTER_STEP") {
							t.Fatalf("script continued after failed update:\n%s", out)
						}
					}
					if !strings.HasPrefix(requests, "update:") || strings.Contains(requests, "\ninstall:") {
						t.Fatalf("expected only update before failure, got requests:\n%s", requests)
					}
				case "install-failure":
					if !strings.Contains(string(out), "E: Failed to fetch archive") {
						t.Fatalf("missing simulated apt-get install failure output in:\n%s", out)
					}
					if sc.softFail != "" {
						if err != nil {
							t.Fatalf("soft-fail step aborted on install failure: %v\n%s", err, out)
						}
						if !strings.Contains(string(out), sc.softFail) {
							t.Fatalf("missing soft-fail warning %q in:\n%s", sc.softFail, out)
						}
						if !strings.Contains(string(out), "AFTER_STEP") {
							t.Fatalf("soft-fail step lost trailing stdin on install failure:\n%s", out)
						}
					} else {
						if err == nil {
							t.Fatalf("install failure unexpectedly succeeded:\n%s", out)
						}
						if strings.Contains(string(out), "AFTER_STEP") {
							t.Fatalf("script continued after failed install:\n%s", out)
						}
					}
					lines := strings.Split(requests, "\n")
					if len(lines) != 2 || !strings.HasPrefix(lines[0], "update:") || !strings.HasPrefix(lines[1], "install:") {
						t.Fatalf("expected update then failed install, got:\n%s", requests)
					}
				default:
					if err != nil {
						t.Fatalf("step failed: %v\noutput:\n%s\nrequests:\n%s", err, out, requests)
					}
					lines := strings.Split(requests, "\n")
					if len(lines) != 2 || !strings.HasPrefix(lines[0], "update:") || !strings.HasPrefix(lines[1], "install:") {
						t.Fatalf("expected update then install, got:\n%s", requests)
					}
					if !strings.Contains(lines[1], sc.wantPkg) {
						t.Fatalf("install missing %q: %s", sc.wantPkg, lines[1])
					}
					if !strings.Contains(string(out), "AFTER_STEP") {
						t.Fatalf("apt-get consumed script stdin; trailing line never ran:\n%s", out)
					}
				}
			})
		}
	}
}
