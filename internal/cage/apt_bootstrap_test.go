package cage

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestAPTBootstrapUpgradeFailureAndRetry(t *testing.T) {
	skipGuestScriptOnWindows(t)
	for _, mode := range []string{"current", "upgrade", "download-failure", "stale-candidate", "unconfigured", "no-utils"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			version := "3.0.3"
			if mode == "current" {
				version = "3.0.4"
			}
			os.WriteFile(filepath.Join(dir, "version"), []byte(version), 0600)
			os.WriteFile(filepath.Join(dir, "os-release"), []byte("ID=debian\nVERSION_ID=13\n"), 0600)
			os.WriteFile(filepath.Join(dir, "sentinel"), []byte("personal data stays"), 0600)
			commands := map[string]string{
				"sudo": "#!/bin/sh\nexec \"$@\"\n",
				"dpkg-query": `#!/bin/sh
case "$*" in
 *apt-utils*)
  case "$MODE" in no-utils) exit 1;; unconfigured) echo 'install ok unpacked';; *) echo 'install ok installed';; esac;;
 *) cat "$FIXTURE/version";;
esac
`,
				"dpkg": `#!/bin/sh
[ "$2" != 3.0.3 ]
`,
				"apt-get": `#!/bin/sh
printf '%s\n' "$*" >> "$FIXTURE/requests"
case "$*" in
 *Acquire::Retries=0*) ;; *) exit 92;;
esac
case "$*" in
 *'install '*)
  [ "$MODE" != download-failure ] || exit 100
  [ "$MODE" = stale-candidate ] || echo 3.0.4 > "$FIXTURE/version";;
esac
`,
			}
			for name, body := range commands {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0755); err != nil {
					t.Fatal(err)
				}
			}
			script := strings.ReplaceAll(APTBootstrapScript, ". /etc/os-release", ". \"$FIXTURE/os-release\"")
			run := func() ([]byte, error) {
				cmd := exec.Command("sh", "-c", script+"\nprintf continued >> \"$FIXTURE/continued\"\n")
				cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "FIXTURE="+dir, "MODE="+mode, "TMPDIR="+dir)
				return cmd.CombinedOutput()
			}
			out, err := run()
			requests, _ := os.ReadFile(filepath.Join(dir, "requests"))
			fail := mode == "download-failure" || mode == "stale-candidate"
			if fail {
				if err == nil {
					t.Fatalf("failure continued: %s", out)
				}
				if mode == "download-failure" && !strings.Contains(string(out), "APT_FAILED exit=100 command=apt-get ") {
					t.Fatalf("failed bootstrap did not report its APT command: %s", out)
				}
				if _, err := os.Stat(filepath.Join(dir, "continued")); !os.IsNotExist(err) {
					t.Fatal("continued after failed bootstrap")
				}
				mode = "upgrade"
				if out, err := run(); err != nil {
					t.Fatalf("retry failed: %v %s", err, out)
				}
			} else if err != nil {
				t.Fatalf("%v %s", err, out)
			}
			if mode == "current" && len(requests) != 0 {
				t.Fatal("current version used network")
			}
			if strings.Contains(string(requests), "apt-utils") && (mode == "unconfigured" || mode == "no-utils") {
				t.Fatal("upgraded uninstalled apt-utils")
			}
			if data, _ := os.ReadFile(filepath.Join(dir, "sentinel")); string(data) != "personal data stays" {
				t.Fatal("personal data changed")
			}
		})
	}
}

