package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/paths"
	"github.com/Lee-xeo/Claude-Cage/internal/vm"
)

// probeResult is what the guest answered.
type probeResult struct {
	writable     string // "true", "false", or "lost": the share is not mounted
	runtimeFound bool
}

// The guest's side of the probe, its arguments the project's path, the
// project's env file and runtime script (by their paths in the VM), and the
// token the host put in the project.
const probeScript = `
(umask 077 && rm -f "$HOME/.agent-vm.env" && { cat; [ -z "$2" ] || [ ! -f "$2" ] || awk "{ sub(/\r\$/, \"\"); print }" "$2"; } > "$HOME/.agent-vm.env") && echo env-ok
[ -z "$3" ] || [ ! -f "$3" ] || echo runtime-found
[ -z "$4" ] || [ ! -f "$1/$4" ] || echo share-ok
p="$1/.agent-vm-write-probe.$$"
if touch "$p" 2>/dev/null; then
    rm -f "$p" && echo probe-writable
else
    echo probe-not-writable
fi`

// An incomplete reply says nothing about the shares. A completed mismatch
// must repeat before it can cause a restart or a failed scratch start.
func (s *start) verifyShare(payload, guestEnv, guestRuntime, want string) (probeResult, error) {
	var previous string
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			select {
			case <-s.ctx.Done():
				return probeResult{}, s.ctx.Err()
			case <-time.After(time.Second):
			}
		}
		var result probeResult
		result, err = s.probe(payload, guestEnv, guestRuntime)
		if err == nil && (result.writable == want || result.writable == previous) {
			return result, nil
		}
		previous = result.writable
	}
	if err == nil {
		err = errors.New("guest replies did not confirm a consistent mount state")
	}
	s.warnf("Error: %s '%s': %v. Check the guest connection and retry.", vm.DirectoryProbeFailure, s.name, err)
	return probeResult{}, errStop
}

// probe pushes the env and checks the project share, in one round trip:
//   - writes ~/.agent-vm.env in the VM (mode 600, sourced by its ~/.zshenv):
//     payload, then the project's env, read by the VM, CRs dropped; empty
//     too, so env removed on the host goes;
//   - says whether the project's runtime script is there;
//   - writes into the project, a real write removed at once, not `test -w`:
//     after a mode change the guest's fstab still shows the old one;
//   - "lost" when the share is not mounted (sshfs died, or never mounted),
//     where the VM writes on its own disk: the guest does not see the file
//     put in the project just before. Not for a scratch VM, which shares
//     nothing.
func (s *start) probe(payload, guestEnv, guestRuntime string) (probeResult, error) {
	token := ""
	if !s.opts.Scratch {
		t := fmt.Sprintf(".agent-vm-probe.%d.%d", os.Getpid(), rand.IntN(1e9))
		// Never through something already there.
		if f, err := os.OpenFile(filepath.Join(s.dir, t), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644); err == nil {
			f.Close()
			token = t
			defer os.Remove(filepath.Join(s.dir, t))
		}
	}
	in := ""
	if payload != "" {
		in = payload + "\n"
	}
	var out strings.Builder
	b, err := s.backend()
	if err != nil {
		return probeResult{}, err
	}
	ctx, cancel := context.WithTimeout(s.ctx, 30*time.Second)
	defer cancel()
	code, err := b.Shell(ctx, s.name, vm.ShellOpts{
		Args:  []string{"sh", "-c", probeScript, "sh", paths.Guest(s.dir), guestEnv, guestRuntime, token},
		Stdin: strings.NewReader(in), Stdout: &out, Stderr: io.Discard,
	})
	if ctx.Err() != nil {
		return probeResult{}, ctx.Err()
	}
	if err != nil {
		return probeResult{}, err
	}
	if code != 0 {
		return probeResult{}, fmt.Errorf("guest probe exited with status %d", code)
	}
	lines := strings.Split(strings.TrimSpace(strings.ReplaceAll(out.String(), "\r\n", "\n")), "\n")
	r := probeResult{runtimeFound: slices.Contains(lines, "runtime-found")}
	switch lines[len(lines)-1] {
	case "probe-writable":
		r.writable = "true"
	case "probe-not-writable":
		r.writable = "false"
	default:
		return probeResult{}, errors.New("guest probe did not return a complete result")
	}
	if token != "" && !slices.Contains(lines, "share-ok") {
		r.writable = "lost"
	}
	if !slices.Contains(lines, "env-ok") {
		s.warnf("Warning: failed to push the env files into VM '%s'.", s.name)
	}
	return r, nil
}
