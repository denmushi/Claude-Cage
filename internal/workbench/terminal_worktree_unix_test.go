//go:build !windows

package workbench

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"al.essio.dev/pkg/shellescape"
	"github.com/google/uuid"
)

// The managed launch payload carries the worktree name only for a fresh
// launch. Reopen, resume and account handoff start in the worktree the CLI
// reported, without the flag, and never in the base working tree instead.
func TestTerminalConversationWorktreeLaunchAndReopen(t *testing.T) {
	s, _, project := metadataFixture(t)
	home, _ := filepath.EvalSymlinks(t.TempDir())
	mobileTestSSH(t, s, home, []string{"HOME=" + home, "PATH=/usr/bin:/bin:/usr/local/bin"})
	base := guestPath(project)
	tree := base + "/.claude/worktrees/feature-a"
	startsIn := func(script, directory string) bool {
		return strings.HasPrefix(script, "cd "+shellescape.Quote(directory)+" && ")
	}
	load := func(id string) *mobileRecord {
		t.Helper()
		s.mobileCLI.mu.Lock()
		defer s.mobileCLI.mu.Unlock()
		record, err := s.mobileCLI.record(s.profile, id)
		if err != nil {
			t.Fatal(err)
		}
		return record
	}
	save := func(record *mobileRecord) {
		t.Helper()
		if err := writePrivate(mobileRecordPath(s.profile, record.ID), record); err != nil {
			t.Fatal(err)
		}
	}

	// An ordinary terminal is unaffected.
	script, plain, err := s.prepareTerminalConversation(project, claudeSelection{}, "", nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(script, `"worktree"`) || plain.Worktree != "" || !startsIn(script, base) {
		t.Fatalf("ordinary launch changed: %s", script)
	}

	// Fresh: one literal name in the payload, started from the base tree.
	script, record, err := s.prepareTerminalConversation(project, claudeSelection{}, "", nil, "", "feature-a")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(script, `"worktree":"feature-a"`) || strings.Contains(script, `"resume":`) || !startsIn(script, base) {
		t.Fatalf("fresh worktree launch: %s", script)
	}
	stored := load(record.ID)
	if stored.Worktree != "feature-a" || stored.GuestWorkspace != base || stored.summary().Worktree != "feature-a" {
		t.Fatalf("worktree metadata not persisted: %+v", stored)
	}

	// The SessionStart hook reported the worktree and history exists.
	stored.GuestWorkspace, stored.Resume = tree, true
	save(stored)
	script, _, err = s.prepareTerminalConversation(project, claudeSelection{}, stored.ID, nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(script, `"worktree"`) || !strings.Contains(script, `"worktree_root":"`+tree+`"`) || !strings.Contains(script, `"resume":`) || !startsIn(script, tree) {
		t.Fatalf("resume must run in the worktree without --worktree: %s", script)
	}
	if again := load(stored.ID); again.Worktree != "feature-a" || again.GuestWorkspace != tree {
		t.Fatalf("reopen lost the worktree: %+v", again)
	}

	// A prepared account handoff resumes the frozen history in the worktree.
	stored = load(stored.ID)
	stored.Resume, stored.ResumeTranscript = false, filepath.Join(home, "history.jsonl")
	stored.Switch = &claudeAccountSwitch{ID: uuid.NewString(), Phase: "prepared"}
	save(stored)
	script, _, err = s.prepareTerminalConversation(project, claudeSelection{}, stored.ID, nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(script, `"worktree"`) || !strings.Contains(script, `"worktree_root":"`+tree+`"`) || !strings.Contains(script, `"resume_transcript"`) || !startsIn(script, tree) {
		t.Fatalf("handoff must run in the worktree without --worktree: %s", script)
	}

	// History whose worktree location was never recorded is not resumed in the base tree.
	stored = load(stored.ID)
	stored.GuestWorkspace, stored.Resume, stored.ResumeTranscript, stored.Switch = base, true, "", nil
	save(stored)
	connection := stored.Connection
	if _, _, err = s.prepareTerminalConversation(project, claudeSelection{}, stored.ID, nil, "", ""); !errors.Is(err, errTerminalWorktreeLost) {
		t.Fatalf("resumed outside the worktree: %v", err)
	}
	if again := load(stored.ID); again.Connection != connection || again.GuestWorkspace != base {
		t.Fatal("refused reopen changed the record")
	}

	// An existing conversation cannot be given a different worktree.
	if _, _, err = s.prepareTerminalConversation(project, claudeSelection{}, stored.ID, nil, "", "other"); !errors.Is(err, errTerminalWorktreeKind) {
		t.Fatalf("existing conversation accepted a new worktree: %v", err)
	}
}
