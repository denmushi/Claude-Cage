//go:build !windows

package host

import (
	"os"
	"path/filepath"
	"runtime"
	"syscall"
)

// SystemTool keeps the standard absolute path unless it is missing on a
// non-FHS Linux system. Never search PATH or the current project.
func SystemTool(primary string) string {
	if runtime.GOOS != "linux" {
		return primary
	}
	return systemTool(primary, 0, "/run/current-system/sw/bin", "/run/current-system/profile/bin")
}

func systemTool(primary string, owner uint32, profiles ...string) string {
	if _, err := os.Stat(primary); !os.IsNotExist(err) {
		return primary
	}
	for _, profile := range profiles {
		if path, ok := TrustedExecutable(filepath.Join(profile, filepath.Base(primary)), owner); ok {
			return path
		}
	}
	return primary
}

// TrustedExecutable accepts candidate only when it resolves to a regular,
// executable file that, like the directory holding it, belongs to owner and
// no one else can write, so no other account can change what runs. The
// resolved path is returned so that the file checked is the file executed.
func TrustedExecutable(candidate string, owner uint32) (string, bool) {
	resolved, err := filepath.EvalSymlinks(candidate)
	if err != nil || !filepath.IsAbs(resolved) {
		return "", false
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 || !ownedSafely(info, owner) {
		return "", false
	}
	dir, err := os.Stat(filepath.Dir(resolved))
	if err != nil || !dir.IsDir() || !ownedSafely(dir, owner) {
		return "", false
	}
	return resolved, true
}

func ownedSafely(info os.FileInfo, owner uint32) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && st.Uid == owner && info.Mode().Perm()&0o022 == 0
}
