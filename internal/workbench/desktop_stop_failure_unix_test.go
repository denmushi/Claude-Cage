//go:build !windows

package workbench

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// A stop that systemd refuses while the unit stays active must fail the
// launcher: reporting success would show a running session as stopped, and a
// delete would remove the profile under it. A refused stop of a unit that is
// no longer active is still a success.
func TestDesktopLaunchersFailWhenTheUnitCannotBeStopped(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash unavailable")
	}
	const id = "0123456789abcdef01234567"
	for _, tc := range []struct {
		name, script string
		args         []string
		kept         string // under HOME; must survive a stop that did not take effect
	}{
		{"account stop", linuxAccountDesktop, []string{id, "default", "stop"}, ""},
		{"account delete", linuxAccountDesktop, []string{id, "default", "delete"}, ".local/share/desktop-profiles/" + id},
		{"default delete", linuxAccountDesktop, []string{"default", "default", "delete"}, ".config/Claude"},
		{"application stop", linuxAppDesktop, []string{id, "stop"}, ""},
	} {
		for _, mode := range []string{"stuck", "gone"} {
			t.Run(tc.name+"/"+mode, func(t *testing.T) {
				home, bin := t.TempDir(), t.TempDir()
				for name, body := range map[string]string{
					"sudo":  `exec "$@"`,
					"flock": `exit 0`,
					// Every stop is refused. The unit is active before it; afterwards
					// only when it is stuck.
					"systemctl": `case "$1" in
show) echo active ;;
stop) echo stop >> "$FIXTURE/stops"; exit 1 ;;
is-active) [ "$MODE" = stuck ] || [ ! -s "$FIXTURE/stops" ] ;;
esac`,
				} {
					if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
						t.Fatal(err)
					}
				}
				if tc.kept != "" {
					if err := os.MkdirAll(filepath.Join(home, tc.kept), 0o700); err != nil {
						t.Fatal(err)
					}
				}
				cmd := exec.Command(bash, append([]string{"-c", tc.script, "--"}, tc.args...)...)
				cmd.Env = []string{"HOME=" + home, "PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"), "FIXTURE=" + bin, "MODE=" + mode}
				out, err := cmd.CombinedOutput()
				if stops, _ := os.ReadFile(filepath.Join(bin, "stops")); len(stops) == 0 {
					t.Fatalf("the launcher never asked systemd to stop the unit: %v\n%s", err, out)
				}
				if (err == nil) != (mode == "gone") {
					t.Fatalf("mode %s: err=%v\n%s", mode, err, out)
				}
				if tc.kept == "" {
					return
				}
				_, statErr := os.Stat(filepath.Join(home, tc.kept))
				if kept := statErr == nil; kept != (mode == "stuck") {
					t.Fatalf("mode %s: profile kept=%t\n%s", mode, kept, out)
				}
			})
		}
	}
}
