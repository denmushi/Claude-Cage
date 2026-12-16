package workbench

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"al.essio.dev/pkg/shellescape"
	"github.com/Lee-xeo/Claude-Cage/internal/cliconversation"
	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
)

const terminalLimit = 12

var (
	errTerminalsClosed  = errors.New("后台正在退出，请重新打开 Cage。")
	errTerminalBusy     = errors.New("环境正在执行其他操作")
	errTerminalNotReady = errors.New("环境尚未就绪或正在重启")
	errTerminalLimit    = fmt.Errorf("最多同时运行 %d 个终端，请先关闭或归档不用的会话", terminalLimit)
	errTerminalStart    = errors.New("无法创建终端连接")
)

// dismissOnExit is read after the process exits normally; when it reports
// true the ended session is removed instead of staying listed.
type terminalRequest struct {
	browserInstanceID string
	programStatusID   string
	BackgroundLogin   bool    `json:"background_login,omitempty"`
	LoginProxyNode    *string `json:"login_proxy_node,omitempty"`
	Workspace         string  `json:"workspace"`
	Kind              string  `json:"kind"`
	ClaudeAccountID   string  `json:"claude_account_id"`
	AutoHandoff       *bool   `json:"auto_handoff,omitempty"`
	// Worktree opts a new official Claude Code terminal into its own Git
	// worktree. Absent means none; "" asks for a generated local name.
	Worktree       *string `json:"worktree,omitempty"`
	loginDraft     *claudeSelection
	afterLogin     *terminalSession
	sharedID       string
	requestContext context.Context
	hostInput      bool
	dismissOnExit  func() bool
}

// terminalManager owns host PTYs; subscriptions only borrow their output. The
// manager serializes process creation with closure so no process can be
// published after shutdown has collected the sessions it needs to close.
type terminalManager struct {
	mu       sync.Mutex
	sessions map[string]*terminalSession
	sequence int
	closed   bool
	workers  sync.WaitGroup
	exits    atomic.Uint64 // finished sessions, for cached session lists
}

func (m *terminalManager) startSession(cmd *exec.Cmd, workspace, kind string, selection claudeSelection, finished func(*terminalSession)) (*terminalSession, error) {
	return m.startSessionWithPTY(cmd, workspace, kind, selection, finished, func() (terminalPTY, error) { return startTerminal(cmd, 100, 30) })
}

func (m *terminalManager) startSessionWithPTY(cmd *exec.Cmd, workspace, kind string, selection claudeSelection, finished func(*terminalSession), start func() (terminalPTY, error)) (*terminalSession, error) {
	return m.startReplacing(terminalRequest{}, cmd, workspace, kind, selection, finished, start)
}

func (m *terminalManager) startReplacing(input terminalRequest, cmd *exec.Cmd, workspace, kind string, selection claudeSelection, finished func(*terminalSession), start func() (terminalPTY, error)) (*terminalSession, error) {
	previous, background := input.afterLogin, input.BackgroundLogin
	var evicted []*terminalSession
	m.mu.Lock()
	defer func() {
		m.mu.Unlock()
		for _, session := range evicted {
			session.close()
		}
	}()
	if err := m.admissionErrorLocked(previous); err != nil {
		return nil, err
	}
	file, err := start()
	if err != nil {
		return nil, errTerminalStart
	}
	m.sequence++
	title := fmt.Sprintf("终端 %d", m.sequence)
	if kind == "claude" {
		title = fmt.Sprintf("Claude %d", m.sequence)
	} else if kind == "claude-login" {
		title = "Claude 账号登录"
	}
	session := newTerminalSession(file)
	session.programStatus.id = input.programStatusID
	session.hostInput = input.hostInput
	session.hostStarted = input.hostInput
	session.creationOrder = m.sequence
	session.backgroundLogin = background
	session.loginPending = kind == "claude-login" && input.loginDraft != nil
	session.id, session.title, session.workspace, session.cmd = randomToken()[:16], title, workspace, cmd
	if previous != nil {
		session.id = previous.id
	}
	session.kind, session.claudeAccountID, session.physicalProfile = kind, selection.ID, selection.GuestID
	if kind == "claude-login" {
		session.loginGuestID = selection.GuestID
		session.browserInstanceID = input.browserInstanceID
	}
	if selection.GuestID == "default" {
		session.claudeAccountSource = "default"
	} else if selection.ID != "" {
		session.claudeAccountSource = "managed"
	}
	if m.sessions == nil {
		m.sessions = make(map[string]*terminalSession)
	}
	if previous == nil {
		evicted = m.evictEndedLocked()
	}
	m.sessions[session.id] = session
	m.workers.Add(1)
	go func() {
		defer m.workers.Done()
		session.run()
		m.exits.Add(1)
		if finished != nil {
			finished(session)
		}
		if background {
			m.mu.Lock()
			if m.sessions[session.id] == session {
				delete(m.sessions, session.id)
			}
			m.mu.Unlock()
		} else if input.dismissOnExit != nil {
			m.dismissAfterNormalExit(session, input.dismissOnExit)
		}
	}()
	return session, nil
}

