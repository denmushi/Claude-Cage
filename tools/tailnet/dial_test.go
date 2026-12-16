package main

import (
	"encoding/json"
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

func writeDialRecord(t *testing.T, dir string, record dialRecord) {
	t.Helper()
	b, _ := json.Marshal(record)
	if err := os.WriteFile(filepath.Join(dir, "control.json"), b, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestDialFindsTheNodeBehindAProfileHome(t *testing.T) {
	profile, account := t.TempDir(), t.TempDir()
	if _, err := readDialRecord([]string{profile, account}); !errors.Is(err, errNodeNotRunning) {
		t.Fatalf("no record anywhere must mean the node is not running, got %v", err)
	}
	writeDialRecord(t, account, dialRecord{"127.0.0.1:4100", "account"})
	if record, err := readDialRecord([]string{profile, account}); err != nil || record.Token != "account" {
		t.Fatalf("the account's node must be found from a profile home: %+v %v", record, err)
	}
	writeDialRecord(t, profile, dialRecord{"127.0.0.1:4200", "profile"})
	if record, err := readDialRecord([]string{profile, account}); err != nil || record.Token != "profile" {
		t.Fatalf("a node in HOME itself comes first: %+v %v", record, err)
	}
	writeDialRecord(t, profile, dialRecord{"10.0.0.2:4200", "profile"})
	if _, err := readDialRecord([]string{profile, account}); err == nil || errors.Is(err, errNodeNotRunning) {
		t.Fatalf("an unsafe record must fail closed instead of trying the next place, got %v", err)
	}
	if err := os.WriteFile(filepath.Join(profile, "control.json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readDialRecord([]string{profile, account}); err == nil || errors.Is(err, errNodeNotRunning) {
		t.Fatalf("a corrupt record must fail closed, got %v", err)
	}
}

func TestDialLooksInTheAccountHomeWhenHOMEMoves(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no separate account home to fall back to")
	}
	account, err := user.Current()
	if err != nil || account.HomeDir == "" {
		t.Skip("the account has no home directory")
	}
	profile := t.TempDir()
	t.Setenv("HOME", profile)
	accountDir := filepath.Join(account.HomeDir, ".config", "tailnet")
	if _, err := os.Stat(accountDir); os.IsNotExist(err) {
		if former := filepath.Join(account.HomeDir, ".config", "cage-tailnet"); err == nil {
			if _, err := os.Stat(former); err == nil {
				accountDir = former
			}
		}
	}
	want := []string{filepath.Join(profile, ".config", "tailnet"), accountDir}
	if got := dialDirs(); !slices.Equal(got, want) {
		t.Fatalf("dial dirs = %v, want %v", got, want)
	}
	t.Setenv("HOME", account.HomeDir)
	if got := dialDirs(); len(got) != 1 {
		t.Fatalf("the account home must be searched once, got %v", got)
	}
}
