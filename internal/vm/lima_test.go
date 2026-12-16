package vm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lima-vm/lima/v2/pkg/driverutil"
	"github.com/lima-vm/lima/v2/pkg/guestagent/api"
	"github.com/lima-vm/lima/v2/pkg/hostagent/events"
	"github.com/lima-vm/lima/v2/pkg/limatype"
	"github.com/lima-vm/lima/v2/pkg/limatype/filenames"
	"github.com/lima-vm/lima/v2/pkg/limayaml"
	"github.com/lima-vm/lima/v2/pkg/portfwd"
	"github.com/lima-vm/lima/v2/pkg/registry"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/durable"
	"github.com/Lee-xeo/Claude-Cage/internal/host"
	"github.com/Lee-xeo/Claude-Cage/internal/limaembed"
	"github.com/Lee-xeo/Claude-Cage/internal/paths"
)

func newTestLima(t *testing.T) *Lima {
	t.Helper()
	// Testing's name-based TempDir can exceed Lima's socket budget.
	base := ""
	if runtime.GOOS == "darwin" {
		base = "/tmp"
	}
	home, err := os.MkdirTemp(base, "lima-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := host.RemoveAllWritable(home); err != nil {
			t.Error(err)
		}
	})
	t.Setenv("LIMA_HOME", home)
	t.Setenv("CAGE_LOGICAL_LIMA_HOME", "")
	t.Setenv("LIMA_TEMPLATES_PATH", "")
	l, err := NewLima(home, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.prepare(); errors.Is(err, limaembed.ErrNoAssets) {
		t.Skip("built without the guest agent: make assets")
	} else if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestLimaCreateRejectsSocketPathTooLong(t *testing.T) {
	home := filepath.Join(t.TempDir(), strings.Repeat("private-path-", 9))
	t.Setenv("LIMA_HOME", home)
	t.Setenv("CAGE_LOGICAL_LIMA_HOME", "")
	lima, err := NewLima(home, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// Path validation must run before trying to load this nonexistent template.
	err = lima.Create(context.Background(), "base-building", "missing.yaml", Settings{}, io.Discard)
	if !errors.Is(err, ErrNameTooLong) || !errors.Is(err, cage.ErrLimaSocketPathTooLong) ||
		strings.Contains(err.Error(), home) || !strings.Contains(err.Error(), "最多") {
		t.Fatalf("Create should return a path-free length error: %v", err)
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Fatalf("Create touched Lima home: %v", err)
	}
	err = lima.Create(context.Background(), strings.Repeat("x", 77), "missing.yaml", Settings{}, io.Discard)
	if !errors.Is(err, ErrNameTooLong) || errors.Is(err, cage.ErrLimaSocketPathTooLong) {
		t.Fatalf("Create should distinguish Lima's instance-name limit: %v", err)
	}
}

func TestCageDebianMirrors(t *testing.T) {
	l := newTestLima(t)
	config := filepath.Join(t.TempDir(), "config.json")
	data, err := json.Marshal(cage.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, data, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(cage.ConfigEnv, config)
	none := []Mount{}
	ctx := context.Background()
	if err := l.Create(ctx, "base", "template:debian-13", Settings{Mounts: &none}, io.Discard); err != nil {
		t.Fatal(err)
	}
	instance, err := l.inspect(ctx, "base")
	if err != nil {
		t.Fatal(err)
	}
	if *instance.Config.User.Name != "cage" || *instance.Config.User.Home != "/home/cage" {
		t.Fatal("recreating a base for a legacy environment changed its Linux account")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(config), "guest-profile.json")); !os.IsNotExist(err) {
		t.Fatalf("base creation must not assign a new profile to a legacy environment: %v", err)
	}
	earlyAPT := false
	for _, step := range instance.Config.Provision {
		if step.Mode == limatype.ProvisionModeDependency && step.Script != nil && *step.Script == cage.DebianPrepareScript {
			earlyAPT = true
		}
	}
	if !earlyAPT {
		t.Fatal("cloud-init could fetch packages before Debian mirrors are set")
	}
	for _, arch := range []limatype.Arch{"x86_64", "aarch64"} {
		var images []limatype.Image
		for _, image := range instance.Config.Images {
			if image.Arch == arch {
				images = append(images, image)
			}
		}
		if len(images) != 3 {
			t.Fatalf("%s: expected two mirrors and one upstream, got %+v", arch, images)
		}
		for i, base := range []string{"https://cloud.debian.org/images/cloud/", "https://mirrors.nju.edu.cn/debian-cdimage/cloud/", "https://mirrors.ustc.edu.cn/debian-cdimage/cloud/"} {
			if !strings.HasPrefix(images[i].Location, base) || images[i].Digest != images[2].Digest || images[i].Digest.Validate() != nil {
				t.Fatalf("unexpected image or missing pin: %+v", images[i])
			}
		}
	}
}

// What agent-vm does to a VM without booting it: create, edit its shares,
// clone, delete.
func TestLimaLifecycle(t *testing.T) {
	ctx := context.Background()
	l := newTestLima(t)
	none := []Mount{}
	err := l.Create(ctx, "base", "template:debian-13", Settings{CPUs: 1, MemoryGiB: 2, DiskGiB: 10, Mounts: &none, NoContainerd: true}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	base, err := l.Get(ctx, "base")
	if err != nil {
		t.Fatal(err)
	}
	if base.Status != Stopped || base.CPUs != 1 || base.Memory != 2<<30 || base.Disk != 10<<30 || len(base.Mounts) != 0 {
		t.Fatalf("created: %+v", base)
	}
	// Lima's containerd stays out: Docker brings its own when chosen.
	if y, _ := os.ReadFile(filepath.Join(os.Getenv("LIMA_HOME"), "base", "lima.yaml")); !strings.Contains(string(y), "containerd:\n  user: false\n  system: false") {
		t.Errorf("containerd in lima.yaml:\n%s", y)
	}

	if err := l.Clone(ctx, "base", "p-12345678"); err != nil {
		t.Fatal(err)
	}
	// A name whose sockets would not fit here, or longer than Lima's 76
	// characters: said so, nothing made.
	long := "agent-vm-" + strings.Repeat("x", 50) + "-12345678"
	if err := l.Clone(ctx, "base", long); !errors.Is(err, ErrNameTooLong) {
		t.Errorf("long name: %v", err)
	}
	if _, err := l.Get(ctx, long); !errors.Is(err, ErrNotFound) {
		t.Errorf("a long name was made: %v", err)
	}
	if err := l.Clone(ctx, "base", long+strings.Repeat("y", 20)); !errors.Is(err, ErrNameTooLong) {
		t.Errorf("name over 76: %v", err)
	}
	// MaxName is exactly what fits here.
	if m := MaxName(os.Getenv("LIMA_HOME")); m < 76 {
		fits := strings.Repeat("n", m-9) + "-12345678"
		if err := l.Clone(ctx, "base", fits); err != nil {
			t.Errorf("a name of MaxName (%d): %v", m, err)
		}
		l.Delete(ctx, fits)
		if err := l.Clone(ctx, "base", "n"+fits); !errors.Is(err, ErrNameTooLong) {
			t.Errorf("a name of MaxName+1: %v", err)
		}
	} else {
		t.Errorf("MaxName = %d: the test's Lima home is long, it should be less than 76", m)
	}

	// Spelled as agent-vm spells a share: C:/x on Windows, /c/x in the guest.
	proj := paths.Host(t.TempDir())
	off := false
	mounts := []Mount{{Location: proj, MountPoint: paths.Guest(proj), Writable: true,
		SSHFS: &SSHFS{SFTPDriver: "builtin", Cache: &off, ReadonlyNames: []string{".git", ".hg"}}}}
	rev := ReverseSSHFS
	port := 23456
	if err := l.Edit(ctx, "p-12345678", Settings{Mounts: &mounts, MountType: &rev, SSHLocalPort: &port, CPUs: 2}); err != nil {
		t.Fatal(err)
	}
	p, err := l.Get(ctx, "p-12345678")
	if err != nil {
		t.Fatal(err)
	}
	if p.MountType != ReverseSSHFS || p.SSHLocalPort != 23456 || p.CPUs != 2 || !reflect.DeepEqual(p.Mounts, mounts) {
		t.Fatalf("edited: %+v %+v", p, p.Mounts)
	}

	// A path Lima reads as written; those it would read as another (a Go
	// template, what JSON escapes) refused, nothing written.
	name := "R&D <x>"
	if runtime.GOOS == "windows" {
		name = "R&D x" // Windows file names cannot hold < or >.
	}
	amp := paths.Host(filepath.Join(t.TempDir(), name))
	os.MkdirAll(amp, 0o755)
	withAmp := []Mount{{Location: amp, MountPoint: paths.Guest(amp), Writable: true, SSHFS: &SSHFS{SFTPDriver: "builtin", ReadonlyNames: []string{".git", "a&b"}}}}
	if err := l.Edit(ctx, "p-12345678", Settings{Mounts: &withAmp}); err != nil {
		t.Fatal(err)
	}
	if p, _ := l.Get(ctx, "p-12345678"); len(p.Mounts) != 1 || p.Mounts[0].Location != amp || p.Mounts[0].SSHFS.ReadonlyNames[1] != "a&b" {
		t.Errorf("& and <>: %+v", p.Mounts)
	}
	before0, _ := os.ReadFile(filepath.Join(p.Dir, "lima.yaml"))
	for _, name := range []string{"t{{.Home}}", "q{{.Foo}}", "bad\xffbyte", "line\u2028sep"} {
		odd := []Mount{{Location: "/tmp/" + name, MountPoint: "/tmp/x", Writable: true, SSHFS: &SSHFS{SFTPDriver: "builtin", ReadonlyNames: []string{".git"}}}}
		if err := l.Edit(ctx, "p-12345678", Settings{Mounts: &odd}); !errors.Is(err, ErrUnmountable) {
			t.Errorf("%q: %v", name, err)
		}
	}
	if after, _ := os.ReadFile(filepath.Join(p.Dir, "lima.yaml")); string(after) != string(before0) {
		t.Error("a refused share was written")
	}
	if err := l.Edit(ctx, "p-12345678", Settings{Mounts: &mounts}); err != nil {
		t.Fatal(err)
	}

	// Lima refuses a name with a slash: nothing is written.
	yaml := filepath.Join(p.Dir, "lima.yaml")
	before, _ := os.ReadFile(yaml)
	bad := []Mount{{Location: proj, Writable: true, SSHFS: &SSHFS{SFTPDriver: "builtin", ReadonlyNames: []string{"a/b"}}}}
	if err := l.Edit(ctx, "p-12345678", Settings{Mounts: &bad}); err == nil {
		t.Error("a name with a slash was accepted")
	}
	if after, _ := os.ReadFile(yaml); string(after) != string(before) {
		t.Error("a refused edit changed lima.yaml")
	}

	// Lima's override.yaml, with a share lacking the builtin SFTP server the
	// read-only names need: Lima refuses the config, and says why.
	cfg := filepath.Join(os.Getenv("LIMA_HOME"), "_config")
	os.MkdirAll(cfg, 0o755)
	os.WriteFile(filepath.Join(cfg, "override.yaml"), []byte("mounts:\n- location: "+t.TempDir()+"\n  writable: true\n"), 0o644)
	if p, err := l.Get(ctx, "p-12345678"); err != nil || p.Status != Broken || p.ConfigErr == nil || !strings.Contains(p.ConfigErr.Error(), "sftpDriver") {
		t.Errorf("get, refused: %v %+v", err, p)
	}
	// No VM made or started while it is there.
	if err := l.Create(ctx, "q-12345678", "template:debian-13", Settings{Mounts: &none}, io.Discard); !errors.Is(err, ErrLimaOverrides) {
		t.Errorf("create with an override: %v", err)
	}
	if err := l.Start(ctx, "p-12345678", io.Discard); !errors.Is(err, ErrLimaOverrides) {
		t.Errorf("start with an override: %v", err)
	}
	os.Remove(filepath.Join(cfg, "override.yaml"))

	// Back to Lima's default mount type, and no shares.
	def := ""
	if err := l.Edit(ctx, "p-12345678", Settings{Mounts: &none, MountType: &def}); err != nil {
		t.Fatal(err)
	}
	if p, _ := l.Get(ctx, "p-12345678"); len(p.Mounts) != 0 || p.MountType == ReverseSSHFS {
		t.Errorf("reset: %+v", p)
	}

	// Never started with a share not confined to its folder.
	plain := []Mount{{Location: proj, MountPoint: paths.Guest(proj), Writable: true}}
	builtin := []Mount{{Location: proj, MountPoint: paths.Guest(proj), Writable: true, SSHFS: &SSHFS{SFTPDriver: "builtin"}}}
	for _, set := range []Settings{{Mounts: &plain, MountType: &rev}, {Mounts: &builtin, MountType: &def}} {
		if err := l.Edit(ctx, "p-12345678", set); err != nil {
			t.Fatal(err)
		}
		if err := l.Start(ctx, "p-12345678", io.Discard); !errors.Is(err, ErrUnconfined) {
			t.Errorf("start, %+v: %v", set, err)
		}
	}
	if err := l.Edit(ctx, "p-12345678", Settings{Mounts: &none, MountType: &def}); err != nil {
		t.Fatal(err)
	}

	// _config/base.yaml is not mixed into a new VM.
	cfgDir := filepath.Join(os.Getenv("LIMA_HOME"), "_config")
	os.MkdirAll(cfgDir, 0o755)
	os.WriteFile(filepath.Join(cfgDir, "base.yaml"), []byte("cpus: 7\n"), 0o644)
	if err := l.Create(ctx, "b-12345678", "template:debian-13", Settings{Mounts: &none}, io.Discard); err != nil {
		t.Fatal(err)
	}
	if b, _ := l.Get(ctx, "b-12345678"); b == nil || b.CPUs == 7 {
		t.Errorf("base.yaml mixed in: %+v", b)
	}
	os.Remove(filepath.Join(cfgDir, "base.yaml"))
	l.Delete(ctx, "b-12345678")

	list, err := l.List(ctx)
	if err != nil || len(list) != 2 || list[0].Name != "base" || list[1].Name != "p-12345678" {
		t.Fatalf("list: %v %v", list, err)
	}
	for _, name := range []string{"base", "p-12345678"} {
		if err := l.Delete(ctx, name); err != nil {
			t.Fatal(err)
		}
		if _, err := l.Get(ctx, name); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s after delete: %v", name, err)
		}
	}
}

// Start gives a VM, made before or not, the rules leaving the guest's
// ephemeral ports, the host tools port and the guest-only service ports
// unforwarded: on 127.0.0.1, 0.0.0.0, ::, TCP or UDP, as Lima's forwarder
// reads it. Other ports are forwarded still.
func TestLimaEphemeralPorts(t *testing.T) {
	ctx := context.Background()
	l := newTestLima(t)
	// Unconfined: Start edits it, then refuses to boot it.
	plain := []Mount{{Location: t.TempDir(), Writable: true}}
	rev := ReverseSSHFS
	if err := l.Create(ctx, "p-12345678", "template:debian-13", Settings{Mounts: &plain, MountType: &rev}, io.Discard); err != nil {
		t.Fatal(err)
	}
	// A forward of the VM's own, which Start keeps.
	yamlPath := filepath.Join(os.Getenv("LIMA_HOME"), "p-12345678", "lima.yaml")
	orig, _ := os.ReadFile(yamlPath)
	custom := "\nportForwards:\n- guestPort: 40000\n  hostPort: 40001\n"
	if err := os.WriteFile(yamlPath, append(orig, custom...), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := l.Start(ctx, "p-12345678", io.Discard); !errors.Is(err, ErrUnconfined) {
		t.Fatalf("start: %v", err)
	}
	inst, err := l.inspect(ctx, "p-12345678")
	if err != nil || inst.Config == nil {
		t.Fatalf("inspect: %v %v", err, inst.Errors)
	}
	if n := len(inst.Config.PortForwards); n != 6 || inst.Config.PortForwards[0].GuestPort != 40000 {
		t.Errorf("port forwards: %+v", inst.Config.PortForwards)
	}
	def := limatype.PortForward{}
	limayaml.FillPortForwardDefaults(&def, inst.Dir, inst.Config.User, inst.Param)
	var got []events.PortForwardEvent
	fw := portfwd.NewPortForwarder(append(inst.Config.PortForwards, def), false, false, func(ev *events.PortForwardEvent) { got = append(got, *ev) })
	defer fw.Close()
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	for _, p := range []*api.IPPort{
		{Protocol: "tcp", Ip: "127.0.0.1", Port: 32768},
		{Protocol: "tcp", Ip: "0.0.0.0", Port: 45000},
		{Protocol: "tcp", Ip: "::", Port: 60999},
		{Protocol: "udp", Ip: "0.0.0.0", Port: 50000},
		{Protocol: "tcp", Ip: "127.0.0.1", Port: 18962},
		{Protocol: "tcp", Ip: "127.0.0.1", Port: 18963},
		{Protocol: "tcp", Ip: "127.0.0.1", Port: 18080},
		{Protocol: "tcp", Ip: "127.0.0.1", Port: 16080},
	} {
		got = nil
		fw.OnEvent(cctx, nil, &api.Event{AddedLocalPorts: []*api.IPPort{p}})
		if len(got) != 1 || got[0].Type != events.PortForwardEventNotForwarding {
			t.Errorf("%s %s:%d: %+v", p.Protocol, p.Ip, p.Port, got)
		}
	}
	// Forwarded, or not because the host uses it: not ignored either way.
	got = nil
	fw.OnEvent(cctx, nil, &api.Event{AddedLocalPorts: []*api.IPPort{{Protocol: "tcp", Ip: "0.0.0.0", Port: 32767}}})
	if len(got) != 1 || got[0].Type == events.PortForwardEventNotForwarding {
		t.Errorf("32767: %+v", got)
	}
	// The host's VNC reaches the guest's 15900 through Lima: forwarded.
	got = nil
	fw.OnEvent(cctx, nil, &api.Event{AddedLocalPorts: []*api.IPPort{{Protocol: "tcp", Ip: "127.0.0.1", Port: 15900}}})
	if len(got) != 1 || got[0].Type == events.PortForwardEventNotForwarding {
		t.Errorf("15900: %+v", got)
	}

	// Once there, not written again.
	y := filepath.Join(inst.Dir, "lima.yaml")
	before, _ := os.ReadFile(y)
	l.Start(ctx, "p-12345678", io.Discard)
	if after, _ := os.ReadFile(y); string(after) != string(before) || strings.Count(string(after), "ignore: true") != 5 {
		t.Errorf("rewritten:\n%s", after)
	}
}

func TestCageLimaStartKeepsOnlyExplicitTCPAndUDPForwards(t *testing.T) {
	ctx := t.Context()
	l := newTestLima(t)
	mounts := []Mount{{Location: t.TempDir(), Writable: true}}
	rev := ReverseSSHFS
	const name = "p-12345678"
	// A pre-existing VM with an explicit developer port. An unconfined mount
	// lets Start apply its compatibility settings without booting a VM in CI.
	if err := l.Create(ctx, name, "template:debian-13", Settings{Mounts: &mounts, MountType: &rev}, io.Discard); err != nil {
		t.Fatal(err)
	}
	yamlPath := filepath.Join(os.Getenv("LIMA_HOME"), name, "lima.yaml")
	original, err := os.ReadFile(yamlPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(yamlPath, append(original, "\nportForwards:\n- guestPort: 3000\n  hostPort: 3300\n  proto: tcp\n"...), 0600); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(configPath, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(cage.ConfigEnv, configPath)
	if err := l.Start(ctx, name, io.Discard); !errors.Is(err, ErrUnconfined) {
		t.Fatalf("start: %v", err)
	}
	inst, err := l.inspect(ctx, name)
	if err != nil || inst.Config == nil {
		t.Fatalf("inspect %s: %v", name, err)
	}
	defaultForward := limatype.PortForward{}
	limayaml.FillPortForwardDefaults(&defaultForward, inst.Dir, inst.Config.User, inst.Param)
	var got []events.PortForwardEvent
	fw := portfwd.NewPortForwarder(append(inst.Config.PortForwards, defaultForward), false, false, func(ev *events.PortForwardEvent) { got = append(got, *ev) })
	defer fw.Close()
	for _, port := range []*api.IPPort{
		{Protocol: "tcp", Ip: "127.0.0.1", Port: 15900},
		{Protocol: "tcp", Ip: "::1", Port: 18500},
		{Protocol: "tcp", Ip: "0.0.0.0", Port: 8080},
		{Protocol: "udp", Ip: "::", Port: 3000},
	} {
		got = nil
		fw.OnEvent(ctx, nil, &api.Event{AddedLocalPorts: []*api.IPPort{port}})
		if len(got) != 1 || got[0].Type != events.PortForwardEventNotForwarding {
			t.Errorf("implicitly forwarded %v: %+v", port, got)
		}
	}
	got = nil
	fw.OnEvent(ctx, nil, &api.Event{AddedLocalPorts: []*api.IPPort{{Protocol: "tcp", Ip: "127.0.0.1", Port: 3000}}})
	if len(got) != 1 || got[0].HostAddr != "127.0.0.1:3300" {
		t.Fatalf("explicit forward was lost: %+v", got)
	}
	before, err := os.ReadFile(yamlPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Start(ctx, name, io.Discard); !errors.Is(err, ErrUnconfined) {
		t.Fatalf("repeat start: %v", err)
	}
	if after, err := os.ReadFile(yamlPath); err != nil || string(after) != string(before) {
		t.Fatalf("repeat start rewrote forwarding rules: %v", err)
	}
}

// Only the builtin SFTP server over reverse-sshfs is confined.
// Lima reads a location back through filepath.Abs, C:\p on Windows: the
// share asked as C:/p, kept.
func TestSharesKeptWindows(t *testing.T) {
	old := paths.Windows
	paths.Windows = func() bool { return true }
	t.Cleanup(func() { paths.Windows = old })
	mp := "/c/p"
	want := []Mount{{Location: "C:/p", MountPoint: mp}}
	if err := sharesKept(want, []limatype.Mount{{Location: `C:\p`, MountPoint: &mp}}); err != nil {
		t.Errorf("C:\\p: %v", err)
	}
	if err := sharesKept(want, []limatype.Mount{{Location: `C:\q`, MountPoint: &mp}}); !errors.Is(err, ErrUnmountable) {
		t.Errorf("C:\\q: %v", err)
	}
}

// A driver running without its hostagent: orphaned, and Stop kills it. A
// hostagent without its driver is not: it may be booting the VM.
func TestLimaStopOrphaned(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no sleep to stand for the driver")
	}
	ctx := context.Background()
	l := newTestLima(t)
	none := []Mount{}
	if err := l.Create(ctx, "o", "template:debian-13", Settings{Mounts: &none}, io.Discard); err != nil {
		t.Fatal(err)
	}
	inst, err := l.Get(ctx, "o")
	if err != nil {
		t.Fatal(err)
	}
	if inst.VMType != "qemu" {
		t.Skip("only QEMU outlives the hostagent")
	}
	// A shell idling, under the name of a program and with the options of a
	// QEMU: of this VM's, or any other.
	spawn := func(name, vmName string) ([]byte, chan struct{}) {
		sh, err := exec.LookPath("sh")
		if err != nil {
			t.Skip(err)
		}
		exe := filepath.Join(t.TempDir(), name)
		if err := os.Symlink(sh, exe); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(exe, "-c", "while :; do sleep 1; done", "-name", "lima-"+vmName,
			"-pidfile", filepath.Join(inst.Dir, filenames.PIDFile(inst.VMType)))
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() { cmd.Wait(); close(done) }()
		t.Cleanup(func() { cmd.Process.Kill(); <-done })
		return []byte(strconv.Itoa(cmd.Process.Pid)), done
	}
	pid, exited := spawn("qemu-system-fake", "o")

	ha := filepath.Join(inst.Dir, filenames.HostAgentPID)
	os.WriteFile(ha, pid, 0o644)
	if got, _ := l.Get(ctx, "o"); got.Status != Broken || got.Orphaned {
		t.Fatalf("a hostagent without its driver: %+v", got)
	}
	l.Stop(ctx, "o")
	select {
	case <-exited:
		t.Fatal("Stop killed a hostagent without its driver")
	case <-time.After(200 * time.Millisecond):
	}
	os.Remove(ha)

	// A PID file left by a QEMU that aborted, its number another program's
	// now: not orphaned, and Stop leaves it alone.
	driverPID := filepath.Join(inst.Dir, filenames.PIDFile(inst.VMType))
	// Or another VM's QEMU.
	for _, c := range []struct{ prog, vm string }{{"not-a-vm", "o"}, {"qemu-system-fake", "other"}} {
		other, otherExited := spawn(c.prog, c.vm)
		os.WriteFile(driverPID, other, 0o644)
		if got, _ := l.Get(ctx, "o"); got.Orphaned {
			t.Fatalf("%s of %s: %+v", c.prog, c.vm, got)
		}
		l.Stop(ctx, "o")
		select {
		case <-otherExited:
			t.Fatalf("Stop killed %s of %s", c.prog, c.vm)
		case <-time.After(200 * time.Millisecond):
		}
	}

	os.WriteFile(driverPID, pid, 0o644)
	if got, _ := l.Get(ctx, "o"); got.Status != Broken || !got.Orphaned {
		t.Fatalf("a driver without its hostagent: %+v", got)
	}
	if err := l.Stop(ctx, "o"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-exited:
	case <-time.After(10 * time.Second):
		t.Fatal("the driver still runs")
	}
	if got, _ := l.Get(ctx, "o"); got.Status != Stopped || got.Orphaned {
		t.Errorf("after Stop: %+v", got)
	}
}

func TestConfined(t *testing.T) {
	b := &SSHFS{SFTPDriver: "builtin"}
	for _, c := range []struct {
		inst *Instance
		ok   bool
	}{
		{&Instance{}, true},
		{&Instance{MountType: ReverseSSHFS, Mounts: []Mount{{Location: "/p", SSHFS: b}}}, true},
		{&Instance{MountType: ReverseSSHFS, Mounts: []Mount{{Location: "/p", SSHFS: b}, {Location: "/q"}}}, false},
		{&Instance{MountType: ReverseSSHFS, Mounts: []Mount{{Location: "/p", SSHFS: &SSHFS{SFTPDriver: "openssh-sftp-server"}}}}, false},
		{&Instance{MountType: "9p", Mounts: []Mount{{Location: "/p", SSHFS: b}}}, false},
		{&Instance{Mounts: []Mount{{Location: "/p", SSHFS: b}}}, false},
	} {
		if err := Confined(c.inst); (err == nil) != c.ok || err != nil && !errors.Is(err, ErrUnconfined) {
			t.Errorf("%+v: %v", c.inst, err)
		}
	}
}

// The user's own LIMA_HOME is what NewLima found, not the one it sets.
func TestUserLimaHome(t *testing.T) {
	oldSet, oldUser := limaHomeSet, userLimaHome
	t.Cleanup(func() { limaHomeSet, userLimaHome = oldSet, oldUser })
	limaHomeSet, userLimaHome = "", ""
	user := t.TempDir()
	t.Setenv("LIMA_HOME", user)
	if got := UserLimaHome(); got != user {
		t.Errorf("before NewLima: %q", got)
	}
	ours := t.TempDir()
	if _, err := NewLima(ours, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if got := UserLimaHome(); got != user {
		t.Errorf("after NewLima: %q, want %q", got, user)
	}
	// A second one, as tests and migrations make, keeps it.
	if _, err := NewLima(ours, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if got := UserLimaHome(); got != user {
		t.Errorf("after two: %q, want %q", got, user)
	}

	limaHomeSet, userLimaHome = "", ""
	os.Unsetenv("LIMA_HOME")
	if _, err := NewLima(ours, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if got := UserLimaHome(); got != "" {
		t.Errorf("unset: %q", got)
	}
}

// A child agent-vm process sees the user's LIMA_HOME, not the one NewLima set.
func TestChildEnvRestoresUserLimaHome(t *testing.T) {
	oldSet, oldUser := limaHomeSet, userLimaHome
	t.Cleanup(func() { limaHomeSet, userLimaHome = oldSet, oldUser })
	homes := func(env []string) []string {
		var found []string
		for _, entry := range env {
			if key, value, _ := strings.Cut(entry, "="); strings.EqualFold(key, "LIMA_HOME") {
				found = append(found, value)
			}
		}
		return found
	}
	ours := t.TempDir()

	limaHomeSet, userLimaHome = "", ""
	user := t.TempDir()
	t.Setenv("LIMA_HOME", user)
	if got := homes(ChildEnv()); !slices.Equal(got, []string{user}) {
		t.Errorf("before NewLima: %q", got)
	}
	if _, err := NewLima(ours, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if got := homes(ChildEnv()); !slices.Equal(got, []string{user}) {
		t.Errorf("with the user's LIMA_HOME: %q, want %q", got, user)
	}

	limaHomeSet, userLimaHome = "", ""
	os.Unsetenv("LIMA_HOME")
	if _, err := NewLima(ours, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("LIMA_HOME") != ours {
		t.Fatal("NewLima did not set LIMA_HOME")
	}
	if got := homes(ChildEnv()); len(got) != 0 {
		t.Errorf("without the user's LIMA_HOME: %q", got)
	}
}

// A program started while WithLimaAt looks at another Lima home never
// inherits its passing LIMA_HOME or CAGE_LOGICAL_LIMA_HOME.
func TestChildEnvNeverSeesWithLimaAt(t *testing.T) {
	oldSet, oldUser := limaHomeSet, userLimaHome
	t.Cleanup(func() { limaHomeSet, userLimaHome = oldSet, oldUser })
	limaHomeSet, userLimaHome = "", ""
	user, passing := t.TempDir(), t.TempDir()
	t.Setenv("LIMA_HOME", user)
	t.Setenv(logicalLimaHomeEnv, "")
	os.Unsetenv(logicalLimaHomeEnv)
	check := func(from string, env []string) error {
		var homes []string
		for _, entry := range env {
			key, value, _ := strings.Cut(entry, "=")
			if strings.EqualFold(key, logicalLimaHomeEnv) {
				return fmt.Errorf("%s: %s=%s", from, key, value)
			}
			if strings.EqualFold(key, "LIMA_HOME") {
				homes = append(homes, value)
			}
		}
		if !slices.Equal(homes, []string{user}) {
			return fmt.Errorf("%s: LIMA_HOME %q, want %q", from, homes, user)
		}
		return nil
	}

	// Called while fn runs, both wait for it and see the values put back.
	inside, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- WithLimaAt(passing, t.TempDir(), true, func(*Lima) error {
			close(inside)
			<-release
			return nil
		})
	}()
	<-inside
	set := os.Getenv("LIMA_HOME") == passing && os.Getenv(logicalLimaHomeEnv) == passing
	got := make(chan error, 2)
	go func() { got <- check("ChildEnv", ChildEnv()) }()
	go func() { got <- check("Environ", Environ()) }()
	pending := 2
	select {
	case err := <-got:
		pending--
		t.Errorf("returned while WithLimaAt runs: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	// Released before any failure is reported: later tests take the lock.
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !set {
		t.Fatal("WithLimaAt did not set both variables")
	}
	for range pending {
		if err := <-got; err != nil {
			t.Error(err)
		}
	}

	// Started at any moment around it.
	stop, written := make(chan struct{}), make(chan error, 1)
	go func() {
		for {
			select {
			case <-stop:
				written <- nil
				return
			default:
			}
			if err := WithLimaAt(passing, "", true, func(*Lima) error { return nil }); err != nil {
				written <- err
				return
			}
		}
	}()
	var readers sync.WaitGroup
	failed := make(chan error, 4)
	for range 4 {
		readers.Go(func() {
			for i := range 2000 {
				env := ChildEnv()
				if i%2 == 1 {
					env = Environ()
				}
				if err := check("concurrent", env); err != nil {
					failed <- err
					return
				}
			}
		})
	}
	readers.Wait()
	close(stop)
	if err := <-written; err != nil {
		t.Fatal(err)
	}
	close(failed)
	if err := <-failed; err != nil {
		t.Error(err)
	}
}

func TestLimaDrivers(t *testing.T) {
	l := newTestLima(t)
	ctx := t.Context()
	none := []Mount{}
	if err := l.Create(ctx, "base", "template:debian-13", Settings{Mounts: &none}, io.Discard); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{limatype.QEMU, limatype.VZ} {
		if registry.CheckInternalOrExternal(kind) != registry.Internal {
			continue
		}
		t.Run(kind, func(t *testing.T) {
			first, err := l.inspect(ctx, "base")
			if err != nil {
				t.Fatal(err)
			}
			second, err := l.inspect(ctx, "base")
			if err != nil {
				t.Fatal(err)
			}
			first.Dir = filepath.Join(first.Dir, "first")
			second.Dir = filepath.Join(second.Dir, "second")
			first.Config.VMType = &kind
			second.Config.VMType = &kind
			firstDriver, err := driverutil.CreateConfiguredDriver(ctx, first, 0)
			if err != nil {
				t.Fatal(err)
			}
			secondDriver, err := driverutil.CreateConfiguredDriver(ctx, second, 0)
			if err != nil {
				t.Fatal(err)
			}
			if firstDriver.Driver == secondDriver.Driver || firstDriver.Info(ctx).InstanceDir != first.Dir {
				t.Fatal("configuring another VM changed the first VM's driver")
			}
			if secondDriver.Info(ctx).InstanceDir != second.Dir {
				t.Fatal("the second driver lost its instance")
			}
		})
	}
}

// Edits at once each write a whole lima.yaml, and leave nothing behind.
func TestLimaEditConcurrent(t *testing.T) {
	ctx := context.Background()
	l := newTestLima(t)
	none := []Mount{}
	if err := l.Create(ctx, "p-12345678", "template:debian-13", Settings{Mounts: &none}, io.Discard); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 1; i <= 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := l.Edit(ctx, "p-12345678", Settings{CPUs: i}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	p, err := l.Get(ctx, "p-12345678")
	if err != nil || p.Status == Broken {
		t.Fatalf("after: %v %+v", err, p)
	}
	ents, _ := os.ReadDir(p.Dir)
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Errorf("left behind: %s", e.Name())
		}
	}
}

func TestLimaEditFlushesTheInstanceDirectory(t *testing.T) {
	ctx := context.Background()
	l := newTestLima(t)
	none := []Mount{}
	if err := l.Create(ctx, "p-87654321", "template:debian-13", Settings{Mounts: &none}, io.Discard); err != nil {
		t.Fatal(err)
	}
	var synced []string
	original := durable.SyncDir
	durable.SyncDir = func(d string) error { synced = append(synced, d); return original(d) }
	t.Cleanup(func() { durable.SyncDir = original })
	if err := l.Edit(ctx, "p-87654321", Settings{CPUs: 2}); err != nil {
		t.Fatal(err)
	}
	p, err := l.Get(ctx, "p-87654321")
	if err != nil {
		t.Fatal(err)
	}
	if len(synced) != 1 || synced[0] != p.Dir {
		t.Fatalf("synced %q, instance %q", synced, p.Dir)
	}
}
