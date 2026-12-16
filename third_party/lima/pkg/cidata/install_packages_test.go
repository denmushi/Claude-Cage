// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package cidata

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"gotest.tools/v3/assert"
)

func renderedInstallPackagesScript(t *testing.T) string {
	t.Helper()
	args := &TemplateArgs{
		Name:       "default",
		User:       "foo",
		UID:        501,
		Home:       "/home/foo.guest",
		Shell:      "/bin/bash",
		SSHPubKeys: []string{"ssh-rsa dummy foo@example.com"},
		MountType:  "reverse-sshfs",
		CACerts:    CACerts{RemoveDefaults: &defaultRemoveDefaults},
	}
	layout, err := ExecuteTemplateCIDataISO(args)
	assert.NilError(t, err)
	for _, f := range layout {
		if f.Path == "boot.Linux/30-install-packages.sh" {
			b, err := io.ReadAll(f.Reader)
			assert.NilError(t, err)
			return string(b)
		}
	}
	t.Fatal("30-install-packages.sh missing from cidata layout")
	return ""
}

// The shipped apt_get_progress function, exactly as rendered into cidata.
func aptGetProgressFunction(t *testing.T) string {
	t.Helper()
	script := renderedInstallPackagesScript(t)
	start := strings.Index(script, "apt_get_progress() {\n")
	assert.Assert(t, start >= 0, "apt_get_progress missing")
	end := strings.Index(script[start:], "\n}\n")
	assert.Assert(t, end >= 0, "apt_get_progress unterminated")
	return script[start : start+end+3]
}

// #1684: downloads report progress, and dpkg never runs with the status pipe.
func TestInstallPackagesDownloadsWithProgressBeforeInstall(t *testing.T) {
	script := strings.ReplaceAll(renderedInstallPackagesScript(t), "\\\n", " ")
	update := strings.Index(script, "apt_get_progress update ")
	download := strings.Index(script, "apt_get_progress install -y --no-upgrade --no-install-recommends -q --download-only ${pkgs}\n")
	install := strings.Index(script, "\t\tapt-get install -y --no-upgrade --no-install-recommends -q ${pkgs}\n")
	assert.Assert(t, update >= 0 && download > update && install > download, "update %d, download %d, install %d", update, download, install)
	assert.Assert(t, !strings.Contains(script, "apt_get_progress install -y --no-upgrade --no-install-recommends -q ${pkgs}"))
}

const fakeAptGet = `#!/bin/sh
printf '%s\n' "$*" >> "$FIXTURE/args"
status() { printf 'dlstatus:%s:%s:Retrieving file %s of 3 (%s remaining)\n' "$1" "$2" "$1" "$3" >&3; }
case "$MODE" in
progress)
  printf 'Get:1 https://deb.debian.org/debian trixie/main amd64 Packages [9600 kB]\n'
  # Connecting: zero progress with a changing ETA is not progress.
  status 1 0.0000 '10min 0s'; status 1 0.0000 '9min 59s'; status 1 0.0000 '1:02:03'
  # The same file grows in small steps without any other output.
  status 1 0.2000 '1h'; status 1 0.4000 '1h'; status 1 0.7000 '1h'; status 1 1.3000 '1h'
  # The forwarded line must reach the log while the transfer is still running.
  i=0
  until grep -q '^apt-get update: 1\.3% downloaded$' "$OUT"; do
    i=$((i + 1))
    if [ "$i" -gt 100 ]; then echo 'progress was not forwarded during the transfer' >&2; exit 97; fi
    sleep 0.1
  done
  # Repeated, then falling (total grew), then a sub-threshold rise.
  status 1 1.3000 '50min'; status 1 1.3000 '2h'; status 1 1.0000 '2h'; status 1 1.4000 '2h'
  status 2 2.0000 '1min'
  printf 'pmstatus:rsync:90.0000:Installing rsync\n' >&3
  printf 'Fetched 9600 kB in 12min 18s (13.0 kB/s)\n'
  ;;
stalled)
  printf 'Get:1 https://deb.debian.org/debian trixie/main amd64 Packages [9600 kB]\n'
  # The same percentage repeated with a changing ETA, then (total grew) zero.
  for eta in '1h' '59min' '1h 2min' '3h'; do status 1 3.0000 "$eta"; done
  for eta in '10min 0s' '9min 59s' '12min 3s' '1:02:03' 'unknown'; do status 1 0.0000 "$eta"; done
  printf 'dlstatus:1:abc:Retrieving file 1 of 3\n' >&3
  printf 'dlstatus:1:-50.0000:Retrieving file 1 of 3\n' >&3
  printf 'pmstatus:rsync:99.0000:Installing rsync\n' >&3
  printf 'media-change: 50.0000\n' >&3
  ;;
fail)
  printf 'Get:1 https://deb.debian.org/debian trixie/main amd64 Packages [9600 kB]\n'
  status 1 0.0000 '1h'; status 1 5.0000 '1h'
  echo 'E: Failed to fetch https://deb.debian.org/debian/dists/trixie/main/binary-amd64/Packages.xz  Connection timed out' >&2
  exit 100
  ;;
no-python)
  exit 3
  ;;
esac
`

