package workbench

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTerminalWorktreeNameAcceptsOnlyPlainLocalNames(t *testing.T) {
	for _, name := range []string{"feature-auth", "a", "Fix_42", "x1", "cage-0123abcd", strings.Repeat("w", 64)} {
		if !validTerminalWorktree(name) {
			t.Errorf("rejected plain local name %q", name)
		}
	}
	for _, name := range []string{
		"", "-x", "--worktree", "-", "_x", "#12", "12", "007",
		"https://github.com/owner/repo/pull/12", "https://gitlab.com/o/r/-/merge_requests/3", "github.com/o/r",
		"a/b", `a\b`, "../x", "..", ".", "a.b", ".hidden", "a b", " a", "a\tb", "a\nb",
		"a;b", "a|b", "a&b", "$(id)", "`id`", "a'b", `a"b`, "a*b", "a?b", "a~b", "a:b", "a@b", "a{b}", "a=b",
		"ünicode", strings.Repeat("w", 65),
	} {
		if validTerminalWorktree(name) {
			t.Errorf("accepted unsafe worktree name %q", name)
		}
	}
}

func TestNormalizeTerminalWorktreeRequest(t *testing.T) {
	text := func(value string) *string { return &value }
	none := terminalRequest{Kind: "claude"}
	if err := normalizeTerminalWorktree(&none, "claude"); err != nil || none.Worktree != nil {
		t.Fatalf("a request without the option changed: %v %v", none.Worktree, err)
	}
	// A blank name is generated before any login so a completed login replays it.
	blank := terminalRequest{Kind: "claude", ClaudeAccountID: "login", Worktree: text("")}
	if err := normalizeTerminalWorktree(&blank, "claude"); err != nil || blank.Worktree == nil ||
		strings.Contains(strings.ToLower(*blank.Worktree), "cage") || !validTerminalWorktree(*blank.Worktree) {
		t.Fatalf("blank name not generated safely: %v %v", blank.Worktree, err)
	}
	again := terminalRequest{Kind: "claude", Worktree: text("")}
	_ = normalizeTerminalWorktree(&again, "claude")
	if *again.Worktree == *blank.Worktree {
		t.Fatal("generated names repeat")
	}
	named := terminalRequest{Kind: "claude", Worktree: text("feature-a")}
	if err := normalizeTerminalWorktree(&named, "claude"); err != nil || *named.Worktree != "feature-a" {
		t.Fatalf("valid name changed: %v %v", *named.Worktree, err)
	}
	for _, tc := range []struct {
		input    terminalRequest
		launcher string
		want     error
	}{
		{terminalRequest{Kind: "shell", Worktree: text("a")}, "claude", errTerminalWorktreeKind},
		{terminalRequest{Kind: "claude-login", Worktree: text("a")}, "claude", errTerminalWorktreeKind},
		{terminalRequest{Kind: "claude", BackgroundLogin: true, Worktree: text("a")}, "claude", errTerminalWorktreeKind},
		{terminalRequest{Kind: "claude", sharedID: "existing", Worktree: text("a")}, "claude", errTerminalWorktreeKind},
		{terminalRequest{Kind: "claude", Worktree: text("a")}, "ccs work", errTerminalWorktreeLauncher},
		{terminalRequest{Kind: "claude", Worktree: text("a")}, "claude --model sonnet", errTerminalWorktreeLauncher},
		{terminalRequest{Kind: "claude", Worktree: text("#12")}, "claude", errTerminalWorktreeName},
		{terminalRequest{Kind: "claude", Worktree: text("../a")}, "claude", errTerminalWorktreeName},
		{terminalRequest{Kind: "claude", Worktree: text("-a")}, "claude", errTerminalWorktreeName},
		{terminalRequest{Kind: "claude", Worktree: text(" ")}, "claude", errTerminalWorktreeName},
	} {
		input := tc.input
		if err := normalizeTerminalWorktree(&input, tc.launcher); !errors.Is(err, tc.want) {
			t.Errorf("%+v with %q: got %v, want %v", tc.input, tc.launcher, err, tc.want)
		}
	}
}

func TestCreateTerminalRejectsWorktreeOutsideNewOfficialClaude(t *testing.T) {
	s := testServer(t)
	name := "feature-a"
	if _, err := s.createTerminal(terminalRequest{Kind: "shell", Worktree: &name}); !errors.Is(err, errTerminalWorktreeKind) {
		t.Fatalf("shell accepted a worktree: %v", err)
	}
	bad := "https://github.com/o/r/pull/1"
	if _, err := s.createTerminal(terminalRequest{Kind: "claude", Worktree: &bad}); !errors.Is(err, errTerminalWorktreeName) {
		t.Fatalf("PR URL accepted: %v", err)
	}
	s.preferences.ClaudeTerminalCommand = "claude --dangerously-skip-permissions"
	if _, err := s.createTerminal(terminalRequest{Kind: "claude", Worktree: &name}); !errors.Is(err, errTerminalWorktreeLauncher) {
		t.Fatalf("custom launcher accepted a worktree: %v", err)
	}
}

