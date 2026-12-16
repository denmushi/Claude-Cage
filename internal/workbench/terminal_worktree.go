package workbench

import (
	"errors"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/Lee-xeo/Claude-Cage/internal/paths"
)

// An opt-in Claude Code terminal can start in its own Git worktree using the
// official `claude --worktree <name>` flag. The CLI creates
// <repository>/.claude/worktrees/<name> on branch worktree-<name> and starts
// the session there; its SessionStart hook then reports that directory, which
// becomes the record's GuestWorkspace for every later reopen or handoff.
//
// The name is one literal argv element. It is a plain local name only: no PR
// or MR URL, no #number, no leading '-', no path separator, no dot or
// traversal, no whitespace or shell metacharacter, and not only digits.
var terminalWorktreeName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

var (
	errTerminalWorktreeName     = errors.New("独立工作树名称只能包含字母、数字、- 和 _，以字母或数字开头，最多 64 个字符，且不能全为数字")
	errTerminalWorktreeKind     = errors.New("只有新建的 Claude Code 终端可以使用独立工作树")
	errTerminalWorktreeLauncher = errors.New("独立工作树需要使用官方 claude 启动命令")
	errTerminalWorktreeGit      = errors.New("独立工作树需要在 Git 仓库根目录打开的项目中使用，当前项目不是 Git 仓库根目录")
	errTerminalWorktreeLost     = errors.New("未记录这段会话的独立工作树位置，已停止打开以免在主工作区继续。请刷新会话列表后重试")
	errTerminalWorktreeBusy     = errors.New("此项目已有同名工作树终端，请为新终端选择另一个名称")
)

func validTerminalWorktree(name string) bool {
	return terminalWorktreeName.MatchString(name) && strings.Trim(name, "0123456789") != ""
}

func generatedTerminalWorktree() string { return "task-" + randomToken()[:8] }

// normalizeTerminalWorktree accepts the worktree option of a new official
// Claude Code terminal. An empty requested name receives a generated one here,
// before any login, so a terminal that first completes a login keeps it.
func normalizeTerminalWorktree(input *terminalRequest, launcher string) error {
	if input.Worktree == nil {
		return nil
	}
	if input.Kind != "claude" || input.sharedID != "" || input.BackgroundLogin {
		return errTerminalWorktreeKind
	}
	if launcher != "claude" {
		return errTerminalWorktreeLauncher
	}
	name := *input.Worktree
	if name == "" {
		name = generatedTerminalWorktree()
	} else if !validTerminalWorktree(name) {
		return errTerminalWorktreeName
	}
	input.Worktree = &name
	return nil
}

// checkTerminalWorktreeProject rejects a host project that is not the root of
// a main Git working tree. Shared client folders are checked by the guest
// launcher instead, which reports the same refusal without starting Claude.
func checkTerminalWorktreeProject(workspace string) error {
	if isClientMountPath(workspace) {
		return nil
	}
	info, err := os.Lstat(filepath.Join(workspace, ".git"))
	if err != nil || !info.IsDir() {
		return errTerminalWorktreeGit
	}
	return nil
}

// The caller holds the lifecycle lock until the new session is published.
// This also covers concurrent creates before Claude puts the directory on disk.
func (m *terminalManager) worktreeInUse(workspace, name string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, terminal := range m.sessions {
		terminal.mu.Lock()
		inUse := !terminal.closed && paths.Equal(terminal.workspace, workspace) && strings.EqualFold(terminal.worktree, name)
		terminal.mu.Unlock()
		if inUse {
			return true
		}
	}
	return false
}

// terminalWorktreeRoot is the directory the official CLI creates for name in
// a repository whose root is the project directory base (guest path).
func terminalWorktreeRoot(base, name string) string {
	return strings.TrimRight(base, "/") + "/.claude/worktrees/" + name
}

// The guest checks the registered Git worktree before stopping a source
// process or opening its history. Only a fresh launch needs --worktree.
func (r *mobileRecord) bindTerminalWorktree(request map[string]any) {
	if r.Worktree != "" {
		request["worktree_root"] = terminalWorktreeRoot(guestPath(r.Workspace), r.Worktree)
	}
}

// terminalWorktreeLaunch chooses the guest directory and, only for a fresh
// launch whose worktree was never entered, the --worktree name. A session the
// CLI already reported inside its worktree reopens there without the flag; a
// resume or account handoff never carries the flag and never falls back to
// the base working tree.
func terminalWorktreeLaunch(record *mobileRecord, base string) (directory, worktree string, err error) {
	directory = record.GuestWorkspace
	if directory == "" {
		directory = base
	}
	if record.Worktree == "" {
		return directory, "", nil
	}
	if !validTerminalWorktree(record.Worktree) {
		return "", "", errTerminalWorktreeName
	}
	directory = path.Clean(directory)
	if path.IsAbs(directory) && cliWorkspaceWithin(directory, terminalWorktreeRoot(base, record.Worktree)) {
		return directory, "", nil
	}
	if record.Resume || record.ResumeTranscript != "" || directory != base {
		return "", "", errTerminalWorktreeLost
	}
	return base, record.Worktree, nil
}

// discoveredTerminalWorktree names the worktree of a CLI session first seen
// in a Cage worktree directory, such as the new session that /clear starts in
// the same terminal.
func discoveredTerminalWorktree(guestWorkspace, base string) string {
	prefix := strings.TrimRight(base, "/") + "/.claude/worktrees/"
	if base == "" || !strings.HasPrefix(guestWorkspace, prefix) {
		return ""
	}
	name, _, _ := strings.Cut(guestWorkspace[len(prefix):], "/")
	if !validTerminalWorktree(name) {
		return ""
	}
	return name
}
