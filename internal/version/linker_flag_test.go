package version

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The version is set when linking, by naming this package's variable in full.
// A build script that names it under another module path still builds, and
// the program it makes reports no version.
func TestBuildScriptsNameThisModuleForTheVersion(t *testing.T) {
	const root = "../.."
	mod, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	declared := regexp.MustCompile(`(?m)^module (\S+)$`).FindSubmatch(mod)
	if declared == nil {
		t.Fatal("go.mod declares no module")
	}
	module := string(declared[1])
	var files []string
	for _, pattern := range []string{"Makefile", "scripts/*.sh", "scripts/*.ps1", "scripts/*.mjs", ".github/workflows/*.yml"} {
		matches, err := filepath.Glob(filepath.Join(root, pattern))
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, matches...)
	}
	flag := regexp.MustCompile(`-X ([^\s"'=]+)/internal/version\.Version`)
	set := 0
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, match := range flag.FindAllSubmatch(data, -1) {
			set++
			if string(match[1]) != module {
				t.Errorf("%s sets the version of %s, which is not this module (%s)", strings.TrimPrefix(file, root+"/"), match[1], module)
			}
		}
	}
	if set == 0 {
		t.Fatal("no build script sets the version: this test no longer finds them")
	}
}
