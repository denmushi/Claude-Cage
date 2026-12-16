package workbench

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestSelectConPTYHostKeepsMouseTrackingOnWindows10(t *testing.T) {
	// Windows 10 22H2 is build 19045. Its inbox conhost consumes the mouse
	// modes Claude Code's fullscreen TUI sends, and the wheel never scrolls.
	got, err := selectConPTYHost(19045, true)
	if err != nil || got != conptyHostBundled {
		t.Fatalf("Windows 10 with a bundle used %v, err %v", got, err)
	}
	got, err = selectConPTYHost(19041, true)
	if err != nil || got != conptyHostBundled {
		t.Fatalf("earlier Windows 10 with a bundle used %v, err %v", got, err)
	}
	// The pair is part of every packaged Windows build. A missing pair must
	// fail the session. Substituting the inbox host would drop the wheel.
	if _, err = selectConPTYHost(19045, false); !errors.Is(err, errConPTYBundleRequired) {
		t.Fatalf("Windows 10 without a bundle returned %v", err)
	}
	// Server 2022 and Windows 11 already forward the sequences, with or
	// without the files the installer places beside cage.exe.
	for _, build := range []uint32{20348, 22000, 26100} {
		got, err = selectConPTYHost(build, true)
		if err != nil || got != conptyHostInbox {
			t.Fatalf("build %d used %v, err %v", build, got, err)
		}
		got, err = selectConPTYHost(build, false)
		if err != nil || got != conptyHostInbox {
			t.Fatalf("build %d without a bundle used %v, err %v", build, got, err)
		}
	}
}

func TestConPTYBundleReadyRequiresBothFiles(t *testing.T) {
	dir := t.TempDir()
	if conptyBundleReady("") || conptyBundleReady(dir) {
		t.Fatal("empty bundle reported ready")
	}
	dll := filepath.Join(dir, "conpty.dll")
	if err := os.WriteFile(dll, []byte("dll"), 0o644); err != nil {
		t.Fatal(err)
	}
	if conptyBundleReady(dir) {
		t.Fatal("DLL without OpenConsole.exe reported ready")
	}
	if err := os.WriteFile(filepath.Join(dir, "OpenConsole.exe"), []byte("host"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !conptyBundleReady(dir) {
		t.Fatal("complete bundle reported missing")
	}
	if err := os.Truncate(dll, 0); err != nil {
		t.Fatal(err)
	}
	if conptyBundleReady(dir) {
		t.Fatal("empty DLL reported ready")
	}
}
