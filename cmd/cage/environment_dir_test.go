package main

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/vmname"
)

// oldEnvironmentDir is what the VM commands read before #1187: the process
// moved into directory and asked for its working directory.
func oldEnvironmentDir(t *testing.T, directory string) string {
	t.Helper()
	back, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(back)
	if err := os.Chdir(directory); err != nil {
		t.Fatal(err)
	}
	dir, err := vmname.AbsDir("")
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestRunEnvironmentDirKeepsProcessDirectory(t *testing.T) {
	root := t.TempDir()
	project := filepath.Join(root, "project")
	env := filepath.Join(root, "env")
	for _, d := range []string{project, env, filepath.Join(env, "sub")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// The environment reached through a link: the VM name hashes the
	// spelling os.Getwd gives from inside, which must not change.
	linked := filepath.Join(root, "linked-env")
	if err := os.Symlink(env, linked); err != nil {
		linked = env
	}
	for _, directory := range []string{env, linked} {
		t.Run(filepath.Base(directory), func(t *testing.T) {
			t.Chdir(project)
			start, _ := os.Getwd()
			want := oldEnvironmentDir(t, directory)
			got, err := runEnvironmentDir(directory)
			if err != nil || got != want {
				t.Fatalf("VM directory = %q, %v; want %q", got, err, want)
			}
			if wd, _ := os.Getwd(); wd != start {
				t.Errorf("process moved to %q; want %q", wd, start)
			}
		})
	}
}

func TestRunEnvironmentDirKeepsDiskSpelling(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows keeps the entered path")
	}
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "MixedCase"), 0700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "mixedcase")
	if _, err := os.Stat(alias); os.IsNotExist(err) {
		t.Skip("case-sensitive test filesystem")
	} else if err != nil {
		t.Fatal(err)
	}
	want := oldEnvironmentDir(t, alias)
	if got, err := runEnvironmentDir(alias); err != nil || got != want {
		t.Fatalf("VM directory = %q, %v; want original VM identity %q", got, err, want)
	}
}

func TestRunEnvironmentDirMissing(t *testing.T) {
	t.Chdir(t.TempDir())
	if _, err := runEnvironmentDir(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("a missing environment directory was accepted")
	}
}

func TestRunEnvironmentDirKeepsLogicalPWD(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix PWD semantics")
	}
	root := t.TempDir()
	env := filepath.Join(root, "env")
	link := filepath.Join(root, "linked-env")
	if err := os.Mkdir(env, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(env, link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PWD", link)
	want := oldEnvironmentDir(t, env)
	got, err := runEnvironmentDir(env)
	if err != nil || got != want || got != link {
		t.Fatalf("VM directory = %q, %v; want existing logical identity %q (old %q)", got, err, link, want)
	}
}