// dismissAfterNormalExit removes an ended session that exited by itself with
// status 0 when enabled() still allows it. Only this session is removed, never
// a replacement under the same ID. A stopped or disconnected session stays.
func (m *terminalManager) dismissAfterNormalExit(session *terminalSession, enabled func() bool) {
	session.mu.Lock()
	normal := session.normalExit
	session.mu.Unlock()
	if !normal || !enabled() {
		return
	}
	m.mu.Lock()
	current := m.sessions[session.id] == session
	if current {
		session.mu.Lock()
		session.dismissed = true
		session.mu.Unlock()
		delete(m.sessions, session.id)
	}
	m.mu.Unlock()
	if current {
		// The process has ended; this only releases its replay history.
		session.close()
	}
}

// terminalCounts summarizes the listed terminals. Background account logins
// are not tabs and are left out, like the workbench list leaves them out.
type terminalCounts struct {
	Running        int `json:"running"`
	Claude         int `json:"claude"`
	HostControlled int `json:"host_controlled"`
	Ended          int `json:"ended"`
}

func (m *terminalManager) counts() terminalCounts {
	m.mu.Lock()
	defer m.mu.Unlock()
	var c terminalCounts
	for _, session := range m.sessions {
		session.mu.Lock()
		ended, claudeRunning := session.activityLocked()
		switch {
		case session.backgroundLogin:
		case ended:
			c.Ended++
		default:
			c.Running++
			if claudeRunning {
				c.Claude++
			}
			if session.hostInput {
				c.HostControlled++
			}
		}
		session.mu.Unlock()
	}
	return c
}

// terminalTarget names one listed session. A login tab is replaced by its
// Claude terminal under the same ID, so the generation must match as well.
type terminalTarget struct {
	ID         string `json:"id"`
	Generation int    `json:"generation"`
}

const terminalBulkLimit = 256

func (m *terminalManager) targetLocked(target terminalTarget) *terminalSession {
	session := m.sessions[target.ID]
	if session == nil || target.Generation <= 0 || session.creationOrder != target.Generation {
		return nil
	}
	session.mu.Lock()
	background := session.backgroundLogin
	session.mu.Unlock()
	if background {
		return nil
	}
	return session
}

// dismissEnded removes the named sessions whose process has already ended,
// with the same effect as closing each ended tab. A running session, a
// replacement under the same ID, and an ended login whose Claude terminal may
// still replace it are kept. Conversation records are not touched.
func (m *terminalManager) dismissEnded(targets []terminalTarget) (dismissed, kept []string) {
	var removed []*terminalSession
	m.mu.Lock()
	for _, target := range targets {
		if target.Generation <= 0 {
			kept = append(kept, target.ID)
			continue
		}
		if m.sessions[target.ID] == nil {
			// Already gone, for example dismissed from another window.
			dismissed = append(dismissed, target.ID)
			continue
		}
		session := m.targetLocked(target)
		if session == nil || !session.ended() || session.replaceable() {
			kept = append(kept, target.ID)
			continue
		}
		session.mu.Lock()
		session.dismissed = true
		session.mu.Unlock()
		delete(m.sessions, session.id)
		removed = append(removed, session)
		dismissed = append(dismissed, target.ID)
	}
	m.mu.Unlock()
	for _, session := range removed {
		// Already ended: this only releases its replay history.
		session.close()
	}
	return dismissed, kept
}

