package cli

import (
	"fmt"
	"strings"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/vm"
	"github.com/Lee-xeo/Claude-Cage/internal/vmname"
)

func TestStartPreservesVMOnUncertainShare(t *testing.T) {
	for _, tc := range []struct {
		name       string
		readOnly   bool
		recover    bool
		probeReply string
		probeCode  int
	}{
		{name: "ssh connection recovers", recover: true, probeReply: "env-ok\n", probeCode: 255},
		{name: "remote share reappears", recover: true, probeReply: "env-ok\nprobe-writable\n"},
		{name: "connection stays down", probeCode: 255},
		{name: "read only VM also needs a reply", readOnly: true, probeCode: 255},
		{name: "truncated guest response", probeReply: "env-ok\nshare-ok\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			se := newStartEnv(t)
			se.base()
			args := []string{"run", "true"}
			if tc.readOnly {
				args = append([]string{"--readonly"}, args...)
			}
			if code := se.run(args...); code != 0 {
				t.Fatalf("initial start: %d %s", code, se.out())
			}
			probes := 0
			se.fake.ShellFunc = func(name string, o vm.ShellOpts) int {
				if len(o.Args) > 2 && o.Args[2] == probeScript {
					probes++
					if !tc.recover || probes == 1 {
						fmt.Fprint(o.Stdout, tc.probeReply)
						return tc.probeCode
					}
					// A Windows SSH client may relay the successful reply as CRLF.
					var reply strings.Builder
					output := o.Stdout
					o.Stdout = &reply
					code := se.g.shell(name, o)
					fmt.Fprint(output, strings.ReplaceAll(reply.String(), "\n", "\r\n"))
					return code
				}
				return se.g.shell(name, o)
			}
			se.g.ran = nil
			code := se.run(args...)
			for _, op := range []string{"stop ", "edit ", "start ", "delete "} {
				if strings.Contains("\n"+se.fake.CallLog(), "\n"+op) {
					t.Fatalf("uncertain share changed the VM: %s\n%s", se.out(), se.fake.CallLog())
				}
			}
			if se.fake.VMs[vmname.Name(se.proj)].Status != vm.Running || probes < 2 {
				t.Fatalf("expected to retry on the running VM, got %d probes: %s", probes, se.out())
			}
			if tc.recover {
				if code != 0 || len(se.g.ran) == 0 {
					t.Fatalf("command failed after recovery: %d %s", code, se.out())
				}
			} else if code == 0 || len(se.g.ran) != 0 || !strings.Contains(se.out(), "could not verify") {
				t.Fatalf("command should stop with a probe diagnostic: %d %s", code, se.out())
			}
		})
	}
}

func TestStartChecksConnectionAfterShareRepair(t *testing.T) {
	se := newStartEnv(t)
	se.base()
	if code := se.run("run", "true"); code != 0 {
		t.Fatal(se.out())
	}
	se.g.lost = true
	name := vmname.Name(se.proj)
	se.fake.ShellFunc = func(instance string, o vm.ShellOpts) int {
		if len(o.Args) > 2 && o.Args[2] == probeScript && strings.Contains(se.fake.CallLog(), "\nstart "+name+"\n") {
			return 255
		}
		return se.g.shell(instance, o)
	}
	if code := se.run("--repair", "run", "true"); code == 0 || !strings.Contains(se.out(), "could not verify") || strings.Contains(se.out(), "--reset") {
		t.Fatalf("expected a connection error after repair: %d %s", code, se.out())
	}
	if strings.Count(se.fake.CallLog(), "\nstop "+name+"\n") != 1 || se.fake.VMs[name].Status != vm.Running {
		t.Fatalf("expected a single restart to repair the confirmed lost share: %s", se.fake.CallLog())
	}
}
