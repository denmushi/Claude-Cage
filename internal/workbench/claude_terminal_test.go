package workbench

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
)

func TestClaudeTerminalRunsSavedCommandOnceAndReturnsToShell(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("guest Bash integration runs on Unix")
	}
	dir := filepath.Join(t.TempDir(), "project with ' quotes")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	command := `printf '%s\n' 'argument with spaces; $(not-executed)' >> command-result`
	cmd := exec.Command("bash", "-c", terminalScript(dir, "claude", command, ""))
	cmd.Env = append(os.Environ(), "HOME="+t.TempDir())
	cmd.Stdin = strings.NewReader("printf shell-returned > shell-result\nexit\n")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	b, err := os.ReadFile(filepath.Join(dir, "command-result"))
	if err != nil || string(b) != "argument with spaces; $(not-executed)\n" {
		t.Fatalf("startup command quoting/repetition: %q, %v", b, err)
	}
	b, err = os.ReadFile(filepath.Join(dir, "shell-result"))
	if err != nil || string(b) != "shell-returned" {
		t.Fatalf("terminal did not return to shell: %q, %v", b, err)
	}
}

// The guest helper, the account helper and the workbench must agree on the
// exact notice: the workbench localizes it as one message key.
func TestMissingCLINoticeIsSharedByGuestHelpers(t *testing.T) {
	account, err := os.ReadFile("../cage/claude-account.py")
	if err != nil {
		t.Fatal(err)
	}
	for name, source := range map[string]string{"cli_channel.py": cliChannelHelper, "claude-account.py": string(account)} {
		if !strings.Contains(source, `"`+claudeMissingMessage+`"`) {
			t.Errorf("%s does not print the shared missing-CLI notice", name)
		}
	}
}

// A guest whose executable an interrupted update removed reports that before
// binding any identity, so the session resumes after reinstalling.
func TestMobileTurnReportsMissingCLIWithoutBinding(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the identity launcher checks the CLI on its Linux guest")
	}
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 unavailable")
	}
	// Only the interpreter's directory is searched besides ~/.local/bin.
	search := filepath.Dir(python)
	if _, err := os.Stat(filepath.Join(search, "claude")); err == nil {
		t.Skip("a system-wide claude shares the interpreter's directory")
	}
	session := "00000000-0000-4000-8000-000000000000"
	for _, prefix := range [][]string{{"claude"}, {"env", "ACCOUNT_SUBJECT=" + strings.Repeat("a", 64), "/usr/local/libexec/claude-account", "run", "default"}} {
		for _, args := range [][]string{{"--setting-sources", "user", "--session-id", session}, {"--setting-sources", "user", "--resume", session}} {
			home := t.TempDir()
			// A dangling link is what an interrupted self-update leaves behind.
			if err := os.MkdirAll(filepath.Join(home, ".local/bin"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(home, "removed-version"), filepath.Join(home, ".local/bin/claude")); err != nil {
				t.Fatal(err)
			}
			argv := mobileIdentityCommand(prefix, args)
			cmd := exec.Command(argv[0], argv[1:]...)
			cmd.Dir = home
			cmd.Env = []string{"HOME=" + home, "PATH=" + search}
			out, err := cmd.Output()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 2 || strings.TrimSpace(string(out)) != `{"type": "system", "subtype": "cage_cli_missing"}` {
				t.Fatalf("%v %v: %q %v", prefix[0], args, out, err)
			}
			if _, err := os.Stat(filepath.Join(home, ".local/share/workbench/mobile-cli-identities")); !os.IsNotExist(err) {
				t.Fatalf("a missing CLI bound the session identity: %v", err)
			}
		}
	}
}

func TestNewTerminalReceivesRegisteredID(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("guest Bash integration runs on Unix")
	}
	work := t.TempDir()
	inherited := strings.Repeat("a", 32)
	registered := strings.Repeat("b", 32)
	for _, tc := range []struct{ name, id, want string }{
		{"tracked", registered, registered},
		{"untracked", "", inherited},
	} {
		t.Run(tc.name, func(t *testing.T) {
			script := terminalEnvironment(work, tc.id) + `bash -c 'printf %s "$TERM_SESSION_ID"'`
			cmd := exec.Command("bash", "-c", script)
			cmd.Env = append(os.Environ(), "TERM_SESSION_ID="+inherited)
			got, err := cmd.Output()
			if err != nil || string(got) != tc.want {
				t.Fatalf("guest terminal ID %q, want %q: %v", got, tc.want, err)
			}
		})
	}
}

func TestClaudeTerminalPreferenceValidationAndPersistence(t *testing.T) {
	s := testServer(t)
	cfg, _ := cage.Load(s.configPath)
	if settingsView(cfg, s.preferences).ClaudeTerminalCommand != "claude" {
		t.Fatal("missing default")
	}
	input := settingsView(cfg, s.preferences)
	input.ClaudeTerminalCommand = "claude --continue --model sonnet"
	_, p, err := proposedSettings(input, cfg, s.profile)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.apply(savedProfile{cfg, p}, true); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(s.profile, "workbench.json"))
	if err != nil || !strings.Contains(string(data), input.ClaudeTerminalCommand) {
		t.Fatalf("command not saved: %v", err)
	}
	after, _ := cage.Load(s.configPath)
	if after != cfg {
		t.Fatal("terminal preference modified environment configuration")
	}
	for _, bad := range []string{"claude\nexit", "claude\r", "claude\x00", strings.Repeat("x", 4097)} {
		input.ClaudeTerminalCommand = bad
		if _, _, err := proposedSettings(input, cfg, s.profile); err == nil {
			t.Fatal("invalid command accepted")
		}
	}
}

