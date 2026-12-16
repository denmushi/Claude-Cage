//go:build !windows

package containerenv

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var oomID = strings.Repeat("0123456789abcdef", 4)

const cgroupNotEmpty = "Error response from daemon: failed to create task for container: failed to create shim task: OCI runtime create failed: runc create failed: container's cgroup is not empty: 2 process(es) found: unknown"

type fakeScopes struct {
	props   map[string]map[string]any
	stopErr error
	stopped []string
}

func (f *fakeScopes) Properties(_ context.Context, unit string) (map[string]any, error) {
	if properties, ok := f.props[unit]; ok {
		return properties, nil
	}
	return nil, errors.New("unit not loaded")
}
func (f *fakeScopes) Stop(_ context.Context, unit string) error {
	f.stopped = append(f.stopped, unit)
	return f.stopErr
}
func (f *fakeScopes) Close() {}

type startFixture struct {
	r         *Runtime
	container engineContainer
	scopes    *fakeScopes
	opened    int
	dir, unit string
}

// newStartFixture models a rootless Docker container exited by OOM whose
// scope still sits, populated, in Cage's slice. The fake engine fails the
// first `failures` starts with stderr.
func newStartFixture(t *testing.T, failures int, stderr string) *startFixture {
	t.Helper()
	dir := t.TempDir()
	config := fixtureConfig()
	config.Executable = filepath.Join(dir, "docker")
	f := &startFixture{r: newRuntime(t.TempDir(), config), dir: dir, unit: "docker-" + oomID + ".scope"}
	r, c := f.r, &f.container
	c.ID, c.Name = oomID, "/"+r.Name()
	c.State.Status, c.State.OOMKilled, c.State.ExitCode = "exited", true, 137
	c.Config.Labels = map[string]string{profileLabel: r.identity}
	c.HostConfig.NetworkMode, c.HostConfig.IpcMode, c.HostConfig.CgroupnsMode, c.HostConfig.CgroupParent = "none", "private", "private", r.resourceSlice()
	parent := "/user.slice/user-1000.slice/user@1000.service/" + r.resourceSlice()
	f.scopes = &fakeScopes{props: map[string]map[string]any{
		r.resourceSlice(): {"Description": "Cage container " + r.identity, "ActiveState": "active", "ControlGroup": parent},
		f.unit:            {"Slice": r.resourceSlice(), "ActiveState": "active", "ControlGroup": parent + "/" + f.unit},
	}}
	r.scopes = func(context.Context) (containerScopes, error) { f.opened++; return f.scopes, nil }
	script := fmt.Sprintf(`#!/bin/sh
[ "$1" = --config ] && shift 4
echo "$*" >> '%[1]s/calls'
case "$1" in
container) [ "$2" = ls ] && echo %[2]s; [ "$2" = inspect ] && cat '%[1]s/inspect' ;;
start) [ "$(grep -c '^start ' '%[1]s/calls')" -gt %[3]d ] || { echo %[4]q >&2; exit 1; } ;;
esac
exit 0
`, dir, oomID, failures, stderr)
	if err := os.WriteFile(config.Executable, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return f
}

// run starts the container and rejects any destructive engine command.
func (f *startFixture) run(t *testing.T) (string, string, error) {
	t.Helper()
	data, _ := json.Marshal([]engineContainer{f.container})
	if err := os.WriteFile(filepath.Join(f.dir, "inspect"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	err := f.r.startExisting(context.Background(), oomID, &log)
	calls, _ := os.ReadFile(filepath.Join(f.dir, "calls"))
	for _, line := range strings.Split(strings.TrimSpace(string(calls)), "\n") {
		switch strings.Fields(line + " -")[0] {
		case "rm", "kill", "stop", "create", "run", "rename", "update", "restart":
			t.Fatalf("destructive engine call %q in:\n%s", line, calls)
		}
	}
	return string(calls), log.String(), err
}

func starts(calls string) int { return strings.Count(calls, "start "+oomID) }

func TestStartExistingCleanStartIsUnchanged(t *testing.T) {
	f := newStartFixture(t, 0, "")
	calls, log, err := f.run(t)
	if err != nil || calls != "start "+oomID+"\n" || f.opened != 0 || log != "" {
		t.Fatalf("clean start: err=%v opened=%d log=%q calls:\n%s", err, f.opened, log, calls)
	}
}

func TestStartExistingRecoversOOMLeftoverScopeOnce(t *testing.T) {
	f := newStartFixture(t, 1, cgroupNotEmpty)
	calls, log, err := f.run(t)
	if err != nil || starts(calls) != 2 || len(f.scopes.stopped) != 1 || f.scopes.stopped[0] != f.unit || !strings.Contains(log, "same container") {
		t.Fatalf("recovery: err=%v stopped=%v log=%q calls:\n%s", err, f.scopes.stopped, log, calls)
	}
}

func TestStartExistingRecoveryGuardRails(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*startFixture)
	}{
		{"not OOM killed", func(f *startFixture) { f.container.State.OOMKilled, f.container.State.ExitCode = false, 0 }},
		{"still running", func(f *startFixture) {
			f.container.State.Status, f.container.State.Running, f.container.State.Pid = "running", true, 42
		}},
		{"restarting", func(f *startFixture) { f.container.State.Restarting = true }},
		{"dead", func(f *startFixture) { f.container.State.Status, f.container.State.Dead = "dead", true }},
		{"other container", func(f *startFixture) { f.container.ID = strings.Repeat("f", 64) }},
		{"other name", func(f *startFixture) { f.container.Name = "/" + f.r.Name() + "-copy" }},
		{"outside Cage slice", func(f *startFixture) { f.container.HostConfig.CgroupParent = "user.slice" }},
		{"unsafe configuration", func(f *startFixture) { f.container.HostConfig.Privileged = true }},
		{"systemd unavailable", func(f *startFixture) {
			f.r.scopes = func(context.Context) (containerScopes, error) { return nil, errors.New("no bus") }
		}},
		{"slice owned elsewhere", func(f *startFixture) { f.scopes.props[f.r.resourceSlice()]["Description"] = "someone else" }},
		{"slice inactive", func(f *startFixture) { f.scopes.props[f.r.resourceSlice()]["ActiveState"] = "inactive" }},
		{"scope missing", func(f *startFixture) { delete(f.scopes.props, f.unit) }},
		{"scope in other slice", func(f *startFixture) { f.scopes.props[f.unit]["Slice"] = "user.slice" }},
		{"scope cgroup elsewhere", func(f *startFixture) { f.scopes.props[f.unit]["ControlGroup"] = "/system.slice/" + f.unit }},
		{"scope already stopping", func(f *startFixture) { f.scopes.props[f.unit]["ActiveState"] = "deactivating" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newStartFixture(t, 1, cgroupNotEmpty)
			tc.change(f)
			calls, _, err := f.run(t)
			if err == nil || !strings.Contains(err.Error(), "未自动恢复") || !strings.Contains(err.Error(), "systemctl --user status "+f.unit) || !strings.Contains(err.Error(), "cgroup is not empty") {
				t.Fatalf("missing actionable diagnostic: %v", err)
			}
			if starts(calls) != 1 || len(f.scopes.stopped) != 0 {
				t.Fatalf("acted on ambiguous state: stopped=%v calls:\n%s", f.scopes.stopped, calls)
			}
		})
	}
}

func TestStartExistingOtherFailureIsNotRecovered(t *testing.T) {
	f := newStartFixture(t, 1, "Error response from daemon: image not found")
	calls, _, err := f.run(t)
	if err == nil || strings.Contains(err.Error(), "未自动恢复") || f.opened != 0 || calls != "start "+oomID+"\n" {
		t.Fatalf("unrelated start failure: err=%v opened=%d calls:\n%s", err, f.opened, calls)
	}
}

func TestStartExistingPodmanKeepsOriginalError(t *testing.T) {
	f := newStartFixture(t, 1, cgroupNotEmpty)
	f.r.config.Engine = "podman"
	calls, _, err := f.run(t)
	if err == nil || strings.Contains(err.Error(), "systemctl") || f.opened != 0 || starts(calls) != 1 {
		t.Fatalf("unexpected Docker recovery for Podman: err=%v calls=%s", err, calls)
	}
}

func TestStartExistingRecoveryIsBounded(t *testing.T) {
	f := newStartFixture(t, 1, cgroupNotEmpty)
	f.scopes.stopErr = errors.New("job timeout")
	calls, _, err := f.run(t)
	if err == nil || !strings.Contains(err.Error(), "job timeout") || starts(calls) != 1 || len(f.scopes.stopped) != 1 {
		t.Fatalf("failed stop must not retry start: err=%v calls:\n%s", err, calls)
	}
	f = newStartFixture(t, 2, cgroupNotEmpty)
	calls, _, err = f.run(t)
	if err == nil || !strings.Contains(err.Error(), "重试启动仍失败") || starts(calls) != 2 || len(f.scopes.stopped) != 1 {
		t.Fatalf("recovery must stop once and retry once: err=%v stopped=%v calls:\n%s", err, f.scopes.stopped, calls)
	}
}
