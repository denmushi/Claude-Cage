package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/paths"
	"github.com/Lee-xeo/Claude-Cage/internal/state"
	"github.com/Lee-xeo/Claude-Cage/internal/vm"
	"github.com/Lee-xeo/Claude-Cage/internal/vm/vmtest"
	"github.com/Lee-xeo/Claude-Cage/internal/vmname"
)

// guest answers like a VM: the probe by its shares (lost when the test says
// so), the rest by running nothing.
type guest struct {
	fake     *vmtest.Fake
	lost     bool
	payloads []string
	ran      [][]string
}

func (g *guest) shell(name string, o vm.ShellOpts) int {
	if len(o.Args) > 2 && o.Args[0] == "sh" && o.Args[2] == probeScript {
		b, _ := io.ReadAll(o.Stdin)
		g.payloads = append(g.payloads, string(b))
		fmt.Fprintln(o.Stdout, "env-ok")
		if o.Args[7] != "" && !g.lost {
			fmt.Fprintln(o.Stdout, "share-ok")
		}
		v := g.fake.VMs[name]
		if g.lost || v == nil || len(v.Mounts) == 0 && !strings.Contains(name, "scratch") || len(v.Mounts) > 0 && !v.Mounts[0].Writable {
			fmt.Fprintln(o.Stdout, "probe-not-writable")
		} else {
			fmt.Fprintln(o.Stdout, "probe-writable")
		}
		return 0
	}
	g.ran = append(g.ran, append([]string{o.Workdir}, o.Args...))
	return 0
}

type startEnv struct {
	*testEnv
	g          *guest
	home, proj string
}

func newStartEnv(t *testing.T, answers ...string) *startEnv {
	t.Helper()
	// These tests use a fake VM; the host running them need not have KVM.
	savedPrereqs := skipPrereqs
	skipPrereqs = true
	t.Cleanup(func() { skipPrereqs = savedPrereqs })
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	home, _ := filepath.EvalSymlinks(t.TempDir())
	// Host-spelled, as AbsDir spells the callers' folders: mixed
	// separators never compare on Windows.
	home = paths.Host(home)
	t.Setenv("HOME", home)
	// Go reads the home from USERPROFILE on Windows, not HOME.
	t.Setenv("USERPROFILE", home)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	os.Unsetenv("GIT_CONFIG_GLOBAL")
	os.Unsetenv("XDG_CONFIG_HOME")
	// On Windows the temporary folder is under LOCALAPPDATA, which no project may be in.
	t.Setenv("APPDATA", "")
	t.Setenv("LOCALAPPDATA", "")
	t.Setenv("AGENT_VM_UNSAFE_DISABLE_SECURITY_PROMPTS", "")
	t.Setenv("AGENT_VM_SSHFS_CACHE", "")
	t.Setenv("TERM", "")
	os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("[safe]\n\tbareRepository = explicit\n"), 0o644)
	proj := home + "/proj"
	os.MkdirAll(proj, 0o755)
	t.Chdir(proj)
	t.Setenv("PWD", proj)
	fake := vmtest.New()
	g := &guest{fake: fake}
	fake.ShellFunc = g.shell
	te := newTestEnv(t, fake, answers...)
	te.state = state.Dir(home + "/.agent-vm")
	os.MkdirAll(string(te.state), 0o755)
	return &startEnv{testEnv: te, g: g, home: home, proj: proj}
}

func (se *startEnv) base() {
	se.fake.VMs[vmname.Template] = &vm.Instance{Name: vmname.Template, Status: vm.Stopped, CPUs: 1, Memory: 3 << 30, Disk: 10 << 30}
	os.WriteFile(se.state.Path(state.BaseVersion), []byte("1759000000\n"), 0o644)
	os.WriteFile(se.state.Path(state.BaseBuiltBy), []byte("0.3.0\n"), 0o644)
}

func TestCageRefusesSecondActiveEnvironment(t *testing.T) {
	se := newStartEnv(t)
	se.base()
	t.Setenv("CLAUDE_CAGE_CONFIG", "/unused-by-rejected-command")
	se.fake.VMs["other-workspace"] = &vm.Instance{Name: "other-workspace", Status: vm.Running}
	if code := se.run("run", "true"); code != 1 || !strings.Contains(se.out(), "one persistent environment") {
		t.Fatalf("second workspace was not refused: %d %s", code, se.out())
	}
	if len(se.g.ran) != 0 {
		t.Fatal("command entered a guest before the workspace check")
	}
}