// stopRunning ends the processes of the named running sessions, as a host
// terminal disconnect does. Each stays listed with its output until it is
// dismissed; conversation records, archives and other sessions are unchanged.
// A session that has not finished within wait is reported as failed.
func (m *terminalManager) stopRunning(targets []terminalTarget, wait time.Duration) (stopped, skipped, failed []string) {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	var sessions []*terminalSession
	m.mu.Lock()
	for _, target := range targets {
		session := m.targetLocked(target)
		if session == nil || !session.requestStop() {
			skipped = append(skipped, target.ID)
			continue
		}
		sessions = append(sessions, session)
	}
	m.mu.Unlock()
	expired := false
	for _, session := range sessions {
		if !expired {
			select {
			case <-session.done:
				stopped = append(stopped, session.id)
				continue
			case <-timer.C:
				expired = true
			}
		}
		// After the deadline, report each remaining session without waiting.
		select {
		case <-session.done:
			stopped = append(stopped, session.id)
		default:
			failed = append(failed, session.id)
		}
	}
	return stopped, skipped, failed
}

func (m *terminalManager) admissionErrorLocked(previous *terminalSession) error {
	if m.closed {
		return errTerminalsClosed
	}
	if previous != nil {
		if m.sessions[previous.id] != previous || !previous.replaceable() {
			return errors.New("登录终端已关闭")
		}
		return nil
	}
	live := 0
	for _, session := range m.sessions {
		if !session.ended() {
			live++
			if live >= terminalLimit {
				return errTerminalLimit
			}
		}
	}
	return nil
}

func (m *terminalManager) evictEndedLocked() []*terminalSession {
	if len(m.sessions) < terminalLimit {
		return nil
	}
	var ended []*terminalSession
	for _, session := range m.sessions {
		if session.ended() {
			ended = append(ended, session)
		}
	}
	sort.Slice(ended, func(i, j int) bool {
		return ended[i].creationOrder < ended[j].creationOrder
	})
	evicted := ended[:min(len(ended), len(m.sessions)-terminalLimit+1)]
	for _, session := range evicted {
		session.mu.Lock()
		session.dismissed = true
		session.mu.Unlock()
		delete(m.sessions, session.id)
	}
	return evicted
}

func (m *terminalManager) canStart() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.admissionErrorLocked(nil)
}

func (m *terminalManager) snapshot() []map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]map[string]any, 0, len(m.sessions))
	for _, session := range m.sessions {
		out = append(out, session.summary())
	}
	return out
}

func (m *terminalManager) hasLive() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, session := range m.sessions {
		if !session.ended() {
			return true
		}
	}
	return false
}

func (m *terminalManager) get(id string) *terminalSession {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sessions[id]
}

func (m *terminalManager) forConversation(connection string) *terminalSession {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, session := range m.sessions {
		session.mu.Lock()
		matches := session.connectionID == connection && !session.closed
		session.mu.Unlock()
		if matches {
			return session
		}
	}
	return nil
}

func (m *terminalManager) managedConnections() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for _, session := range m.sessions {
		session.mu.Lock()
		if session.connectionID != "" && !session.closed {
			out = append(out, session.connectionID)
		}
		session.mu.Unlock()
	}
	return out
}

// Reattaching a repeated login request must not create a second OAuth flow.
// A profile can serve many normal terminals or a single exclusive login.
func (m *terminalManager) existingClaudeLogin(id string, login bool) (*terminalSession, error) {
	return m.existingProfileLogin(claudeSelection{ID: id}, login)
}
func (m *terminalManager) existingProfileLogin(selection claudeSelection, login bool) (*terminalSession, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, session := range m.sessions {
		sameAccount := session.accountID() == selection.ID
		if !sameAccount && (selection.GuestID == "" || selection.GuestID != session.physicalProfile) {
			continue
		}
		select {
		case <-session.done:
			continue
		default:
		}
		if sameAccount && session.kind == "claude-login" && login {
			return session, nil
		}
		if login || session.kind == "claude-login" {
			return nil, errors.New("请先结束此账号的登录或运行中的终端，再更改登录身份")
		}
	}
	return nil, nil
}

func (m *terminalManager) remove(id string) {
	m.mu.Lock()
	session := m.sessions[id]
	if session != nil {
		session.mu.Lock()
		session.dismissed = true
		session.mu.Unlock()
	}
	m.mu.Unlock()
	if session != nil {
		// Keep its Claude account reserved until the old PTY has exited.
		session.close()
		m.mu.Lock()
		delete(m.sessions, id)
		m.mu.Unlock()
	}
}

// closeAll keeps ended sessions visible until removed or evicted and permits
// new terminals after the environment starts again. Environment operations
// serialize this call with createTerminal using Server.op.
func (m *terminalManager) closeAll() {
	m.mu.Lock()
	sessions := make([]*terminalSession, 0, len(m.sessions))
	for _, session := range m.sessions {
		sessions = append(sessions, session)
	}
	m.mu.Unlock()
	for _, session := range sessions {
		session.close()
	}
}

