package workbench

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// Set CAGE_TEST_LOCAL_CODEX to exercise the installed CLI and model.
func TestLocalCodexConversation(t *testing.T) {
	if os.Getenv("CAGE_TEST_LOCAL_CODEX") != "1" {
		t.Skip("requires installed Codex and a signed-in account")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	want := hex.EncodeToString(nonce[:])
	if err := os.WriteFile(filepath.Join(root, "marker.txt"), []byte(want), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	session, err := startCodexConversation(ctx, localCodex(), root)
	if err != nil {
		t.Fatal(err)
	}
	defer session.close()
	first, err := session.ask("Read marker.txt in the assigned project. Reply with only its contents.")
	if err != nil || strings.TrimSpace(first) != want {
		t.Fatalf("first answer matched=%t, error=%v", first == want, err)
	}
	second, err := session.ask("Without reading any files again, reply with only the last four characters of your previous answer.")
	if err != nil || strings.TrimSpace(second) != want[len(want)-4:] {
		t.Fatalf("follow-up matched=%t, error=%v", second == want[len(want)-4:], err)
	}
}

func TestCodexAppServerArgsSelectDefaultPermissions(t *testing.T) {
	for _, tc := range []struct {
		computerUse bool
		want        string
	}{{false, `default_permissions="delegated"`}, {true, `sandbox_mode="workspace-write"`}} {
		args := codexAppServerArgs(t.TempDir(), tc.computerUse)
		found := false
		for i := 0; i+1 < len(args); i++ {
			if args[i] == "-c" && args[i+1] == tc.want {
				found = true
			}
		}
		if !found {
			t.Fatalf("computerUse=%v: %q missing from %q", tc.computerUse, tc.want, args)
		}
		if n := len(args); n < 3 || strings.Join(args[n-3:], " ") != "app-server --listen stdio://" {
			t.Fatalf("computerUse=%v: app-server must be the last command: %q", tc.computerUse, args)
		}
	}
}

func runTestCodexEnvHelper(outPath string) {
	data, err := json.Marshal(os.Environ())
	if err == nil {
		_ = os.WriteFile(outPath, data, 0600)
	}
	scanner := bufio.NewScanner(os.Stdin)
	if scanner.Scan() {
		_, _ = os.Stdout.WriteString(`{"id":1,"error":{"message":"env captured"}}` + "\n")
	}
}

func TestStartCodexConversationPassesLoopbackNoProxy(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	project := t.TempDir()
	for _, tc := range []struct {
		name     string
		noProxy  string
		lower    string
		wantList []string
	}{
		{
			name:     "unset_in_gui_session",
			wantList: []string{"127.0.0.1", "localhost", "::1"},
		},
		{
			name:     "preserves_existing_custom_hosts",
			noProxy:  "corp.internal, 127.0.0.1",
			wantList: []string{"corp.internal", "127.0.0.1", "localhost", "::1"},
		},
		{
			name:     "preserves_wildcard",
			noProxy:  "*",
			wantList: []string{"*"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "env.json")
			t.Setenv("TEST_CODEX_ENV_OUT", out)
			t.Setenv("CAGE_TEST_HIDDEN", "secret")
			t.Setenv("NO_PROXY", tc.noProxy)
			if runtime.GOOS != "windows" {
				t.Setenv("no_proxy", tc.lower)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			_, _ = startCodexConversation(ctx, exe, project)
			raw, err := os.ReadFile(out)
			if err != nil {
				t.Fatalf("child codex process did not capture env: %v", err)
			}
			var gotEnv []string
			if err := json.Unmarshal(raw, &gotEnv); err != nil {
				t.Fatal(err)
			}
			wantValue := strings.Join(tc.wantList, ",")
			var gotUpper, gotLower string
			var hasUpper, hasLower bool
			for _, entry := range gotEnv {
				k, v, ok := strings.Cut(entry, "=")
				if !ok {
					continue
				}
				if k == "CAGE_TEST_HIDDEN" {
					t.Fatalf("app env leaked to codex child: %q", entry)
				}
				switch k {
				case "NO_PROXY":
					hasUpper, gotUpper = true, v
				case "no_proxy":
					hasLower, gotLower = true, v
				}
			}
			if !hasUpper || gotUpper != wantValue {
				t.Fatalf("NO_PROXY = %q (present=%v), want %q", gotUpper, hasUpper, wantValue)
			}
			if runtime.GOOS != "windows" && (!hasLower || gotLower != wantValue) {
				t.Fatalf("no_proxy = %q (present=%v), want %q", gotLower, hasLower, wantValue)
			}
		})
	}
}

func TestCodexEnvForOS(t *testing.T) {
	for _, tc := range []struct {
		name string
		goos string
		in   []string
		want []string
	}{
		{
			name: "darwin_gui_without_no_proxy",
			goos: "darwin",
			in:   []string{"HOME=/Users/a", "CAGE_UPDATE_CONFIRMATION=1", "CLAUDE_CAGE_CONFIG=/x"},
			want: []string{"HOME=/Users/a", "NO_PROXY=127.0.0.1,localhost,::1", "no_proxy=127.0.0.1,localhost,::1"},
		},
		{
			name: "linux_merges_upper_and_lower_without_duplicates",
			goos: "linux",
			in:   []string{"HOME=/home/a", "NO_PROXY=a.internal, LOCALHOST", "no_proxy=b.internal,127.0.0.1"},
			want: []string{"HOME=/home/a", "NO_PROXY=a.internal,LOCALHOST,b.internal,127.0.0.1,::1", "no_proxy=a.internal,LOCALHOST,b.internal,127.0.0.1,::1"},
		},
		{
			name: "windows_single_key_and_drive_var_preserved",
			goos: "windows",
			in:   []string{"=C:=C:\\work", "USERPROFILE=C:\\Users\\a", "No_Proxy=corp.local"},
			want: []string{"=C:=C:\\work", "USERPROFILE=C:\\Users\\a", "NO_PROXY=corp.local,127.0.0.1,localhost,::1"},
		},
		{
			name: "wildcard_preserved",
			goos: "darwin",
			in:   []string{"HOME=/Users/a", "NO_PROXY=*"},
			want: []string{"HOME=/Users/a", "NO_PROXY=*", "no_proxy=*"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := codexEnvForOS(tc.in, tc.goos)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("codexEnvForOS(%q, %q) = %q, want %q", tc.in, tc.goos, got, tc.want)
			}
		})
	}
}