func TestCageProjectGitWritesAndStoppedMountMigration(t *testing.T) {
	se := newStartEnv(t)
	se.base()
	if code := se.run("run", "true"); code != 0 {
		t.Fatalf("initial start: %d %s", code, se.out())
	}
	name := vmname.Name(se.proj)
	inst := se.fake.VMs[name]
	if inst == nil || len(inst.Mounts) != 1 || len(inst.Mounts[0].SSHFS.ReadonlyNames) != 0 {
		t.Fatal("initial mount unexpectedly set readonly names")
	}
	// Simulate an older stopped VM whose lima.yaml still carries readonlyNames.
	inst.Mounts[0].SSHFS.ReadonlyNames = []string{".git", ".hg", ".sl", ".jj"}
	inst.Status = vm.Stopped
	configPath := filepath.Join(se.home, "cage-config.json")
	data, err := json.Marshal(cage.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(configPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CAGE_CONFIG", configPath)
	if code := se.run("run", "true"); code != 0 {
		t.Fatalf("Cage migration: %d %s", code, se.out())
	}
	inst = se.fake.VMs[name]
	if len(inst.Mounts) != 1 || !inst.Mounts[0].Writable || vm.Confined(inst) != nil {
		t.Fatal("Cage lost the writable, confined project mount")
	}
	if len(inst.Mounts[0].SSHFS.ReadonlyNames) != 0 {
		t.Fatalf("Cage retained legacy readonly names: %v", inst.Mounts[0].SSHFS.ReadonlyNames)
	}
	if code := se.run("run", "true"); code != 0 {
		t.Fatalf("Cage reuse required confirmation: %d %s", code, se.out())
	}
}

func TestStartNoBase(t *testing.T) {
	se := newStartEnv(t)
	if se.run("run", "true") != 1 || !strings.Contains(se.out(), "Error: Base VM not found. Run 'agent-vm setup' first.") {
		t.Errorf("no base: %s", se.out())
	}
	se.fake.VMs[vmname.Template] = &vm.Instance{Name: vmname.Template, Status: vm.Stopped}
	if se.run("run", "true") != 1 || !strings.Contains(se.out(), "Base VM setup did not complete") {
		t.Errorf("base without its marker: %s", se.out())
	}
}

func TestStartExistingVMWithoutUsableBase(t *testing.T) {
	for _, status := range []vm.Status{vm.Stopped, vm.Running} {
		for _, baseState := range []string{"missing", "unmarked", "broken"} {
			t.Run(string(status)+"/"+baseState, func(t *testing.T) {
				se := newStartEnv(t)
				se.base()
				if code := se.run("run", "true"); code != 0 {
					t.Fatalf("initial start: %d %s", code, se.out())
				}
				name := vmname.Name(se.proj)
				original := se.fake.VMs[name]
				original.Status = status
				switch baseState {
				case "missing":
					delete(se.fake.VMs, vmname.Template)
				case "unmarked":
					if err := os.Remove(se.state.Path(state.BaseVersion)); err != nil {
						t.Fatal(err)
					}
				case "broken":
					se.fake.VMs[vmname.Template].ConfigErr = errors.New("invalid template config")
				}
				if code := se.run("run", "echo", "still-here"); code != 0 {
					t.Fatalf("existing environment should survive unavailable base: %d %s", code, se.out())
				}
				if se.fake.VMs[name] != original || strings.Contains(se.fake.CallLog(), "clone ") || strings.Contains(se.fake.CallLog(), "delete ") {
					t.Fatalf("existing environment was replaced: %s", se.fake.CallLog())
				}
				last := se.g.ran[len(se.g.ran)-1]
				if last[len(last)-1] != "still-here" {
					t.Fatalf("command did not reach the retained environment: %q", last)
				}
			})
		}
	}
}

func TestStartResetWithoutBasePreservesExistingVM(t *testing.T) {
	for _, missingMarker := range []bool{false, true} {
		t.Run(fmt.Sprint("missingMarker=", missingMarker), func(t *testing.T) {
			se := newStartEnv(t)
			se.base()
			if code := se.run("run", "true"); code != 0 {
				t.Fatalf("initial start: %d %s", code, se.out())
			}
			name := vmname.Name(se.proj)
			original := se.fake.VMs[name]
			if missingMarker {
				if err := os.Remove(se.state.Path(state.BaseVersion)); err != nil {
					t.Fatal(err)
				}
			} else {
				delete(se.fake.VMs, vmname.Template)
			}
			if code := se.run("--reset", "run", "true"); code != 1 {
				t.Fatalf("reset should require a usable base: %d %s", code, se.out())
			}
			if se.fake.VMs[name] != original || se.fake.CallLog() != "" {
				t.Fatalf("failed reset changed the original environment: %s", se.fake.CallLog())
			}
		})
	}
}

func TestStartNewVM(t *testing.T) {
	se := newStartEnv(t)
	se.base()
	os.WriteFile(se.state.Path("env"), []byte("TOKEN='x'\r\n"), 0o600)
	name := vmname.Name(se.proj)
	if code := se.run("run", "echo", "hi"); code != 0 {
		t.Fatalf("run: %d %s", code, se.out())
	}
	if !strings.HasPrefix(se.fake.CallLog(), "clone base "+name+"\nedit "+name+"\nedit "+name+"\nstart "+name) {
		t.Errorf("calls:\n%s", se.fake.CallLog())
	}
	v := se.fake.VMs[name]
	if v.Status != vm.Running || v.MountType != vm.ReverseSSHFS || len(v.Mounts) != 1 || !v.Mounts[0].Writable ||
		v.Mounts[0].SSHFS == nil || len(v.Mounts[0].SSHFS.ReadonlyNames) != 0 || v.Mounts[0].SSHFS.Cache == nil || *v.Mounts[0].SSHFS.Cache {
		t.Errorf("VM: %+v %+v", v, v.Mounts)
	}
	if len(se.g.payloads) != 1 || se.g.payloads[0] != "TOKEN='x'\n" {
		t.Errorf("payload: %q", se.g.payloads)
	}
	last := se.g.ran[len(se.g.ran)-1]
	if last[0] != paths.Guest(se.proj) || last[1] != "zsh" || last[len(last)-2] != "echo" || last[len(last)-1] != "hi" {
		t.Errorf("command: %q", last)
	}
	for _, m := range []string{state.VersionOf, state.BuiltByOf} {
		if _, err := os.Stat(se.state.Marker(m, name)); err != nil {
			t.Errorf("marker %s not recorded", m)
		}
	}
	// Again: nothing to change, nothing restarted.
	se.run("run", "true")
	if strings.Contains(se.fake.CallLog(), "edit") || strings.Contains(se.fake.CallLog(), "start") || strings.Contains(se.fake.CallLog(), "stop") {
		t.Errorf("second run changed the VM:\n%s", se.fake.CallLog())
	}
	// --rm: deleted after.
	if se.run("--rm", "run", "true") != 0 || se.fake.VMs[name] != nil || !strings.Contains(se.out(), "VM destroyed.") {
		t.Errorf("--rm: %s", se.out())
	}
}

// A VM left running without Lima's hostagent is stopped by force, then
// started again.
func TestStartOrphaned(t *testing.T) {
	se := newStartEnv(t)
	se.base()
	name := vmname.Name(se.proj)
	if code := se.run("run", "true"); code != 0 {
		t.Fatalf("run: %d %s", code, se.out())
	}
	v := se.fake.VMs[name]
	v.Status, v.Orphaned = vm.Broken, true
	if se.run("run", "true") != 0 || !strings.Contains(se.out(), "left running without Lima's host agent") ||
		!strings.HasPrefix(se.fake.CallLog(), "stop "+name) || !strings.Contains(se.fake.CallLog(), "start "+name) || v.Status != vm.Running {
		t.Errorf("orphaned: %s\n%s", se.out(), se.fake.CallLog())
	}
	// One that does not stop: no start.
	v.Status, v.Orphaned = vm.Broken, true
	se.fake.Sticky[name] = true
	if se.run("run", "true") != 1 || !strings.Contains(se.out(), "could not stop VM") || strings.Contains(se.fake.CallLog(), "start") {
		t.Errorf("orphaned, stop failed: %s\n%s", se.out(), se.fake.CallLog())
	}
}

// The resources asked against the VM's: in bytes, the disk one way (it
// only grows), a VM that cannot be read counts as a change.
func TestResourcesDiffer(t *testing.T) {
	inst := &vm.Instance{CPUs: 2, Memory: 4 << 30, Disk: 20 << 30}
	for _, c := range []struct {
		o    VMOpts
		want bool
	}{
		{VMOpts{}, false},
		{VMOpts{CPUs: 2, Memory: 4, Disk: 20}, false},
		{VMOpts{CPUs: 3}, true},
		{VMOpts{Memory: 5}, true},
		{VMOpts{Disk: 10}, false},
		{VMOpts{Disk: 30}, true},
	} {
		s := &start{opts: c.o}
		if got := s.resourcesDiffer(inst); got != c.want {
			t.Errorf("%+v: %v", c.o, got)
		}
	}
	if !(&start{opts: VMOpts{CPUs: 2}}).resourcesDiffer(nil) {
		t.Error("an unknown VM is no change")
	}
	// Half a GiB more than asked: a change.
	if !(&start{opts: VMOpts{Memory: 4}}).resourcesDiffer(&vm.Instance{Memory: 4<<30 + 1<<29}) {
		t.Error("compared in whole GiB")
	}
}

// A folder left without lima.yaml by an interrupted creation is cleaned up.
func TestStartPartialVM(t *testing.T) {
	se := newStartEnv(t)
	se.base()
	d := filepath.Join(LimaHome(se.state), vmname.Name(se.proj))
	os.MkdirAll(d, 0o755)
	os.WriteFile(filepath.Join(d, "basedisk"), nil, 0o644)
	if se.run("run", "true") != 0 || !strings.Contains(se.out(), "Detected partial VM state at "+d) {
		t.Errorf("partial: %s", se.out())
	}
	if _, err := os.Stat(filepath.Join(d, "basedisk")); err == nil {
		t.Error("left")
	}
}

// --ssh-port: set before the first start, not set again when unchanged, 0
// back to Lima's choice; a port another VM has is refused.
func TestStartSSHPort(t *testing.T) {
	se := newStartEnv(t)
	se.base()
	name := vmname.Name(se.proj)
	se.fake.VMs["other-00000000"] = &vm.Instance{Name: "other-00000000", Status: vm.Stopped, SSHPortConfig: 2222}
	if se.run("--ssh-port", "2222", "run", "true") != 1 || !strings.Contains(se.out(), "SSH port 2222 is already set for VM 'other-00000000'") || se.fake.CallLog() != "" {
		t.Errorf("taken: %s\n%s", se.out(), se.fake.CallLog())
	}
	if se.run("--ssh-port", "2223", "run", "true") != 0 || se.fake.VMs[name].SSHPortConfig != 2223 ||
		strings.Index(se.fake.CallLog(), "start ") < strings.LastIndex(se.fake.CallLog(), "edit ") {
		t.Errorf("new VM: %s\n%s", se.out(), se.fake.CallLog())
	}
	se.fake.VMs[name].Status = vm.Stopped
	if se.run("--ssh-port", "2223", "run", "true") != 0 || strings.Contains(se.fake.CallLog(), "edit") {
		t.Errorf("unchanged: %s\n%s", se.out(), se.fake.CallLog())
	}
	se.fake.VMs[name].Status = vm.Stopped
	if se.run("--ssh-port", "0", "run", "true") != 0 || se.fake.VMs[name].SSHPortConfig != 0 {
		t.Errorf("0: %s\n%s", se.out(), se.fake.CallLog())
	}
}

// A start that fails stops the VM: the hostagent would outlive the command.
// An interrupted one is left to finish in the background.
func TestStartFailedStops(t *testing.T) {
	se := newStartEnv(t)
	se.base()
	name := vmname.Name(se.proj)
	se.fake.FailOn = map[string]error{"start": errors.New("boom")}
	if se.run("run", "true") != 1 || !strings.HasSuffix(se.fake.CallLog(), "start "+name+"\nstop "+name) {
		t.Errorf("start fails: %s\n%s", se.out(), se.fake.CallLog())
	}
	e, err := newApp(IO{Stdin: strings.NewReader(""), Stdout: io.Discard, Stderr: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	n := len(se.fake.Calls)
	if err := e.startVM(ctx, se.fake, name, io.Discard); err == nil || strings.Contains(strings.Join(se.fake.Calls[n:], "\n"), "stop") {
		t.Errorf("interrupted: %v\n%s", err, se.fake.CallLog())
	}
}

// A new VM that cannot be configured is deleted, never started, nothing
// recorded; --reset that cannot delete changes nothing.
func TestStartFailures(t *testing.T) {
	se := newStartEnv(t)
	se.base()
	name := vmname.Name(se.proj)
	for _, op := range []string{"clone", "edit"} {
		se.fake.FailOn = map[string]error{op: errors.New("no")}
		if se.run("run", "true") != 1 || strings.Contains(se.fake.CallLog(), "start") || se.fake.VMs[name] != nil {
			t.Errorf("%s fails: %s\n%s", op, se.out(), se.fake.CallLog())
		}
		if _, err := os.Stat(se.state.Marker(state.VersionOf, name)); err == nil {
			t.Errorf("%s fails: recorded", op)
		}
	}
	se.fake.FailOn = nil
	if se.run("run", "true") != 0 {
		t.Fatalf("run: %s", se.out())
	}
	se.fake.FailOn = map[string]error{"delete": errors.New("no")}
	se.fake.Sticky[name] = true
	if se.run("--reset", "run", "true") != 1 || strings.Contains(se.fake.CallLog(), "clone") {
		t.Errorf("--reset, delete fails: %s\n%s", se.out(), se.fake.CallLog())
	}
	se.fake.FailOn, se.fake.Sticky = nil, map[string]bool{}
	if se.run("--reset", "run", "true") != 0 || !strings.Contains(se.out(), "Resetting VM") || !strings.Contains(se.fake.CallLog(), "delete "+name+"\nclone ") {
		t.Errorf("--reset: %s\n%s", se.out(), se.fake.CallLog())
	}
}

// A VM from a 0.1.0 base (no record of what built it): told how to replace
// it, not started; --reset does.
func TestStartFrom01(t *testing.T) {
	se := newStartEnv(t)
	se.base()
	name := vmname.Name(se.proj)
	se.fake.VMs[name] = &vm.Instance{Name: name, Status: vm.Stopped}
	if se.run("run", "true") != 1 || !strings.Contains(se.out(), "comes from a base built by agent-vm 0.1.0") || se.fake.CallLog() != "" {
		t.Errorf("0.1.0: %s\n%s", se.out(), se.fake.CallLog())
	}
	if se.run("--reset", "run", "true") != 0 {
		t.Errorf("--reset: %s", se.out())
	}
}

func TestStartRefusesHome(t *testing.T) {
	se := newStartEnv(t)
	se.base()
	// Go reads the home from USERPROFILE on Windows, not HOME.
	t.Setenv("USERPROFILE", se.home)
	t.Chdir(se.home)
	t.Setenv("PWD", se.home)
	if se.run("shell") != 1 || !strings.Contains(se.out(), "refusing to share "+se.home+" with a VM: it is, or contains, your home directory") {
		t.Errorf("home: %s", se.out())
	}
	if strings.Contains(se.fake.CallLog(), "clone") {
		t.Error("cloned anyway")
	}
	// The user's own Lima home: its _config/user key logs into their VMs.
	key := filepath.Join(se.home, ".lima", "_config")
	os.MkdirAll(key, 0o755)
	t.Chdir(key)
	t.Setenv("PWD", key)
	if se.run("shell") != 1 || !strings.Contains(se.out(), "is inside Lima's state") {
		t.Errorf("~/.lima: %s", se.out())
	}
}

// agent-vm's own folder: refused, shared under
// --unsafe-disable-security-prompts. The home directory stays refused.
func TestStartSelfDir(t *testing.T) {
	se := newStartEnv(t)
	se.base()
	exe, err := os.Executable()
	if err != nil {
		t.Skip(err)
	}
	exe, _ = filepath.EvalSymlinks(exe)
	self := paths.Host(filepath.Dir(exe))
	t.Chdir(self)
	t.Setenv("PWD", self)
	if se.run("run", "true") != 1 || !strings.Contains(se.out(), "it is, or contains, agent-vm itself") {
		t.Errorf("self: %s", se.out())
	}
	if strings.Contains(se.fake.CallLog(), "clone") {
		t.Error("cloned anyway")
	}
	if se.run("--unsafe-disable-security-prompts", "run", "true") != 0 ||
		!strings.Contains(se.out(), "Warning: sharing "+self+" with the VM: it is, or contains, agent-vm itself") ||
		!strings.Contains(se.out(), "Continuing: --unsafe-disable-security-prompts.") {
		t.Errorf("self, prompts off: %s", se.out())
	}
	t.Setenv("USERPROFILE", se.home)
	t.Chdir(se.home)
	t.Setenv("PWD", se.home)
	if se.run("--unsafe-disable-security-prompts", "shell") != 1 || !strings.Contains(se.out(), "your home directory") {
		t.Errorf("home, prompts off: %s", se.out())
	}
}

func TestStartReadonly(t *testing.T) {
	se := newStartEnv(t)
	se.base()
	if se.run("--readonly", "run", "true") != 0 || !strings.Contains(se.out(), "Read-only: the project and every other share (enforced on the host).") {
		t.Fatalf("--readonly: %s", se.out())
	}
	name := vmname.Name(se.proj)
	if v := se.fake.VMs[name]; v.Mounts[0].Writable {
		t.Error("writable under --readonly")
	}
	// An rw volume too: read-only, said so. Host-spelled: entries spell
	// their sources so.
	vol := paths.Host(filepath.Join(t.TempDir(), "vol"))
	os.MkdirAll(vol, 0o755)
	os.WriteFile(se.state.Path("volumes"), []byte(vol+":/mnt/vol:rw\n"), 0o644)
	se.fake.VMs[name].Status = vm.Stopped
	if se.run("--readonly", "run", "true") != 0 || !strings.Contains(se.out(), "Note: --readonly: '"+vol+"' (rw in ~/.agent-vm/volumes) is mounted read-only too.") {
		t.Fatalf("--readonly with an rw volume: %s", se.out())
	}
	for _, m := range se.fake.VMs[name].Mounts {
		if m.Writable {
			t.Errorf("writable under --readonly: %+v", m)
		}
	}
	os.Remove(se.state.Path("volumes"))
	se.fake.VMs[name].Status = vm.Stopped
	se.run("--readonly", "run", "true")
	// Back to writable: the running read-only VM is asked before a restart;
	// no terminal, refused.
	if se.run("run", "true") != 1 || !strings.Contains(se.out(), "not restarted") {
		t.Errorf("writable again, no terminal: %s", se.out())
	}
	se2 := &startEnv{testEnv: newTestEnv(t, se.fake, "y\n"), g: se.g, home: se.home, proj: se.proj}
	se2.state = se.state
	if se2.run("run", "true") != 0 || !se.fake.VMs[name].Mounts[0].Writable {
		t.Errorf("writable again, yes: %s\n%s", se2.out(), se.fake.CallLog())
	}
}

// beforeBoot holds every check that applies: --readonly refuses a share left
// writable.
func TestBeforeBootAll(t *testing.T) {
	se := newStartEnv(t)
	se.base()
	if se.run("run", "true") != 0 {
		t.Fatal(se.out())
	}
	name := vmname.Name(se.proj)
	se.fake.VMs[name].Status = vm.Stopped
	s := &start{app: se.app, ctx: context.Background(), name: name, opts: VMOpts{ReadOnly: true}}
	if s.beforeBoot() == nil || !strings.Contains(se.stderr.String(), "a writable share of "+se.proj) {
		t.Errorf("--readonly, writable: %s", se.out())
	}
	s.opts.ReadOnly = false
	if s.beforeBoot() != nil {
		t.Errorf("writable asked: %s", se.out())
	}
}

// The verdicts on a VM's shares: confined first, then read-only mode.
func TestShareVerdicts(t *testing.T) {
	b := func() *vm.SSHFS { return &vm.SSHFS{SFTPDriver: "builtin"} }
	inst := func(mt string, ms ...vm.Mount) *vm.Instance { return &vm.Instance{MountType: mt, Mounts: ms} }
	rs := vm.ReverseSSHFS
	for _, c := range []struct {
		inst  *vm.Instance
		notRO string
	}{
		{inst(rs, vm.Mount{Location: "/p", SSHFS: b()}), ""},
		{inst(rs, vm.Mount{Location: "/p", Writable: true, SSHFS: b()}), "a writable share of /p"},
		{inst(rs, vm.Mount{Location: "/p", SSHFS: &vm.SSHFS{}}), "not served by the builtin SFTP server"},
		{inst("9p", vm.Mount{Location: "/p", SSHFS: b()}), "the mount type"},
	} {
		if got := notReadOnly(c.inst); c.notRO == "" && got != "" || !strings.Contains(got, c.notRO) {
			t.Errorf("notReadOnly %+v: %q", c.inst.Mounts, got)
		}
	}
}

// Lima's own config: its override files refuse everything; a VM config it
// cannot read is said, nothing touched.
func TestStartLimaConfig(t *testing.T) {
	se := newStartEnv(t)
	se.base()
	name := vmname.Name(se.proj)
	if se.run("run", "true") != 0 {
		t.Fatalf("first run: %s", se.out())
	}
	cfg := paths.Host(filepath.Join(se.home, ".agent-vm", "lima", "_config"))
	os.MkdirAll(cfg, 0o755)
	os.WriteFile(cfg+"/default.yaml", []byte("cpus: 8\n"), 0o644)
	se.fake.Calls = nil
	if se.run("run", "true") != 1 || !strings.Contains(se.out(), cfg+"/default.yaml adds to every VM's config") || se.fake.CallLog() != "" {
		t.Errorf("default.yaml: %s\n%s", se.out(), se.fake.CallLog())
	}
	os.Remove(cfg + "/default.yaml")
	se.fake.VMs[name].Status, se.fake.VMs[name].ConfigErr = vm.Broken, errors.New("field `mounts[1].sshfs.sftpDriver` must be `builtin`")
	if se.run("run", "true") != 1 || !strings.Contains(se.out(), "Lima cannot read the config of VM '"+name+"':\n  field `mounts[1]") {
		t.Errorf("unreadable: %s", se.out())
	}
	if strings.Contains(se.fake.CallLog(), "start") || strings.Contains(se.fake.CallLog(), "edit") {
		t.Errorf("touched:\n%s", se.fake.CallLog())
	}
}

// sshfs's cache: on with AGENT_VM_SSHFS_CACHE=1, off again without; a
// running VM differing only by it is left alone.
func TestStartSSHFSCache(t *testing.T) {
	se := newStartEnv(t)
	se.base()
	name := vmname.Name(se.proj)
	if se.run("run", "true") != 0 {
		t.Fatalf("first run: %s", se.out())
	}
	cache := func() bool { c := se.fake.VMs[name].Mounts[0].SSHFS.Cache; return c == nil || *c }
	t.Setenv("AGENT_VM_SSHFS_CACHE", "1")
	se.fake.VMs[name].Status = vm.Stopped
	if se.run("run", "true") != 0 || !cache() {
		t.Errorf("cache on: %s", se.out())
	}
	t.Setenv("AGENT_VM_SSHFS_CACHE", "")
	if se.run("run", "true") != 0 || strings.Contains(se.fake.CallLog(), "stop") || strings.Contains(se.out(), "Warning") {
		t.Errorf("running, cache differs: %s\n%s", se.out(), se.fake.CallLog())
	}
	se.fake.VMs[name].Status = vm.Stopped
	if se.run("run", "true") != 0 || cache() {
		t.Errorf("cache off: %s", se.out())
	}
}

func TestStartPreservesHostGitConfig(t *testing.T) {
	for _, config := range []string{"", "[safe]\n bareRepository = all\n", "[safe]\n bareRepository = explicit\n"} {
		t.Run(config, func(t *testing.T) {
			se := newStartEnv(t)
			se.base()
			path := filepath.Join(se.home, ".gitconfig")
			if err := os.WriteFile(path, []byte(config), 0600); err != nil {
				t.Fatal(err)
			}
			if code := se.run("run", "true"); code != 0 {
				t.Fatalf("start: %d %s", code, se.out())
			}
			saved, err := os.ReadFile(path)
			if err != nil || string(saved) != config {
				t.Fatalf("host Git config changed: %q, %v", saved, err)
			}
		})
	}
}

func TestStartLeavesRunningVMWhenShareIsLost(t *testing.T) {
	for _, tc := range []struct {
		name    string
		answers []string
	}{
		{name: "no terminal"},
		{name: "declined", answers: []string{"n\n"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			se := newStartEnv(t)
			se.base()
			if code := se.run("run", "true"); code != 0 {
				t.Fatalf("initial start: %d %s", code, se.out())
			}
			se.g.lost = true
			se.g.ran = nil
			name := vmname.Name(se.proj)
			ask := se
			if tc.answers != nil {
				ask = &startEnv{testEnv: newTestEnv(t, se.fake, tc.answers...), g: se.g, home: se.home, proj: se.proj}
				ask.state = se.state
			}
			code := ask.run("run", "true")
			if code == 0 || se.fake.VMs[name].Status != vm.Running || len(se.g.ran) != 0 {
				t.Fatalf("lost share ran or stopped the VM: %d %s\n%s", code, ask.out(), se.fake.CallLog())
			}
			for _, op := range []string{"stop ", "edit ", "start ", "delete "} {
				if strings.Contains("\n"+se.fake.CallLog(), "\n"+op) {
					t.Fatalf("lost share changed the running VM: %s\n%s", ask.out(), se.fake.CallLog())
				}
			}
			if !strings.Contains(ask.out(), "the project share is not mounted") || !strings.Contains(ask.out(), "still running") || !strings.Contains(ask.out(), "--repair") {
				t.Fatalf("missing mount error: %s", ask.out())
			}
			if strings.Contains(ask.out(), "repairing...") {
				t.Fatalf("refused repair still said it was repairing: %s", ask.out())
			}
		})
	}
}

func TestEnvironmentStartRepairsLostShare(t *testing.T) {
	se := newStartEnv(t)
	se.base()
	if code := se.run("run", "true"); code != 0 {
		t.Fatalf("initial start: %d %s", code, se.out())
	}
	se.g.lost = true
	se.g.ran = nil
	args, err := StartArgs(nil)
	if err != nil || !slices.Equal(args, []string{"--repair", "run", "true"}) {
		t.Fatalf("vm-start args: %q %v", args, err)
	}
	name := vmname.Name(se.proj)
	code := se.run(args...)
	if code != 1 || !strings.Contains(se.out(), "did not mount") {
		t.Fatalf("environment start did not try to remount: %d %s", code, se.out())
	}
	if strings.Count(se.fake.CallLog(), "\nstop "+name+"\n") != 1 || se.fake.VMs[name].Status != vm.Running {
		t.Fatalf("expected one restart: %s\n%s", se.out(), se.fake.CallLog())
	}
}

func TestCageRunNamesUnmountedShareWithoutRestarting(t *testing.T) {
	se := newStartEnv(t)
	se.base()
	if code := se.run("run", "true"); code != 0 {
		t.Fatalf("initial start: %d %s", code, se.out())
	}
	configPath := filepath.Join(se.home, "cage-config.json")
	data, err := json.Marshal(cage.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(configPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CAGE_CONFIG", configPath)
	se.g.lost = true
	se.g.ran = nil
	name := vmname.Name(se.proj)
	code := se.run("run", "true")
	if code == 0 || se.fake.VMs[name].Status != vm.Running || len(se.g.ran) != 0 {
		t.Fatalf("cage run restarted or continued: %d %s\n%s", code, se.out(), se.fake.CallLog())
	}
	if strings.Contains("\n"+se.fake.CallLog(), "\nstop ") {
		t.Fatalf("cage run stopped the VM: %s", se.fake.CallLog())
	}
	for _, part := range []string{"基础共享已脱挂", "仍在运行", "不会自动重启", "cage run --repair", "share.unmounted"} {
		if !strings.Contains(se.out(), part) {
			t.Fatalf("missing %q: %s", part, se.out())
		}
	}
	if strings.Contains(se.out(), "Pass --repair") {
		t.Fatalf("cage mode used the English hint: %s", se.out())
	}
}

func TestStartRepairsLostShareWhenAsked(t *testing.T) {
	for _, tc := range []struct {
		name    string
		answers []string
		args    []string
	}{
		{name: "confirmed", answers: []string{"y\n"}, args: []string{"run", "true"}},
		{name: "repair flag", args: []string{"--repair", "run", "true"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			se := newStartEnv(t)
			se.base()
			if code := se.run("run", "true"); code != 0 {
				t.Fatalf("initial start: %d %s", code, se.out())
			}
			se.g.lost = true
			se.g.ran = nil
			name := vmname.Name(se.proj)
			ask := se
			if tc.answers != nil {
				ask = &startEnv{testEnv: newTestEnv(t, se.fake, tc.answers...), g: se.g, home: se.home, proj: se.proj}
				ask.state = se.state
			}
			code := ask.run(tc.args...)
			if code != 1 || !strings.Contains(ask.out(), "the project share is not mounted") || !strings.Contains(ask.out(), "did not mount") {
				t.Fatalf("lost, stays lost: %d %s", code, ask.out())
			}
			if strings.Count(se.fake.CallLog(), "\nstop "+name+"\n") != 1 || se.fake.VMs[name].Status != vm.Running {
				t.Fatalf("expected one restart: %s\n%s", ask.out(), se.fake.CallLog())
			}
		})
	}
}

func TestStartRepairsLostShareOnVMItJustStarted(t *testing.T) {
	se := newStartEnv(t)
	se.base()
	if code := se.run("run", "true"); code != 0 {
		t.Fatalf("initial start: %d %s", code, se.out())
	}
	name := vmname.Name(se.proj)
	se.fake.VMs[name].Status = vm.Stopped
	se.g.lost = true
	code := se.run("run", "true")
	if code != 1 || !strings.Contains(se.out(), "repairing...") || !strings.Contains(se.out(), "did not mount") {
		t.Fatalf("a VM this command started should still be repaired: %d %s", code, se.out())
	}
	if !strings.Contains(se.fake.CallLog(), "\nstop "+name+"\n") {
		t.Fatalf("not restarted: %s", se.fake.CallLog())
	}
}

func TestStartRepairFlagRemountsAndRuns(t *testing.T) {
	se := newStartEnv(t)
	se.base()
	if code := se.run("run", "true"); code != 0 {
		t.Fatalf("initial start: %d %s", code, se.out())
	}
	se.g.lost = true
	se.g.ran = nil
	name := vmname.Name(se.proj)
	se.fake.ShellFunc = func(instance string, o vm.ShellOpts) int {
		if len(o.Args) > 2 && o.Args[2] == probeScript && strings.Contains(se.fake.CallLog(), "\nstart "+name+"\n") {
			se.g.lost = false
		}
		return se.g.shell(instance, o)
	}
	if code := se.run("--repair", "run", "true"); code != 0 || len(se.g.ran) == 0 {
		t.Fatalf("command did not run after repair: %d %s", code, se.out())
	}
	if strings.Count(se.fake.CallLog(), "\nstop "+name+"\n") != 1 || se.fake.VMs[name].Status != vm.Running {
		t.Fatalf("expected one restart: %s", se.fake.CallLog())
	}
}

// --readonly on a stopped writable VM: its shares read-only before its one
// start; back to writable the same way, said so.
func TestStartReadonlyStopped(t *testing.T) {
	se := newStartEnv(t)
	se.base()
	name := vmname.Name(se.proj)
	se.run("run", "true")
	se.fake.VMs[name].Status = vm.Stopped
	if se.run("--readonly", "run", "true") != 0 || !strings.HasPrefix(se.fake.CallLog(), "edit "+name+"\nstart "+name) ||
		strings.Count(se.fake.CallLog(), "start ") != 1 || strings.Contains(se.fake.CallLog(), "stop") || !strings.Contains(se.out(), "Making every share of VM") {
		t.Errorf("--readonly: %s\n%s", se.out(), se.fake.CallLog())
	}
	se.fake.VMs[name].Status = vm.Stopped
	if se.run("run", "true") != 0 || !strings.HasPrefix(se.fake.CallLog(), "edit "+name+"\nstart "+name) ||
		!strings.Contains(se.out(), "was left read-only by --readonly; making it writable again") || !se.fake.VMs[name].Mounts[0].Writable {
		t.Errorf("writable again: %s\n%s", se.out(), se.fake.CallLog())
	}
}

func TestStartScratch(t *testing.T) {
	se := newStartEnv(t)
	se.base()
	os.WriteFile(filepath.Join(se.proj, ".agent-vm.env"), []byte("P=1\n"), 0o600)
	os.WriteFile(se.state.Path("env"), []byte("S=1\n"), 0o600)
	if code := se.run("--scratch", "run", "true"); code != 0 {
		t.Fatalf("scratch: %d %s", code, se.out())
	}
	for name := range se.fake.VMs {
		if name != vmname.Template {
			t.Errorf("left: %s", name)
		}
	}
	if !strings.Contains(se.fake.CallLog(), "-scratch-") || !strings.Contains(se.out(), "Deleting scratch VM") {
		t.Errorf("scratch: %s\n%s", se.out(), se.fake.CallLog())
	}
	if len(se.g.payloads) != 1 || se.g.payloads[0] != "S=1\n" {
		t.Errorf("only the shared env goes in: %q", se.g.payloads)
	}
	if se.run("--scratch", "--readonly", "run", "true") != 1 || !strings.Contains(se.out(), "--reset and --readonly do not go with it") {
		t.Errorf("scratch readonly: %s", se.out())
	}
	// A leftover of a run that is gone is deleted; one in use is not.
	gone := "proj-scratch-0000aaaa"
	used := "proj-scratch-0000bbbb"
	for _, n := range []string{gone, used} {
		se.fake.VMs[n] = &vm.Instance{Name: n, Status: vm.Running}
	}
	os.WriteFile(se.state.Marker(state.ScratchOf, gone), []byte("999999999\n"), 0o644)
	os.WriteFile(se.state.Marker(state.ScratchOf, used), []byte(fmt.Sprintln(os.Getpid())), 0o644)
	se.run("--scratch", "run", "true")
	if se.fake.VMs[gone] != nil || se.fake.VMs[used] == nil {
		t.Errorf("leftovers: %s", se.out())
	}
}

// On a terminal: a no opens a shell in the VM, then asks again.
func TestStartScratchAsk(t *testing.T) {
	se := newStartEnv(t, "n", "y")
	se.base()
	if code := se.run("--scratch", "run", "true"); code != 0 {
		t.Fatalf("scratch: %d %s", code, se.out())
	}
	log := se.fake.CallLog()
	// The scratch VM's own name, which socket room may cut short: read
	// it, rather than the folder's.
	name := ""
	if i := strings.Index(se.out(), "Deleting scratch VM '"); i >= 0 {
		rest := se.out()[i+len("Deleting scratch VM '"):]
		if j := strings.IndexByte(rest, '\''); j >= 0 {
			name = rest[:j]
		}
	}
	shell, del := strings.LastIndex(log, " zsh -l\n"), strings.Index(log, "delete "+name)
	if strings.Count(se.out(), "Delete scratch VM '") != 2 || !strings.Contains(se.out(), "Type 'exit' to be asked again.") ||
		name == "" || shell < 0 || del < shell {
		t.Errorf("asked: %s\n%s", se.out(), log)
	}
	if len(se.fake.VMs) != 1 {
		t.Errorf("left: %v", se.fake.VMs)
	}
}

// A network file the hostagent would stop on stops the start here, named;
// setup too; doctor says it.
func TestStartPolicyFiles(t *testing.T) {
	se := newStartEnv(t)
	se.base()
	os.WriteFile(se.state.Path("network"), []byte("allow 10.0.0.0/8\nallow nowhere\n"), 0o644)
	if se.run("run", "true") != 1 || !strings.Contains(se.out(), "network, line 2") || strings.Contains(se.fake.CallLog(), "start ") {
		t.Errorf("bad network file: %s\n%s", se.out(), se.fake.CallLog())
	}
	if se.setupBase([]string{"setup", "--preinstall=none"}) != 1 || !strings.Contains(se.out(), "network, line 2") || se.fake.CallLog() != "" {
		t.Errorf("setup: %s\n%s", se.out(), se.fake.CallLog())
	}
	se.run("doctor")
	if !strings.Contains(se.stdout.String(), "  FAIL  "+se.state.Path("network")+", line 2") {
		t.Errorf("doctor: %s", se.stdout.String())
	}
	os.WriteFile(se.state.Path("network"), []byte("allow localhost:11434\n"), 0o644)
	if se.run("run", "true") != 0 {
		t.Errorf("good network file: %s", se.out())
	}
	t.Setenv("AGENT_VM_UNSAFE_OPEN_NETWORK", "1")
	se.run("doctor")
	if !strings.Contains(se.stdout.String(), "  warn  network isolation off") {
		t.Errorf("doctor, open: %s", se.stdout.String())
	}
}

func TestIsDirNoYAML(t *testing.T) {
	root := t.TempDir()
	partial := filepath.Join(root, "partial")
	healthy := filepath.Join(root, "healthy")
	for _, d := range []string{partial, healthy} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(healthy, "lima.yaml"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if !isDirNoYAML(partial) {
		t.Error("directory without lima.yaml must count as partial")
	}
	if isDirNoYAML(healthy) {
		t.Error("directory with lima.yaml must not count as partial")
	}
	if isDirNoYAML(filepath.Join(root, "missing")) {
		t.Error("missing directory must not count as partial")
	}
}

// A stat error that is not "does not exist" proves nothing about the
// persistent disk in the folder, so it must never lead to its removal.
func TestIsDirNoYAMLOtherStatError(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("permission bits do not block stat on Windows")
	}
	root := t.TempDir()
	d := filepath.Join(root, "vm")
	if err := os.Mkdir(d, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, "lima.yaml"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(d, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(d, 0o755) })
	if _, err := os.Stat(filepath.Join(d, "lima.yaml")); err == nil {
		t.Skip("running with privileges that ignore directory permissions")
	}
	if isDirNoYAML(d) {
		t.Error("an unreadable directory must not count as partial")
	}
}

// VM selection and the guest command directory are independent of the real
// host cwd observed by a terminal multiplexer during the command.
func TestRunUsesVMDirectoryWithoutMovingCaller(t *testing.T) {
	se := newStartEnv(t)
	se.base()
	caller := filepath.Join(se.home, "caller")
	if err := os.Mkdir(caller, 0700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(caller)
	se.vmDir = se.proj
	name := se.instanceName(se.proj)
	se.fake.VMs[name] = &vm.Instance{Name: name, Status: vm.Running, MountType: "reverse-sshfs", Mounts: []vm.Mount{{Location: se.proj, MountPoint: paths.Guest(se.proj), Writable: true}}}
	if err := se.state.Write(state.BuiltByOf+name, []byte("fixture")); err != nil {
		t.Fatal(err)
	}
	const guestDir = "/workspace/subdir"
	ran := false
	se.fake.ShellFunc = func(name string, o vm.ShellOpts) int {
		if len(o.Args) > 0 && o.Args[len(o.Args)-1] == "pwd" {
			ran = true
			cwd, err := os.Getwd()
			if err != nil || !paths.Equal(paths.Host(cwd), paths.Host(caller)) {
				t.Errorf("host cwd = %q, %v; want %q", cwd, err, caller)
			}
			if name != se.instanceName(se.proj) || o.Workdir != guestDir {
				t.Errorf("VM = %q, guest cwd = %q; want %q, %q", name, o.Workdir, se.instanceName(se.proj), guestDir)
			}
		}
		return se.g.shell(name, o)
	}
	if code := se.run("run", "--workdir", guestDir, "pwd"); code != 0 || !ran {
		t.Fatalf("run: %d, reached guest: %t, %s", code, ran, se.out())
	}
}