func (m *terminalManager) close() {
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()
	m.closeAll()
	// The final login-status observation also belongs to the session worker.
	m.workers.Wait()
}

func (s *Server) createTerminal(input terminalRequest) (*terminalSession, error) {
	if !s.op.TryLock() {
		return nil, errTerminalBusy
	}
	defer s.op.Unlock()
	if input.BackgroundLogin && input.Kind != "claude-login" {
		return nil, errors.New("后台授权只能用于 Claude 登录")
	}
	if input.AutoHandoff != nil && input.Kind != "claude" {
		return nil, errors.New("只有 Claude Code 会话可选择自动接续")
	}
	if input.Worktree != nil {
		s.mu.Lock()
		launcher := claudeTerminalCommand(s.preferences)
		s.mu.Unlock()
		if err := normalizeTerminalWorktree(&input, launcher); err != nil {
			return nil, err
		}
	}
	if input.Kind == "claude" && input.sharedID == "" {
		s.mu.Lock()
		launcher := claudeTerminalCommand(s.preferences)
		s.mu.Unlock()
		explicit := input.ClaudeAccountID != "" && input.ClaudeAccountID != "auto"
		if launcher != "claude" && (explicit || input.AutoHandoff != nil) {
			return nil, errors.New("手选账号与自动接续需要使用官方 claude 启动命令")
		}
		if explicit && input.AutoHandoff == nil {
			disabled := false
			input.AutoHandoff = &disabled
		}
		if input.ClaudeAccountID == "login" {
			return s.startCodeLogin(input, "")
		}
		if validClaudeID(input.ClaudeAccountID) {
			a, err := s.accountForRoute(input.ClaudeAccountID)
			if err != nil {
				return nil, err
			}
			if a.Status != "ready" || a.CodeUnlinked {
				return s.startCodeLogin(input, a.ID)
			}
		}
	}
	return s.createTerminalLocked(input)
}

