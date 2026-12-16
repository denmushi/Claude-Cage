// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package qemu

import (
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestFindFirmwareSkipsNamedPipe(t *testing.T) {
	path := filepath.Join(t.TempDir(), "OVMF_CODE.fd")
	if err := unix.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan bool, 1)
	go func() { done <- readableFirmware(path) }()
	select {
	case accepted := <-done:
		if accepted {
			t.Fatal("accepted a named pipe as firmware")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("checking a named pipe waited for a writer")
	}
}