func TestClaudeLoginOutputNeverEntersReconnectHistory(t *testing.T) {
	var manager terminalManager
	t.Cleanup(manager.close)
	selection := claudeSelection{ID: "aaaaaaaaaaaaaaaaaaaaaaaa", GuestID: "aaaaaaaaaaaaaaaaaaaaaaaa"}
	session, err := manager.startSession(terminalChildCommand("echo"), "/project", "claude-login", selection, nil)
	if err != nil {
		t.Fatal(err)
	}
	view := session.subscribe()
	defer view.Close()
	if err = session.enqueueInput(context.Background(), terminalInputLine("private-login-code")); err != nil {
		t.Fatal(err)
	}
	readTerminalUntil(t, view, "child:private-login-code")
	observation := session.subscribe()
	defer observation.Close()
	if strings.Contains(string(observation.History), "private-login-code") || len(session.history) != 0 {
		t.Fatal("login output was retained for reconnect")
	}
	if session.summary()["claude_account_id"] != selection.ID || session.summary()["claude_account_source"] != "managed" {
		t.Fatal("terminal lost its original account binding")
	}
	if again, err := manager.existingClaudeLogin(session.claudeAccountID, true); err != nil || again != session {
		t.Fatal("repeated login did not reattach to the same PTY")
	}
	if _, err := manager.existingClaudeLogin(session.claudeAccountID, false); err == nil {
		t.Fatal("started a Claude terminal while its profile is changing identity")
	}
}

func TestManagedTerminalPreservesTheSelectedProfileInTheGuestShell(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("guest Bash integration runs on Unix")
	}
	home := t.TempDir()
	const managed = "111111111111111111111111"
	// An environment not yet updated keeps the data under the former name.
	former := t.TempDir()
	if err := os.MkdirAll(former+"/.local/share/cage/claude-accounts", 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ home, guestID, want string }{
		{home, "default", home + "/custom-config"},
		{home, managed, home + "/.local/share/workbench/claude-accounts/" + managed + "/config"},
		{former, managed, former + "/.local/share/cage/claude-accounts/" + managed + "/config"},
	} {
		home := tc.home
		work := t.TempDir()
		cmd := exec.Command("bash", "-c", managedClaudeTerminalScript(work, `printf '%s' "$CLAUDE_CONFIG_DIR/$ACCOUNT_PROFILE_ID/$ACCOUNT_SUBJECT" > observed`, tc.guestID, "expected", false, ""))
		cmd.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "CLAUDE_CONFIG_DIR=" + home + "/custom-config"}
		cmd.Stdin = strings.NewReader("exit\n")
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("guest launch: %v: %s", err, b)
		}
		b, err := os.ReadFile(filepath.Join(work, "observed"))
		if err != nil || string(b) != tc.want+"/"+tc.guestID+"/expected" {
			t.Fatalf("profile override or subject lost: %s, %v", b, err)
		}
	}
}

func TestClaudeTerminalSourceSurvivesAdoptingAnIndependentProfile(t *testing.T) {
	var manager terminalManager
	t.Cleanup(manager.close)
	account := claudeSelection{ID: "aaaaaaaaaaaaaaaaaaaaaaaa", GuestID: "default"}
	original, err := manager.startSession(terminalChildCommand("echo"), "/project", "claude", account, nil)
	if err != nil {
		t.Fatal(err)
	}
	account.GuestID = "bbbbbbbbbbbbbbbbbbbbbbbb"
	adopted, err := manager.startSession(terminalChildCommand("echo"), "/project", "claude", account, nil)
	if err != nil {
		t.Fatal(err)
	}
	if original.summary()["claude_account_source"] != "default" || adopted.summary()["claude_account_source"] != "managed" ||
		original.summary()["claude_account_id"] != adopted.summary()["claude_account_id"] {
		t.Fatal("adoption changed an existing terminal's account source")
	}
}

func TestDefaultClaudeProbeUsesRegularLoginEnvironment(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("guest Bash integration runs on Unix")
	}
	home := t.TempDir()
	profile := "echo startup-banner\nexport CAGE_FIXTURE_AUTH=shell-route\n"
	if err := os.WriteFile(filepath.Join(home, ".bash_profile"), []byte(profile), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "show-environment"), []byte("#!/bin/sh\nprintf '%s' \"$CAGE_FIXTURE_AUTH|$PWD|$1|$2\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	script := strings.Replace(claudeSnapshotCommand("default"), "/usr/local/libexec/claude-account", `"$HOME/show-environment"`, 1)
	cmd := exec.Command("bash", "-c", script)
	cmd.Dir = t.TempDir()
	cmd.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH")}
	b, err := cmd.Output()
	realHome, _ := filepath.EvalSymlinks(home)
	if err != nil || (string(b) != "shell-route|"+home+"|snapshot|default" && string(b) != "shell-route|"+realHome+"|snapshot|default") {
		t.Fatalf("login env or guest JSON stream changed: %q, %v", b, err)
	}
}