// Caller holds the environment operation lock through PTY publication.
func (s *Server) createTerminalLocked(input terminalRequest) (*terminalSession, error) {
	if input.LoginProxyNode != nil && (input.Kind != "claude-login" || input.ClaudeAccountID != "" || *input.LoginProxyNode != "" && !s.accountNetworksSupported()) {
		return nil, errors.New("仅可为新增的 Linux 账号选择代理节点")
	}
	var sharedRecord *mobileRecord
	if input.sharedID != "" {
		s.mobileCLI.mu.Lock()
		record, err := s.mobileCLI.record(s.profile, input.sharedID)
		s.mobileCLI.mu.Unlock()
		if err != nil {
			return nil, err
		}
		sharedRecord = record
		if record.Switch != nil && record.Switch.Phase == "preparing" {
			return nil, errors.New("账号交接尚未完成，请先重试或取消交接")
		}
		if record.Archived || record.Deleted {
			return nil, errors.New("此会话已归档或删除，请先从已归档会话恢复")
		}
		// The guest can be unreadable or not yet started while its host PTY
		// already owns this conversation. A stale snapshot cannot start a copy.
		// A PTY that now serves another CLI session is neither reused nor removed.
		if existing := s.recordTerminal(record); existing != nil && existing.ownsConversation() {
			return existing, nil
		}
		if existing := s.recordTerminal(record); existing != nil && existing.ended() {
			s.terminals.remove(record.TerminalID)
		}
	}
	s.mu.Lock()
	closing := s.closing
	componentUpdate := s.guestUpdateRequired
	command := claudeTerminalCommand(s.preferences)
	s.mu.Unlock()
	if closing {
		return nil, errTerminalsClosed
	}
	if sharedRecord != nil && (!sharedCLILauncher(command) || sharedRecord.Launcher != "" && sharedRecord.Launcher != command) {
		return nil, errors.New("主机启动命令与原会话不一致，请恢复原配置后重试")
	}
	// A completed login replays the original request; recheck the option
	// against the current launcher instead of starting a normal terminal.
	if input.Worktree != nil {
		if input.Kind != "claude" || input.sharedID != "" || input.loginDraft != nil {
			return nil, errTerminalWorktreeKind
		}
		if command != "claude" {
			return nil, errTerminalWorktreeLauncher
		}
		if !validTerminalWorktree(*input.Worktree) {
			return nil, errTerminalWorktreeName
		}
	}
	if !s.vmRunning() || s.busy() {
		return nil, errTerminalNotReady
	}
	// Reject a full manager before opening project shares. start checks again
	// atomically with process publication because shutdown can race this work.
	if input.Kind != "claude-login" && input.afterLogin == nil {
		if err := s.terminals.canStart(); err != nil {
			return nil, err
		}
	}
	if input.Kind != "" && input.Kind != "shell" && input.Kind != "claude" && input.Kind != "claude-login" {
		return nil, errors.New("终端类型无效")
	}
	managed := input.Kind == "claude" || input.Kind == "claude-login"
	if !managed && input.ClaudeAccountID != "" {
		return nil, errors.New("普通终端不能指定 Claude 账号")
	}
	// Login works even when the last project is disconnected or has moved.
	// It always runs from the guest home, without loading project settings.
	workspace := s.workspace()
	if input.loginDraft != nil {
		workspace = input.Workspace
	}
	var err error
	if input.Kind != "claude-login" {
		workspace, err = s.connectProject(input.Workspace, false)
		if err != nil {
			return nil, err
		}
	}
	worktree := ""
	if input.Worktree != nil {
		if err := checkTerminalWorktreeProject(workspace); err != nil {
			return nil, err
		}
		worktree = *input.Worktree
		if s.terminals.worktreeInUse(workspace, worktree) {
			return nil, errTerminalWorktreeBusy
		}
	}
	launchCommand := command
	if input.Kind == "claude" && !sharedCLILauncher(command) {
		directories, err := s.projectAdditionalDirectories(workspace)
		if err != nil {
			return nil, err
		}
		for _, directory := range directories {
			launchCommand += " --add-dir " + shellescape.Quote(directory)
		}
	}
	if input.Kind != "claude-login" && s.supportsAgentAwake() {
		input.programStatusID = randomToken()[:32]
	}
	script := terminalScript(guestPath(workspace), input.Kind, launchCommand, input.programStatusID)
	var selection claudeSelection
	var finished func(*terminalSession)
	if managed {
		login := input.Kind == "claude-login"
		if input.loginDraft != nil {
			selection = *input.loginDraft
		} else if sharedRecord != nil && sharedRecord.Terminal {
			selection = sharedRecord.Account
		} else {
			selection, err = s.selectTerminalClaudeAccount(command, input.ClaudeAccountID, login, workspace)
		}
		if err != nil {
			return nil, err
		}
		if err := s.checkCLIAccountUse(selection, login); err != nil {
			return nil, err
		}
		if input.LoginProxyNode != nil {
			if err = s.setLoginDraftNode(selection.ID, *input.LoginProxyNode); err != nil {
				return nil, err
			}
		}
		if selection.ID != "" || input.loginDraft != nil {
			if componentUpdate {
				return nil, errGuestUpdateRequired
			}
			if (input.loginDraft == nil && !validClaudeID(selection.ID)) || !validClaudeGuestID(selection.GuestID) || (login && selection.GuestID == "default") {
				return nil, errors.New("Claude 账号 ID 无效")
			}
			if login && selection.ID != "" && s.activeAccountRuns()[selection.ID] > 0 {
				return nil, errors.New("请先结束该账号正在执行的 CLI 任务，再重新登录")
			}
			if selection.ID != "" {
				if existing, conflict := s.terminals.existingProfileLogin(selection, login); existing != nil || conflict != nil {
					if existing != nil && input.loginDraft != nil {
						return nil, errors.New("请先完成此账号正在进行的登录")
					}
					return existing, conflict
				}
			}
			if !login && selection.Subject == "" {
				return nil, errors.New("Claude 账号状态已变化，请重试")
			}
			script = managedClaudeTerminalScript(guestPath(workspace), launchCommand, selection.GuestID, selection.Subject, login, input.programStatusID)
			if login {
				if s.accountDesktopsSupported() {
					a, err := s.prepareAccountBrowser(selection.ID, selection.GuestID)
					if err != nil {
						return nil, err
					}
					selection.ID = a.ID
					input.browserInstanceID = a.BrowserInstanceID
					if err = s.changeAccountDesktop(s.operationContext(), a.BrowserInstanceID, a, "browser"); err != nil {
						return nil, err
					}
				}
				if input.loginDraft == nil {
					finished = s.finishAccountLogin
				}
			}
		}
	}
	ordinaryShell := !managed && !componentUpdate
	if ordinaryShell {
		finished = func(*terminalSession) { s.refreshShellLoginWatch() }
	}
	var conversation *mobileRecord
	if input.Kind == "claude" && sharedCLILauncher(command) {
		script, conversation, err = s.prepareTerminalConversation(workspace, selection, input.sharedID, input.AutoHandoff, input.programStatusID, worktree)
		if err != nil {
			return nil, err
		}
	} else if worktree != "" {
		// Only the managed official launch can carry --worktree.
		return nil, errTerminalWorktreeLauncher
	}
	if selection.ID != "" {
		script, err = s.routeAccountCommand(s.lifetimeContext(), selection.ID, script)
		if err != nil {
			return nil, err
		}
	}
	cmd := s.sshCommand(s.lifetimeContext(), "-tt", s.sshTarget(), "--", script)
	if input.requestContext != nil {
		s.account.mu.Lock()
		if !s.mobileAuthorized(input.requestContext) {
			s.account.mu.Unlock()
			return nil, errMobileLocked
		}
	}
	session, err := s.terminals.startReplacing(input, cmd, workspace, input.Kind, selection, finished, func() (terminalPTY, error) { return startTerminal(cmd, 100, 30) })
	if input.requestContext != nil {
		s.account.mu.Unlock()
	}
	if err == nil && ordinaryShell {
		s.refreshShellLoginWatch()
	}
	if err == nil && conversation != nil {
		session.mu.Lock()
		session.sharedID = conversation.ID
		session.connectionID = conversation.Connection
		session.worktree = conversation.Worktree
		session.mu.Unlock()
		s.mobileCLI.mu.Lock()
		conversation.TerminalID = session.id
		if saveErr := writePrivate(mobileRecordPath(s.profile, conversation.ID), conversation); saveErr != nil {
			err = saveErr
		}
		s.mobileCLI.mu.Unlock()
		if err != nil {
			s.terminals.remove(session.id)
			return nil, err
		}
		s.prepareCLIConnection(session, conversation.ID)
		s.monitorClaudeAccount(session)
		s.notifications.wake()
	}
	if err == nil && input.Kind == "claude" && selection.ID != "" {
		s.noteClaudeSelection(selection.ID, workspace)
	}
	return session, err
}