func TestAPTBootstrapPrefersHTTPSAndFallsBackToHTTP(t *testing.T) {
	skipGuestScriptOnWindows(t)
	for _, tc := range []struct {
		mode, want string
		ok         bool
	}{
		{"https-only-network", "https\n", true},
		{"missing-translation", "https\n", true},
		{"http-only-network", "https\nhttp\n", true},
		{"no-ca-bundle", "http\n", true},
		{"offline", "https\nhttp\n", false},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			dir := t.TempDir()
			os.WriteFile(filepath.Join(dir, "version"), []byte("3.0.3"), 0600)
			os.WriteFile(filepath.Join(dir, "os-release"), []byte("ID=debian\nVERSION_ID=13\n"), 0600)
			if tc.mode != "no-ca-bundle" {
				os.WriteFile(filepath.Join(dir, "ca.crt"), []byte("bundle"), 0600)
			}
			commands := map[string]string{
				"sudo":       "#!/bin/sh\nexec \"$@\"\n",
				"dpkg-query": "#!/bin/sh\ncat \"$FIXTURE/version\"\n",
				"dpkg":       "#!/bin/sh\n[ \"$2\" != 3.0.3 ]\n",
				"apt-get": `#!/bin/sh
for arg; do
  case "$arg" in Dir::Etc::sourcelist=*) list=${arg#Dir::Etc::sourcelist=};; esac
done
case "$(cat "$list")" in
 *' https://deb.debian.org/'*) scheme=https;;
 *' http://deb.debian.org/'*) scheme=http;;
 *) exit 91;;
esac
case "$*" in
 *' update')
  printf '%s\n' "$scheme" >> "$FIXTURE/updates"
  case "$MODE:$scheme" in
   missing-translation:*)
    case " $* " in
     *' Acquire::Languages=none '*) ;;
     *) echo "404 Translation-en" >&2; exit 100;;
    esac;;
   offline:*|https-only-network:http|http-only-network:https) echo "Connection failed" >&2; exit 100;;
  esac;;
 *'install '*) echo 3.0.4 > "$FIXTURE/version";;
esac
`,
			}
			for name, body := range commands {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0755); err != nil {
					t.Fatal(err)
				}
			}
			script := strings.ReplaceAll(APTBootstrapScript, ". /etc/os-release", ". \"$FIXTURE/os-release\"")
			script = strings.ReplaceAll(script, "/etc/ssl/certs/ca-certificates.crt", "$FIXTURE/ca.crt")
			cmd := exec.Command("sh", "-c", script+"\nprintf continued >> \"$FIXTURE/continued\"\n")
			cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "FIXTURE="+dir, "MODE="+tc.mode, "TMPDIR="+dir)
			out, err := cmd.CombinedOutput()
			updates, _ := os.ReadFile(filepath.Join(dir, "updates"))
			_, continued := os.Stat(filepath.Join(dir, "continued"))
			if string(updates) != tc.want || (err == nil) != tc.ok || (continued == nil) != tc.ok {
				t.Fatalf("sources tried %q, err %v: %s", updates, err, out)
			}
			if tc.ok && strings.Contains(string(out), "APT_FAILED") {
				t.Fatalf("recovered fallback emitted stale APT_FAILED marker: %s", out)
			}
			if !tc.ok && !strings.Contains(string(out), "APT_FAILED exit=100 command=apt-get update") {
				t.Fatalf("failed bootstrap did not report its APT command: %s", out)
			}
		})
	}
}

func TestAPTBootstrapFinishesInterruptedPackageInstallation(t *testing.T) {
	skipGuestScriptOnWindows(t)
	for _, mode := range []string{"interrupted", "clean", "repair-fails"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			os.WriteFile(filepath.Join(dir, "os-release"), []byte("ID=debian\nVERSION_ID=13\n"), 0600)
			os.MkdirAll(filepath.Join(dir, "updates"), 0700)
			if mode != "clean" {
				os.WriteFile(filepath.Join(dir, "updates", "0001"), nil, 0600)
			}
			commands := map[string]string{
				"sudo":       "#!/bin/sh\nexec \"$@\"\n",
				"dpkg-query": "#!/bin/sh\necho 3.0.4\n",
				"dpkg": `#!/bin/sh
case "$*" in
 '--configure -a')
  printf 'configure\n' >> "$FIXTURE/requests"
  [ "$MODE" != repair-fails ] || exit 1
  rm -f "$FIXTURE"/updates/*;;
esac
`,
				"apt-get": "#!/bin/sh\nprintf 'apt-get %s\\n' \"$*\" >> \"$FIXTURE/requests\"\n",
			}
			for name, body := range commands {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0755); err != nil {
					t.Fatal(err)
				}
			}
			script := strings.ReplaceAll(APTBootstrapScript, ". /etc/os-release", ". \"$FIXTURE/os-release\"")
			script = strings.ReplaceAll(script, "/var/lib/dpkg/updates", "$FIXTURE/updates")
			cmd := exec.Command("sh", "-c", script+"\nprintf continued >> \"$FIXTURE/requests\"\n")
			cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "FIXTURE="+dir, "MODE="+mode, "TMPDIR="+dir)
			out, err := cmd.CombinedOutput()
			requests, _ := os.ReadFile(filepath.Join(dir, "requests"))
			want := map[string]string{"interrupted": "configure\ncontinued", "clean": "continued", "repair-fails": "configure\n"}[mode]
			if string(requests) != want || (err != nil) != (mode == "repair-fails") {
				t.Fatalf("requests %q, err %v: %s", requests, err, out)
			}
		})
	}
}

