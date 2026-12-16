// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package qemu

import (
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lima-vm/lima/v2/pkg/limatype"
	"github.com/lima-vm/lima/v2/pkg/limatype/filenames"
)

// powerdownDriver returns a driver whose QEMU is only a QMP socket. pressed
// gets the number of each power button press and reports whether QEMU answers
// it; one left unanswered hangs, as with a QEMU that is stuck.
func powerdownDriver(t *testing.T, pressed func(press int32) bool) *LimaQemuDriver {
	t.Helper()
	saved := powerButtonRepeat
	powerButtonRepeat = 10 * time.Millisecond
	t.Cleanup(func() { powerButtonRepeat = saved })

	dir, err := os.MkdirTemp("", "cqp-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	listener, err := net.Listen("unix", filepath.Join(dir, filenames.QMPSock))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		enc, dec := json.NewEncoder(conn), json.NewDecoder(conn)
		_ = enc.Encode(map[string]any{"QMP": map[string]any{}})
		var presses int32
		for {
			var request struct {
				Execute string `json:"execute"`
			}
			if dec.Decode(&request) != nil {
				return
			}
			if request.Execute == "system_powerdown" {
				presses++
				if !pressed(presses) {
					continue
				}
			}
			_ = enc.Encode(map[string]any{"return": map[string]any{}})
		}
	}()
	return &LimaQemuDriver{Instance: &limatype.Instance{Dir: dir, Config: &limatype.LimaYAML{}}}
}

// A guest stopped right after it started loses the first press. It powers off
// with a later one, long before the timeout that would kill it.
func TestShutdownPressesAgainUntilTheGuestExits(t *testing.T) {
	exited := make(chan error, 1)
	var presses atomic.Int32
	l := powerdownDriver(t, func(press int32) bool {
		presses.Store(press)
		if press == 3 {
			exited <- nil
		}
		return true
	})
	const timeout = 5 * time.Second
	started := time.Now()
	// A finished process: without another press, the timeout ends the wait.
	if err := l.shutdownQEMU(t.Context(), timeout, &exec.Cmd{ProcessState: &os.ProcessState{}}, exited); err != nil {
		t.Fatal(err)
	}
	if waited := time.Since(started); waited >= timeout || presses.Load() < 3 {
		t.Fatalf("stopped after %v and %d presses, want the guest's exit on the third", waited, presses.Load())
	}
}

// A QEMU that stops answering must still get its grace period, even when
// the first powerdown command never receives a reply.
func TestShutdownTimesOutWhileAPressHangs(t *testing.T) {
	for name, unanswered := range map[string]int32{"first": 1, "repeated": 2} {
		t.Run(name, func(t *testing.T) {
			hung := make(chan struct{})
			l := powerdownDriver(t, func(press int32) bool {
				if press == unanswered {
					close(hung)
				}
				return press < unanswered
			})
			const gracePeriod = 500 * time.Millisecond
			started := time.Now()
			stopped := make(chan error, 1)
			go func() {
				stopped <- l.shutdownQEMU(t.Context(), gracePeriod, &exec.Cmd{ProcessState: &os.ProcessState{}}, make(chan error))
			}()
			select {
			case err := <-stopped:
				if err != nil {
					t.Fatal(err)
				}
				if time.Since(started) < gracePeriod {
					t.Fatal("shutdown returned before the guest's grace period expired")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the unanswered press held up the timeout")
			}
			select {
			case <-hung:
			default:
				t.Fatal("QEMU never received the expected powerdown command")
			}
		})
	}
}
