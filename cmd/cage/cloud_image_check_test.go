package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// deploy/cloud/build-guest.sh feeds containerInstallScript's output into the
// build container, then accepts the committed image only if the files it
// expects exist. Every file the acceptance step requires must be one the
// install scripts (or the build script itself) actually put there, otherwise a
// rename on the guest side fails every image build (#1651).
func TestCloudImageCheckRequiresOnlyFilesTheInstallScriptsWrite(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "deploy", "cloud", "build-guest.sh"))
	if err != nil {
		t.Fatal(err)
	}
	build := string(raw)
	start := strings.Index(build, "'test ! -s /etc/machine-id;")
	if start < 0 {
		t.Fatal("image acceptance command not found in build-guest.sh")
	}
	check := build[start:]
	check = check[:strings.Index(check, "\n")]

	var written strings.Builder
	for _, kind := range []string{"tools", "services"} {
		script, err := containerInstallScript(kind)
		if err != nil {
			t.Fatal(err)
		}
		written.WriteString(script)
	}
	installed := written.String()
	copied := regexp.MustCompile(`engine cp "\$cage_binary" "\$cage_container_id:([^"]+)"`).FindAllStringSubmatch(build, -1)

	required := regexp.MustCompile(`test -[sxf] (/[^;'\s]+)`).FindAllStringSubmatch(check, -1)
	if len(required) == 0 {
		t.Fatal("image acceptance checks no installed files")
	}
	for _, match := range required {
		path := match[1]
		ok := strings.Contains(installed, "tee "+path+" ")
		for _, cp := range copied {
			ok = ok || cp[1] == path
		}
		if !ok {
			t.Errorf("image acceptance requires %s, which neither the install scripts nor build-guest.sh write", path)
		}
	}
}
