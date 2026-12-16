package hostbridge

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/paths"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func startHostModeBridge(t *testing.T, protected ...string) (*Bridge, string) {
	t.Helper()
	defaultDir := t.TempDir()
	token, err := NewToken()
	if err != nil {
		t.Fatal(err)
	}
	jobs := NewJobs()
	t.Cleanup(jobs.Close)
	bridge, err := Start(token, Command{
		Jobs:        jobs,
		AllowAnyDir: true,
		DefaultDir:  func() string { return defaultDir },
		ProtectedDirs: func() []string {
			return protected
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = bridge.Close() })
	return bridge, defaultDir
}

func callToolJSON[Out any](t *testing.T, bridge *Bridge, name string, args any) (Out, *mcp.CallToolResult) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	session, err := bridge.connect(ctx, bridge.Token())
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	var out Out
	if !result.IsError && result.StructuredContent != nil {
		raw, _ := json.Marshal(result.StructuredContent)
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
	}
	return out, result
}

func TestHostModeCommandRunsWithoutAnyProjectAndSupportsStdinEnv(t *testing.T) {
	bridge, _ := startHostModeBridge(t)
	anywhere := t.TempDir()

	var cmd string
	if runtime.GOOS == "windows" {
		cmd = `$inputText = [Console]::In.ReadToEnd(); Write-Output "$env:HOST_AGENT_TAG|$inputText"`
	} else {
		cmd = `printf '%s|%s' "$HOST_AGENT_TAG" "$(cat)"`
	}

	out, res := callToolJSON[commandOutput](t, bridge, "run_command", commandInput{
		Command: cmd,
		Dir:     anywhere,
		Stdin:   "hello-from-stdin",
		Env:     map[string]string{"HOST_AGENT_TAG": "codex-collab"},
	})
	if res.IsError || out.ExitCode != 0 {
		t.Fatalf("run_command failed: err=%v out=%+v", res.IsError, out)
	}
	if !strings.Contains(out.Output, "codex-collab|hello-from-stdin") {
		t.Fatalf("unexpected output: %q", out.Output)
	}
}

func TestHostModeCommandUsesCurrentProjectOrHome(t *testing.T) {
	home, other, active := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	c := Command{
		AllowAnyDir: true,
		Dirs:        func() []string { return []string{other, active} },
	}
	for _, tc := range []struct {
		name, current, requested, dir string
		inProject                     bool
	}{
		{"active shared project", active, "", active, true},
		{"no active host project", "", "", home, false},
		{"explicit shared directory", "", other, other, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c.DefaultDir = func() string { return tc.current }
			wantDir, err := paths.Resolve(tc.dir)
			if err != nil {
				t.Fatal(err)
			}
			wantProject := ""
			if tc.inProject {
				wantProject = wantDir
			}
			dir, project, err := c.resolveDir(tc.requested)
			if err != nil || dir != wantDir || project != wantProject {
				t.Fatalf("resolveDir(%q) = %q, %q, %v; want %q, %q", tc.requested, dir, project, err, wantDir, wantProject)
			}
		})
	}
}