func validClaudeGuestID(id string) bool { return id == "default" || validClaudeID(id) }

func (s *Server) selectTerminalClaudeAccount(command, requested string, login bool, workspace string) (claudeSelection, error) {
	parts, valid := mobileLaunchArgs(command, claudeSelection{})
	if !login && valid == nil && len(parts) == 2 && parts[0] == "ccs" {
		if requested != "" && requested != "auto" {
			return claudeSelection{}, errors.New("CCS 使用自己的配置，不能指定 Cage 账号")
		}
		return claudeSelection{}, nil
	}
	return s.selectClaudeAccount(requested, login, workspace)
}

func (s *Server) readClaudeGuestSnapshot(ctx context.Context, id string) (claudeGuestSnapshot, error) {
	return s.readClaudeGuestReport(ctx, id, claudeSnapshotCommand(id))
}

func (s *Server) readClaudeGuestUsage(ctx context.Context, id, subject string) (claudeGuestSnapshot, error) {
	if _, err := hex.DecodeString(subject); err != nil || len(subject) != 64 {
		return claudeGuestSnapshot{}, errors.New("Claude 账号身份无效")
	}
	return s.readClaudeReportForSubject(ctx, id, subject, claudeGuestReportCommand(id, subject))
}
func (s *Server) readClaudeGuestReport(ctx context.Context, id, command string) (claudeGuestSnapshot, error) {
	return s.readClaudeReportForSubject(ctx, id, "", command)
}

func (s *Server) readClaudeReportForSubject(ctx context.Context, id, subject, command string) (claudeGuestSnapshot, error) {
	var snapshot claudeGuestSnapshot
	if !validClaudeGuestID(id) {
		return snapshot, errors.New("Claude 账号 ID 无效")
	}
	a, err := s.boundGuestAccount(id, subject)
	if err != nil {
		return snapshot, err
	}
	if a != nil {
		if id == "default" && subject == "" {
			// Discover the mutable default identity locally before sending traffic.
			command = wrapOfflineAccountNamespace(command)
		} else if command, err = s.routeSelected(ctx, *a, command); err != nil {
			return snapshot, err
		}
	}
	data, stderr, err := s.guestControlWithStderr(ctx, command)
	if err != nil {
		probeErr := classifyAccountProbeError(err, stderr)
		diagnostics.Log("warn", "accounts", fmt.Sprintf("guest account report exec failed: exit=%d err=%v stderr=%q", probeErr.exitCode, err, sanitizeAccountNetworkStderr(stderr)))
		return snapshot, probeErr
	}
	if decodeErr := json.Unmarshal(data, &snapshot); decodeErr != nil {
		diagnostics.Log("warn", "accounts", fmt.Sprintf("guest account report decode failed: err=%v stderr=%q", decodeErr, sanitizeAccountNetworkStderr(stderr)))
		return snapshot, &accountProbeError{
			message:  "无法读取账号状态，请确认环境已启动并同步环境组件",
			cause:    decodeErr,
			exitCode: -1,
		}
	}
	return snapshot, nil
}

