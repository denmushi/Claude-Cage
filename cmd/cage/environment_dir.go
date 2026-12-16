package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/Lee-xeo/Claude-Cage/internal/host"
	"github.com/Lee-xeo/Claude-Cage/internal/vmname"
)

// Match the spelling Getwd used after entering the environment, since that
// spelling is part of the VM identity. Windows keeps the entered path. On
// Unix Getwd prefers a matching absolute PWD, then the physical directory.
func runEnvironmentDir(directory string) (string, error) {
	if runtime.GOOS != "windows" {
		if pwd := os.Getenv("PWD"); filepath.IsAbs(pwd) {
			a, ea := os.Stat(pwd)
			b, eb := os.Stat(directory)
			if ea == nil && eb == nil && os.SameFile(a, b) {
				return vmname.AbsDir(pwd)
			}
		}
		// Ask the OS for the physical directory, including its on-disk case.
		// Only the child enters it, so terminal tools still see the caller.
		pwd := exec.Command(host.SystemTool("/bin/pwd"), "-P")
		pwd.Dir = directory
		physical, err := pwd.Output()
		if err != nil {
			return "", fmt.Errorf("resolve VM directory %q: %w", directory, err)
		}
		directory = strings.TrimSuffix(string(physical), "\n")
	}
	return vmname.AbsDir(directory)
}
