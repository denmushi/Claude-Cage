// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package instance

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lima-vm/lima/v2/pkg/limatype/filenames"
	"github.com/lima-vm/lima/v2/pkg/store"
)

func TestWaitHostAgentStartSlowRegistration(t *testing.T) {
	dir := t.TempDir()
	pidPath := filepath.Join(dir, "ha.pid")
	done := make(chan error, 1)
	go func() {
		time.Sleep(5500 * time.Millisecond)
		done <- store.WritePIDFile(pidPath, os.Getpid())
	}()
	err := waitHostAgentStart(t.Context(), pidPath, filepath.Join(dir, "ha.stderr.log"), os.Getpid(), nil)
	if writeErr := <-done; writeErr != nil {
		t.Fatal(writeErr)
	}
	if err != nil {
		t.Fatalf("slow hostagent registration failed: %v", err)
	}
}

func TestWaitHostAgentStartCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	dir := t.TempDir()
	err := waitHostAgentStart(ctx, filepath.Join(dir, "ha.pid"), filepath.Join(dir, "ha.stderr.log"), os.Getpid(), nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected canceled wait, got %v", err)
	}
}

func TestWaitHostAgentStartExitsBeforeRegistration(t *testing.T) {
	dir := t.TempDir()
	failed := errors.New("child exited with status 9")
	exited := make(chan error, 1)
	exited <- failed
	if err := waitHostAgentStart(t.Context(), filepath.Join(dir, "ha.pid"), filepath.Join(dir, "ha.stderr.log"), os.Getpid(), exited); !errors.Is(err, failed) {
		t.Fatalf("child exited before writing a PID: %v", err)
	}
}

func TestHostAgentRegistrationTimeoutPreservesLaunch(t *testing.T) {
	dir := t.TempDir()
	if err := store.RecordHostAgentLaunch(dir, os.Getpid()); err != nil {
		t.Fatal(err)
	}
	// No registration and no exit yet. A second start must see the
	// outstanding process even when the caller's wait has ended.
	synctest.Test(t, func(t *testing.T) {
		err := waitHostAgentStart(t.Context(), filepath.Join(dir, filenames.HostAgentPID), filepath.Join(dir, filenames.HostAgentStderrLog), os.Getpid(), nil)
		if !errors.Is(err, store.ErrHostAgentStarting) {
			t.Fatalf("unconfirmed start: %v", err)
		}
	})
	if err := store.CheckHostAgentLaunch(dir); !errors.Is(err, store.ErrHostAgentStarting) {
		t.Fatalf("unregistered live hostagent is missing on retry: %v", err)
	}
	if err := store.WritePIDFile(filepath.Join(dir, filenames.HostAgentPID), os.Getpid()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, filenames.HostAgentStartingPID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("late hostagent registration left a launch record: %v", err)
	}

}

func TestWaitHostAgentStartRejectsForeignRegistration(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, filenames.HostAgentPID)
	if err := store.WritePIDFile(path, os.Getpid()); err != nil {
		t.Fatal(err)
	}
	err := waitHostAgentStart(t.Context(), path, filepath.Join(dir, filenames.HostAgentStderrLog), os.Getpid()+1, nil)
	if !errors.Is(err, store.ErrHostAgentStarting) {
		t.Fatalf("unexpected registration was accepted: %v", err)
	}
}