const claudeInstallPendingMessage = "Claude Code 正在安装或更新，请等待完成后重试"

// claudeMissingMessage is shown when the guest has no runnable Claude Code
// and no installer holds its lock. Saved sessions stay listed and readable.
const claudeMissingMessage = cliconversation.CLIMissingMessage

func classifyAccountProbeError(err error, stderr string) *accountProbeError {
	exitCode := -1
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		exitCode = exitErr.ExitCode()
	}
	exitSuffix := ""
	if exitCode >= 0 {
		exitSuffix = fmt.Sprintf("（退出码 %d）", exitCode)
	}
	lower := strings.ToLower(stderr)
	switch {
	case errors.Is(err, context.DeadlineExceeded) || strings.Contains(stderr, "读取 Claude 订阅状态超时"):
		return &accountProbeError{
			message:  "读取账号状态超时，请确认环境已启动并检查 Claude Code",
			cause:    err,
			exitCode: exitCode,
		}
	case isAccountProbeNamespacePermissionError(lower):
		return &accountProbeError{
			message:  "无法隔离读取账号状态：客机命名空间或 sudo 权限受限，请检查客机 unshare/user namespace 权限" + exitSuffix,
			cause:    err,
			exitCode: exitCode,
		}
	case strings.Contains(stderr, "Claude Code 正在安装或更新"):
		return &accountProbeError{
			message:  claudeInstallPendingMessage,
			cause:    err,
			exitCode: exitCode,
		}
	case strings.Contains(stderr, "未找到官方 Claude Code CLI") ||
		strings.Contains(lower, "claude is not installed") ||
		strings.Contains(lower, "claude: command not found"):
		return &accountProbeError{
			message:  claudeMissingMessage,
			cause:    err,
			exitCode: exitCode,
		}
	case strings.Contains(stderr, "准备终端或启动官方 Claude CLI 失败"):
		return &accountProbeError{
			message:  "准备终端或启动官方 Claude CLI 失败，请检查目录权限并同步环境组件后重试" + exitSuffix,
			cause:    err,
			exitCode: exitCode,
		}
	case strings.Contains(stderr, "无法读取 Claude 订阅状态"):
		return &accountProbeError{
			message:  "无法读取 Claude 订阅状态，请确认官方 Claude Code CLI 可正常运行后重试",
			cause:    err,
			exitCode: exitCode,
		}
	case (strings.Contains(lower, "/usr/local/libexec/claude-account") || strings.Contains(lower, "/usr/local/bin/cage-claude-account")) &&
		(strings.Contains(lower, "no such file") || strings.Contains(lower, "not found") || strings.Contains(lower, "permission denied")),
		exitCode == 127 && !strings.Contains(lower, "unshare"):
		return &accountProbeError{
			message:  "客机账号组件缺失或不可执行，请同步环境组件后重试" + exitSuffix,
			cause:    err,
			exitCode: exitCode,
		}
	case exitCode == 255 ||
		strings.Contains(lower, "connection refused") ||
		strings.Contains(lower, "connection reset") ||
		strings.Contains(lower, "could not resolve") ||
		strings.Contains(lower, "broken pipe") ||
		strings.Contains(lower, "no route to host"):
		return &accountProbeError{
			message:  "无法连接客机以读取账号状态，请确认环境已启动" + exitSuffix,
			cause:    err,
			exitCode: exitCode,
		}
	default:
		return &accountProbeError{
			message:  "无法读取账号状态，请确认环境已启动并同步环境组件" + exitSuffix,
			cause:    err,
			exitCode: exitCode,
		}
	}
}