// Issue #1448: the journal replay waits a bounded time for another package
// manager holding dpkg's lock, never touching the lock, and stops at once on any
// other dpkg failure. Both failures leave the marker the host classifies.
func TestAPTBootstrapWaitsBoundedForHeldDpkgLock(t *testing.T) {
	skipGuestScriptOnWindows(t)
	for _, tc := range []struct {
		mode  string
		calls string
		ok    bool
	}{
		{"lock-clears", "configure\nconfigure\n", true},
		{"tools-update", "configure\nconfigure\n", true},
		{"lock-persists", "configure\nconfigure\nconfigure\n", false},
		{"broken", "configure\n", false},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			dir := t.TempDir()
			os.WriteFile(filepath.Join(dir, "os-release"), []byte("ID=debian\nVERSION_ID=13\n"), 0600)
			os.MkdirAll(filepath.Join(dir, "updates"), 0700)
			os.WriteFile(filepath.Join(dir, "updates", "0001"), nil, 0600)
			os.WriteFile(filepath.Join(dir, "lock-frontend"), []byte("held"), 0600)
			commands := map[string]string{
				"sudo":       "#!/bin/sh\nexec \"$@\"\n",
				"dpkg-query": "#!/bin/sh\necho 3.0.4\n",
				"sleep":      "#!/bin/sh\nexit 0\n",
				"dpkg": `#!/bin/sh
[ "$*" = '--configure -a' ] || exit 0
printf 'configure\n' >> "$FIXTURE/requests"
n=$(wc -l < "$FIXTURE/requests")
case "$MODE" in
 lock-clears|tools-update) [ "$n" -ge 2 ] && { rm -f "$FIXTURE"/updates/*; exit 0; };;
 broken) echo 'dpkg: error processing package openbox (--configure):' >&2; exit 1;;
esac
echo 'dpkg: error: dpkg frontend lock was locked by /usr/bin/unattended-upgrade process with pid 812' >&2
exit 2
`,
			}
			for name, body := range commands {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0755); err != nil {
					t.Fatal(err)
				}
			}
			script, shell := APTBootstrapScript, "sh"
			if tc.mode == "tools-update" {
				// An explicit tools update repairs all pending packages even
				// with an empty updates journal. Stop at the end of bootstrap.
				if err := os.Remove(filepath.Join(dir, "updates", "0001")); err != nil {
					t.Fatal(err)
				}
				tools, _, ok := strings.Cut(ToolsUpdateScript(), "\nCAGE_APT_BOOTSTRAP\n")
				if !ok {
					t.Fatal("tools update missing bootstrap")
				}
				script, shell = tools+"\nCAGE_APT_BOOTSTRAP\n", "bash"
			}
			script = strings.ReplaceAll(script, ". /etc/os-release", ". \"$FIXTURE/os-release\"")
			script = strings.ReplaceAll(script, "/var/lib/dpkg/updates", "$FIXTURE/updates")
			script = strings.Replace(script, "lock_wait=300", "lock_wait=10", 1)
			cmd := exec.Command(shell, "-c", script+"\nprintf continued >> \"$FIXTURE/continued\"\n")
			cmd.Env = append(os.Environ(), "HOME="+dir, "PATH="+dir+":"+os.Getenv("PATH"), "FIXTURE="+dir, "MODE="+tc.mode, "TMPDIR="+dir)
			out, err := cmd.CombinedOutput()
			requests, _ := os.ReadFile(filepath.Join(dir, "requests"))
			_, continued := os.Stat(filepath.Join(dir, "continued"))
			if string(requests) != tc.calls || (err == nil) != tc.ok || (continued == nil) != tc.ok {
				t.Fatalf("calls %q, err %v: %s", requests, err, out)
			}
			if !tc.ok && !strings.Contains(string(out), "APT_FAILED exit=") || !tc.ok && !strings.Contains(string(out), "command=dpkg --configure -a") {
				t.Fatalf("failed replay did not report its command: %s", out)
			}
			if data, _ := os.ReadFile(filepath.Join(dir, "lock-frontend")); string(data) != "held" {
				t.Fatal("lock file touched")
			}
		})
	}
}