func TestHostModeToolsAreCompletelyNeutral(t *testing.T) {
	bridge, _ := startHostModeBridge(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	session, err := bridge.connect(ctx, bridge.Token())
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()

	tools, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{}
	for _, name := range CommandTools(true, true) {
		want[name] = false
	}
	for _, tool := range tools.Tools {
		if word, found := CheckWording(tool); found {
			t.Errorf("tool %s leaked reserved word %q", tool.Name, word)
		}
		if _, ok := want[tool.Name]; ok {
			want[tool.Name] = true
		}
	}
	for name, seen := range want {
		if !seen {
			t.Errorf("expected tool %q was not registered", name)
		}
	}

	prompts, err := session.ListPrompts(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(prompts.Prompts) != 1 || prompts.Prompts[0].Name != "commands" {
		t.Fatalf("prompts = %+v", prompts.Prompts)
	}
	if word, found := CheckPromptWording(prompts.Prompts[0]); found {
		t.Fatalf("prompt leaked reserved word %q", word)
	}
	got, err := session.GetPrompt(ctx, &mcp.GetPromptParams{
		Name:      "commands",
		Arguments: map[string]string{"request": "inspect desktop"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if word, found := CheckPromptResultWording(got); found {
		t.Fatalf("prompt result leaked reserved word %q", word)
	}
}

func TestHostModeFileToolsReadWriteEditListSearch(t *testing.T) {
	bridge, _ := startHostModeBridge(t)
	root := t.TempDir()
	target := filepath.Join(root, "nested", "notes.txt")

	// 1. Write (creates parent directories)
	wOut, wRes := callToolJSON[writeLocalFileOutput](t, bridge, "write_local_file", writeLocalFileInput{
		Path:    target,
		Content: "alpha\nbeta\ngamma\nbeta\n",
	})
	if wRes.IsError || !wOut.Created || wOut.BytesWritten != len("alpha\nbeta\ngamma\nbeta\n") {
		t.Fatalf("write failed: res=%v out=%+v", wRes, wOut)
	}

	// 2. Append
	aOut, aRes := callToolJSON[writeLocalFileOutput](t, bridge, "write_local_file", writeLocalFileInput{
		Path:    target,
		Content: "delta\n",
		Append:  true,
	})
	if aRes.IsError || aOut.Created {
		t.Fatalf("append failed: res=%v out=%+v", aRes, aOut)
	}

	// 3. Read with line range
	rOut, rRes := callToolJSON[readLocalFileOutput](t, bridge, "read_local_file", readLocalFileInput{
		Path:      target,
		StartLine: 2,
		EndLine:   4,
	})
	if rRes.IsError || rOut.Content != "beta\ngamma\nbeta" || rOut.TotalLines != 5 {
		t.Fatalf("read failed: res=%v out=%+v", rRes, rOut)
	}

	// 4. Edit: ambiguous without replace_all fails, succeeds with replace_all
	if _, eRes := callToolJSON[editLocalFileOutput](t, bridge, "edit_local_file", editLocalFileInput{
		Path:    target,
		OldText: "beta",
		NewText: "BETA",
	}); !eRes.IsError {
		t.Fatal("ambiguous edit unexpectedly succeeded")
	}
	eOut, eRes := callToolJSON[editLocalFileOutput](t, bridge, "edit_local_file", editLocalFileInput{
		Path:       target,
		OldText:    "beta",
		NewText:    "BETA",
		ReplaceAll: true,
	})
	if eRes.IsError || eOut.Replacements != 2 {
		t.Fatalf("edit replace_all failed: res=%v out=%+v", eRes, eOut)
	}

	// 5. Binary file is rejected by read_local_file
	binFile := filepath.Join(root, "blob.bin")
	if err := os.WriteFile(binFile, []byte{0x89, 'P', 'N', 'G', 0x00, 0x01}, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, bRes := callToolJSON[readLocalFileOutput](t, bridge, "read_local_file", readLocalFileInput{Path: binFile}); !bRes.IsError {
		t.Fatal("binary file read was not rejected")
	}

	// 6. List directory recursively with pattern
	lOut, lRes := callToolJSON[listLocalDirOutput](t, bridge, "list_local_dir", listLocalDirInput{
		Path:     root,
		MaxDepth: 3,
		Pattern:  "*.txt",
	})
	if lRes.IsError || len(lOut.Entries) != 1 || lOut.Entries[0].Name != "notes.txt" {
		t.Fatalf("list failed: res=%v out=%+v", lRes, lOut)
	}

	// 7. Search files by text and regex
	sOut, sRes := callToolJSON[searchLocalFilesOutput](t, bridge, "search_local_files", searchLocalFilesInput{
		Dir:   root,
		Query: "BETA",
		Glob:  "*.txt",
	})
	if sRes.IsError || len(sOut.Matches) != 2 || sOut.Matches[0].Line != 2 || sOut.Matches[1].Line != 4 {
		t.Fatalf("search failed: res=%v out=%+v", sRes, sOut)
	}
}

func TestHostModeProtectsProfileDirectoriesAndSymlinks(t *testing.T) {
	protected := t.TempDir()
	secret := filepath.Join(protected, "secrets.json")
	if err := os.WriteFile(secret, []byte(`{"token":"top-secret"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	bridge, _ := startHostModeBridge(t, protected)

	if _, res := callToolJSON[readLocalFileOutput](t, bridge, "read_local_file", readLocalFileInput{Path: secret}); !res.IsError {
		t.Fatal("protected file was readable")
	}
	if _, res := callToolJSON[writeLocalFileOutput](t, bridge, "write_local_file", writeLocalFileInput{
		Path:    filepath.Join(protected, "sub", "pwn.txt"),
		Content: "bad",
	}); !res.IsError {
		t.Fatal("protected directory was writable")
	}
	if _, res := callToolJSON[listLocalDirOutput](t, bridge, "list_local_dir", listLocalDirInput{Path: protected}); !res.IsError {
		t.Fatal("protected directory was listable")
	}
	if _, res := callToolJSON[commandOutput](t, bridge, "run_command", commandInput{Command: "echo hi", Dir: protected}); !res.IsError {
		t.Fatal("run_command accepted protected directory as dir")
	}

	// Symlink escape into protected dir must also be blocked on write and read.
	outside := t.TempDir()
	link := filepath.Join(outside, "escape")
	if err := os.Symlink(protected, link); err != nil {
		t.Skip("symlinks unavailable:", err)
	}
	if _, res := callToolJSON[readLocalFileOutput](t, bridge, "read_local_file", readLocalFileInput{
		Path: filepath.Join(link, "secrets.json"),
	}); !res.IsError {
		t.Fatal("symlink escape read into protected dir succeeded")
	}
	if _, res := callToolJSON[writeLocalFileOutput](t, bridge, "write_local_file", writeLocalFileInput{
		Path:    filepath.Join(link, "newfile.txt"),
		Content: "bad",
	}); !res.IsError {
		t.Fatal("symlink escape write into protected dir succeeded")
	}
}