func isAccountProbeNamespacePermissionError(lower string) bool {
	if strings.Contains(lower, "unshare") &&
		(strings.Contains(lower, "operation not permitted") ||
			strings.Contains(lower, "permission denied") ||
			strings.Contains(lower, "not permitted") ||
			strings.Contains(lower, "unshare failed") ||
			strings.Contains(lower, "not found")) {
		return true
	}
	if strings.Contains(lower, "setpriv") &&
		(strings.Contains(lower, "invalid argument") ||
			strings.Contains(lower, "operation not permitted") ||
			strings.Contains(lower, "permission denied")) {
		return true
	}
	if strings.Contains(lower, "mount:") &&
		(strings.Contains(lower, "operation not permitted") ||
			strings.Contains(lower, "permission denied") ||
			strings.Contains(lower, "must be superuser")) {
		return true
	}
	if strings.Contains(lower, "sudo:") &&
		(strings.Contains(lower, "password is required") ||
			strings.Contains(lower, "terminal is required") ||
			strings.Contains(lower, "not allowed") ||
			strings.Contains(lower, "effective uid is not 0")) {
		return true
	}
	return false
}

func claudeSnapshotCommand(id string) string {
	return claudeGuestReportCommand(id, "")
}

func claudeGuestReportCommand(id, subject string) string {
	command := "exec /usr/local/libexec/claude-account snapshot " + id
	if subject != "" {
		command = "exec /usr/local/libexec/claude-account usage " + id + " " + shellescape.Quote(subject)
	}
	if id == "default" {
		// Use the same login shell a regular terminal opens, including its
		// configured API/provider environment. Isolate startup banners from
		// the JSON output and keep the probe outside every shared project.
		command = `set -o pipefail; cd "$HOME" && env TERM=xterm-256color COLORTERM=truecolor WORKBENCH_TERMINAL=1 /bin/bash -lic ` +
			shellescape.Quote(`printf '\nCAGE_CLAUDE_SNAPSHOT '; `+command) +
			` | sed -n 's/^CAGE_CLAUDE_SNAPSHOT //p'`
	}
	return command
}

func managedClaudeTerminalScript(workspace, command, accountID, subject string, login bool, terminalID string) string {
	if login {
		return "cd \"$HOME\" && exec /usr/local/libexec/claude-account login " + shellescape.Quote(accountID)
	}
	// The interactive shell still interprets the user's saved command and
	// remains useful when Claude exits. The shim scopes subsequent invocations
	// in this shell to the same official CLI profile.
	env := `export ACCOUNT_PROFILE_ID=` + shellescape.Quote(accountID) +
		` ACCOUNT_SUBJECT=` + shellescape.Quote(subject) + "; "
	if accountID != "default" {
		// An environment whose components predate the current names keeps its
		// data under the former one until the update moves it.
		env += `account_data="$HOME/.local/share/workbench"; if [ ! -e "$account_data" ] && [ ! -L "$account_data" ] && [ -d "$HOME/.local/share/cage" ]; then account_data="$HOME/.local/share/cage"; fi; export CLAUDE_CONFIG_DIR="$account_data/claude-accounts/$ACCOUNT_PROFILE_ID/config"; unset account_data; `
	}
	env += `export PATH="/usr/local/libexec/claude-wrapper:$PATH"; `
	body := env + `eval "$TERMINAL_COMMAND"; unset TERMINAL_COMMAND; exec bash -i`
	return terminalEnvironment(workspace, terminalID) + "TERMINAL_COMMAND=" +
		shellescape.Quote(command) + " bash -lic " + shellescape.Quote(body)
}

func terminalEnvironment(workspace, terminalID string) string {
	prefix := "cd " + shellescape.Quote(workspace) + " && exec env TERM=xterm-256color COLORTERM=truecolor WORKBENCH_TERMINAL=1 "
	if terminalID != "" {
		// This shell starts a new PTY with its own host-registered identifier.
		prefix += "TERM_SESSION_ID=" + shellescape.Quote(terminalID) + " "
	}
	return prefix
}

// The saved command is interpreted only by the guest's interactive shell.
// Reconnecting a viewer never executes it again; exiting Claude leaves a shell.
func terminalScript(workspace, kind, command, terminalID string) string {
	prefix := terminalEnvironment(workspace, terminalID)
	if kind != "claude" {
		return prefix + "bash -l"
	}
	return prefix + "TERMINAL_COMMAND=" + shellescape.Quote(command) + " bash -lic " + shellescape.Quote("eval \"$TERMINAL_COMMAND\"; unset TERMINAL_COMMAND; exec bash -il")
}
