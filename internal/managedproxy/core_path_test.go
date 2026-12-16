package managedproxy

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestCorePathResolvesExecutableSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install-cli symlinks are a Unix layout")
	}
	root := t.TempDir()
	write := func(path string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	link := func(target, alias string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(alias), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, alias); err != nil {
			t.Fatal(err)
		}
	}
	same := func(got, want string) bool {
		w, err := filepath.EvalSymlinks(want)
		return err == nil && got == w
	}

	// Official app bundle: mihomo beside the real cage; a decoy beside the alias must be ignored.
	official := filepath.Join(root, "Cage.app", "Contents", "Resources")
	write(filepath.Join(official, "cage"))
	write(filepath.Join(official, "mihomo"))
	bin := filepath.Join(root, "bin")
	link(filepath.Join(official, "cage"), filepath.Join(bin, "cage"))
	write(filepath.Join(bin, "mihomo"))
	if got, err := corePathFor(filepath.Join(bin, "cage")); err != nil || !same(got, filepath.Join(official, "mihomo")) {
		t.Fatalf("official layout via alias = %q, %v", got, err)
	}

	// Developer layout through a relative, chained alias: _output/bin/cage + _output/proxy-core/mihomo.
	dev := filepath.Join(root, "_output")
	write(filepath.Join(dev, "bin", "cage"))
	write(filepath.Join(dev, "proxy-core", "mihomo"))
	link(filepath.Join("..", "_output", "bin", "cage"), filepath.Join(root, "hop", "cage"))
	link(filepath.Join(root, "hop", "cage"), filepath.Join(root, "dev-bin", "cage"))
	write(filepath.Join(root, "dev-bin", "mihomo"))
	if got, err := corePathFor(filepath.Join(root, "dev-bin", "cage")); err != nil || !same(got, filepath.Join(dev, "proxy-core", "mihomo")) {
		t.Fatalf("developer layout via alias = %q, %v", got, err)
	}

	// No core beside the real executable: the alias directory's mihomo is not a fallback.
	lonely := filepath.Join(root, "lonely")
	write(filepath.Join(lonely, "cage"))
	link(filepath.Join(lonely, "cage"), filepath.Join(root, "lonely-bin", "cage"))
	write(filepath.Join(root, "lonely-bin", "mihomo"))
	if got, err := corePathFor(filepath.Join(root, "lonely-bin", "cage")); err == nil || !strings.Contains(err.Error(), "随附代理核心缺失") {
		t.Fatalf("missing core via alias = %q, %v", got, err)
	}

	// A dangling alias reports the cause without exposing the host path.
	dangling := filepath.Join(root, "dangling", "cage")
	link(filepath.Join(root, "gone", "cage"), dangling)
	write(filepath.Join(root, "dangling", "mihomo"))
	got, err := corePathFor(dangling)
	if err == nil || !errors.Is(err, fs.ErrNotExist) || strings.Contains(err.Error(), root) {
		t.Fatalf("dangling alias = %q, %v", got, err)
	}
}

func TestMissingCoreErrorNamesLocationAndBuildStep(t *testing.T) {
	for _, c := range []struct{ name, goos, build string }{
		{"mihomo", "darwin", "make cage-core"},
		{"mihomo", "linux", "make cage-core"},
		{"mihomo.exe", "windows", "scripts/build-windows.ps1"},
	} {
		message := missingCoreError(c.name, c.goos).Error()
		for _, want := range []string{c.name + " 应与 cage 可执行文件位于同一目录", "proxy-core", c.build} {
			if !strings.Contains(message, want) {
				t.Errorf("%s: %q lacks %q", c.goos, message, want)
			}
		}
	}
}