func runAptGetProgress(t *testing.T, mode, path string) (stdout, stderr, args string, code int) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	assert.NilError(t, os.Mkdir(bin, 0o755))
	assert.NilError(t, os.WriteFile(filepath.Join(bin, "apt-get"), []byte(fakeAptGet), 0o755))
	outPath := filepath.Join(dir, "out")
	out, err := os.Create(outPath)
	assert.NilError(t, err)
	if path == "" {
		path = bin
	} else {
		path = bin + string(os.PathListSeparator) + path
	}
	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", "set -eux\n"+aptGetProgressFunction(t)+
		"apt_get_progress update -o Acquire::Languages=none\necho continued\n")
	cmd.Env = append(os.Environ(), "PATH="+path, "FIXTURE="+dir, "MODE="+mode, "OUT="+outPath)
	// A file, not a pipe: the fake apt-get reads it to see what the log shows.
	cmd.Stdout = out
	var errBuf strings.Builder
	cmd.Stderr = &errBuf
	err = cmd.Run()
	assert.NilError(t, out.Close())
	if exitErr := (*exec.ExitError)(nil); errors.As(err, &exitErr) {
		code = exitErr.ExitCode()
	} else {
		assert.NilError(t, err)
	}
	b, _ := os.ReadFile(outPath)
	a, _ := os.ReadFile(filepath.Join(dir, "args"))
	return string(b), errBuf.String(), string(a), code
}

func progressLines(stdout string) []string {
	var lines []string
	for _, line := range strings.Split(stdout, "\n") {
		if strings.HasSuffix(line, "% downloaded") {
			lines = append(lines, line)
		}
	}
	return lines
}

// #1684: a single slow index prints one Get: line until it finishes. The
// first-boot watcher must see its growth, and must not see repeated or
// zero-progress status, ETA changes, or a failing download as progress.
func TestAptGetProgress(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("guest boot script")
	}
	sysPath := os.Getenv("PATH")

	t.Run("growth during a silent transfer", func(t *testing.T) {
		stdout, stderr, args, code := runAptGetProgress(t, "progress", sysPath)
		assert.Equal(t, code, 0, stderr)
		assert.DeepEqual(t, progressLines(stdout), []string{
			"apt-get update: 0.7% downloaded",
			"apt-get update: 1.3% downloaded",
			"apt-get update: 2.0% downloaded",
		})
		assert.Assert(t, strings.Contains(stdout, "Get:1 https://deb.debian.org/debian trixie/main amd64 Packages [9600 kB]\n"))
		assert.Assert(t, strings.Contains(stdout, "Fetched 9600 kB"))
		assert.Assert(t, strings.HasSuffix(stdout, "continued\n"), stdout)
		assert.Assert(t, !strings.Contains(stdout, "dlstatus") && !strings.Contains(stdout, "remaining"), stdout)
		assert.Equal(t, args, "-o APT::Status-Fd=3 update -o Acquire::Languages=none\n")
	})

	t.Run("stalled status is not progress", func(t *testing.T) {
		stdout, stderr, _, code := runAptGetProgress(t, "stalled", sysPath)
		assert.Equal(t, code, 0, stderr)
		assert.DeepEqual(t, progressLines(stdout), []string(nil))
		assert.Assert(t, !strings.Contains(stdout, "dlstatus") && !strings.Contains(stdout, "pmstatus"), stdout)
	})

	t.Run("apt failure stays fatal and visible", func(t *testing.T) {
		stdout, stderr, _, code := runAptGetProgress(t, "fail", sysPath)
		assert.Equal(t, code, 100, stderr)
		assert.Assert(t, strings.Contains(stderr, "E: Failed to fetch https://deb.debian.org/debian/dists/trixie/main/binary-amd64/Packages.xz  Connection timed out"))
		assert.DeepEqual(t, progressLines(stdout), []string{"apt-get update: 5.0% downloaded"})
		assert.Assert(t, !strings.Contains(stdout, "continued"), stdout)
	})

	t.Run("without python apt runs unchanged", func(t *testing.T) {
		// PATH holds only the fake apt-get, so no python3 is found.
		stdout, _, args, code := runAptGetProgress(t, "no-python", "")
		assert.Equal(t, code, 3)
		assert.Equal(t, args, "update -o Acquire::Languages=none\n")
		assert.Assert(t, !strings.Contains(stdout, "continued"), stdout)
	})
}