func TestTerminalWorktreeProjectMustBeGitRoot(t *testing.T) {
	plain := t.TempDir()
	if err := checkTerminalWorktreeProject(plain); !errors.Is(err, errTerminalWorktreeGit) {
		t.Fatalf("non-Git project accepted: %v", err)
	}
	linked := t.TempDir()
	if err := os.WriteFile(filepath.Join(linked, ".git"), []byte("gitdir: /elsewhere\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := checkTerminalWorktreeProject(linked); !errors.Is(err, errTerminalWorktreeGit) {
		t.Fatalf("linked worktree or submodule accepted: %v", err)
	}
	repository := t.TempDir()
	if err := os.Mkdir(filepath.Join(repository, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := checkTerminalWorktreeProject(repository); err != nil {
		t.Fatalf("Git root rejected: %v", err)
	}
}

func TestTerminalWorktreeLaunchDirectory(t *testing.T) {
	const base = "/work/project"
	tree := base + "/.claude/worktrees/feature-a"
	for _, tc := range []struct {
		name            string
		record          mobileRecord
		directory, flag string
		err             error
	}{
		{name: "ordinary new", record: mobileRecord{}, directory: base},
		{name: "ordinary resume", record: mobileRecord{Resume: true, GuestWorkspace: base + "/src"}, directory: base + "/src"},
		{name: "fresh worktree", record: worktreeRecord("feature-a", "", false, ""), directory: base, flag: "feature-a"},
		{name: "never entered, no history", record: worktreeRecord("feature-a", base, false, ""), directory: base, flag: "feature-a"},
		{name: "entered, no history", record: worktreeRecord("feature-a", tree, false, ""), directory: tree},
		{name: "lost after changing directory", record: worktreeRecord("feature-a", base+"/other", false, ""), err: errTerminalWorktreeLost},
		{name: "resume", record: worktreeRecord("feature-a", tree, true, ""), directory: tree},
		{name: "resume in subdirectory", record: worktreeRecord("feature-a", tree+"/src", true, ""), directory: tree + "/src"},
		{name: "account handoff", record: worktreeRecord("feature-a", tree, false, "/h/history.jsonl"), directory: tree},
		{name: "resume without recorded worktree", record: worktreeRecord("feature-a", base, true, ""), err: errTerminalWorktreeLost},
		{name: "handoff without recorded worktree", record: worktreeRecord("feature-a", base, false, "/h/history.jsonl"), err: errTerminalWorktreeLost},
		{name: "other worktree", record: worktreeRecord("feature-a", base+"/.claude/worktrees/other", true, ""), err: errTerminalWorktreeLost},
		{name: "prefix of another name", record: worktreeRecord("feature-a", tree+"2", true, ""), err: errTerminalWorktreeLost},
		{name: "traversal outside worktree", record: worktreeRecord("feature-a", tree+"/../other", true, ""), err: errTerminalWorktreeLost},
		{name: "tampered name", record: worktreeRecord("../x", "", false, ""), err: errTerminalWorktreeName},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := tc.record
			directory, flag, err := terminalWorktreeLaunch(&record, base)
			if !errors.Is(err, tc.err) || err == nil && (directory != tc.directory || flag != tc.flag) {
				t.Fatalf("got (%q, %q, %v), want (%q, %q, %v)", directory, flag, err, tc.directory, tc.flag, tc.err)
			}
		})
	}
}

func TestTerminalWorktreeCannotBeStartedTwiceInSameProject(t *testing.T) {
	active := &terminalSession{workspace: "/projects/primary", worktree: "feature"}
	manager := &terminalManager{sessions: map[string]*terminalSession{"first": active}}
	if !manager.worktreeInUse("/projects/primary", "FEATURE") {
		t.Fatal("another terminal could request the existing worktree")
	}
	if manager.worktreeInUse("/projects/other", "feature") ||
		manager.worktreeInUse("/projects/primary", "another") {
		t.Fatal("an unrelated worktree was refused")
	}
	active.closed = true
	if manager.worktreeInUse("/projects/primary", "feature") {
		t.Fatal("a closed terminal still reserved the worktree")
	}
}

func worktreeRecord(name, guestWorkspace string, resume bool, transcript string) mobileRecord {
	record := mobileRecord{GuestWorkspace: guestWorkspace, Resume: resume, ResumeTranscript: transcript}
	record.Worktree = name
	return record
}

func TestDiscoveredTerminalWorktree(t *testing.T) {
	const base = "/work/project"
	for _, tc := range [][2]string{
		{base, ""},
		{base + "/src", ""},
		{base + "/.claude/worktrees/feature-a", "feature-a"},
		{base + "/.claude/worktrees/feature-a/src", "feature-a"},
		{base + "/.claude/worktrees/bad.name", ""},
		{"/elsewhere/.claude/worktrees/feature-a", ""},
	} {
		if got := discoveredTerminalWorktree(tc[0], base); got != tc[1] {
			t.Errorf("%s: got %q, want %q", tc[0], got, tc[1])
		}
	}
}

func TestTerminalSummaryCarriesWorktreeName(t *testing.T) {
	session := newTerminalSession(nil)
	session.kind, session.worktree = "claude", "feature-a"
	close(session.done)
	if session.summary()["worktree"] != "feature-a" {
		t.Fatal("terminal summary omitted the worktree name")
	}
	record := mobileRecord{}
	record.Worktree = "feature-a"
	if record.summary().Worktree != "feature-a" || record.snapshot().Worktree != "feature-a" {
		t.Fatal("session list or view omitted the worktree name")
	}
}