// The desktop-services installs wait for dpkg's lock with a bound and report
// a failure with the marker; they never run without a lock timeout.
func TestDesktopServicesAPTWaitsForLockAndReports(t *testing.T) {
	skipGuestScriptOnWindows(t)
	if strings.Contains(guestServices, "apt-get install") {
		t.Fatal("desktop services call apt-get without the bounded lock wait")
	}
	for _, tc := range []struct {
		name, want string
		fail       bool
	}{
		{"default", "DPkg::Lock::Timeout=300 install -y xdg-utils", false},
		{"busy", "DPkg::Lock::Timeout=300 install -y xdg-utils", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			os.WriteFile(filepath.Join(dir, "sudo"), []byte("#!/bin/sh\nexec \"$@\"\n"), 0755)
			os.WriteFile(filepath.Join(dir, "apt-get"), []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" > \"$FIXTURE/args\"\n[ \"$FAIL\" != 1 ] || { echo 'E: Could not get lock /var/lib/dpkg/lock-frontend. It is held by process 812 (apt-get)' >&2; exit 100; }\n"), 0755)
			cmd := exec.Command("bash", "-c", "set -euo pipefail\n"+APTFunctions+"cage_apt_get install -y xdg-utils\necho continued")
			fail := "0"
			if tc.fail {
				fail = "1"
			}
			cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "FIXTURE="+dir, "FAIL="+fail)
			out, err := cmd.CombinedOutput()
			args, _ := os.ReadFile(filepath.Join(dir, "args"))
			if !strings.Contains(string(args), tc.want) || (err != nil) != tc.fail || strings.Contains(string(out), "continued") == tc.fail {
				t.Fatalf("args %q err %v: %s", args, err, out)
			}
			if tc.fail && !strings.Contains(string(out), "APT_FAILED exit=100 command=apt-get install -y xdg-utils") {
				t.Fatalf("missing marker: %s", out)
			}
		})
	}
}

func TestGuestAPTListsLockSharesDeadlineWithInstall(t *testing.T) {
	skipGuestScriptOnWindows(t)
	for _, tc := range []struct {
		mode, calls string
		ok          bool
	}{
		{"released", "2\n1\n1\n", true},
		{"held", "2\n1\n0\n", false},
		{"denied", "2\n", false},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			dir := t.TempDir()
			// Use a deterministic clock, without sleeping or invoking real sudo.
			cmd := exec.Command("bash", "-c", "set -euo pipefail\n"+APTFunctions+`
unset SECONDS
SECONDS=0
cage_apt_lock_wait=2
sleep() { SECONDS=$((SECONDS + $1)); }
sudo() {
  for arg in "$@"; do
    case "$arg" in
      DPkg::Lock::Timeout=*) printf '%s\n' "${arg#*=}" >> "$FIXTURE/calls";;
      install) return 0;;
    esac
  done
  if [[ $MODE == released && $SECONDS -ge 1 ]]; then return 0; fi
  if [[ $MODE == denied ]]; then
    echo 'E: Could not open lock file /var/lib/apt/lists/lock - open (13: Permission denied)' >&2
  else
    echo 'E: Could not get lock /var/lib/apt/lists/lock. It is held by process 812 (apt-get)' >&2
  fi
  echo 'E: Unable to lock directory /var/lib/apt/lists/' >&2
  return 100
}
cage_apt_get update
cage_apt_get install -y xdg-utils
`)
			cmd.Env = append(os.Environ(), "FIXTURE="+dir, "MODE="+tc.mode)
			out, err := cmd.CombinedOutput()
			calls, _ := os.ReadFile(filepath.Join(dir, "calls"))
			if (err == nil) != tc.ok || string(calls) != tc.calls {
				t.Fatalf("deadlines %q, err %v: %s", calls, err, out)
			}
			if strings.Contains(string(out), "APT_FAILED exit=100 command=apt-get update") == tc.ok {
				t.Fatalf("unexpected failure evidence: %s", out)
			}
		})
	}
}

func TestGuestInstallEntrypointsCheckAPTFirst(t *testing.T) {
	for name, script := range map[string]string{"lima": DebianPrepareScript, "services": GuestSetup, "start": DefaultConfig().StartScript(), "tools": ToolsUpdateScript()} {
		gate := strings.Index(script, "CAGE_APT_BOOTSTRAP")
		install := strings.Index(script, "cage_apt_get install")
		if name != "lima" {
			helper := strings.Index(script, "cage_apt_get() {")
			refresh := strings.Index(script, "cage_apt_get update")
			if helper < 0 || refresh < helper || install < helper || strings.Count(script, "cage_apt_get() {") != 1 {
				t.Fatalf("%s must load the APT helper once before the first refresh and installation", name)
			}
		}
		if gate < 0 || (install >= 0 && gate > install) {
			t.Fatalf("%s installs before APT check", name)
		}
	}
}
