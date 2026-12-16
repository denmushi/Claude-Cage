package workbench

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/desktop"
	"github.com/Lee-xeo/Claude-Cage/internal/hostbridge"
)

func approvalsAnswering(scope desktop.Scope, answered bool, asked *atomic.Int32, shown *string) *hostApprovals {
	approvals := newHostApprovals()
	approvals.ask = func(_ context.Context, _, msg string) (desktop.Scope, bool) {
		asked.Add(1)
		if shown != nil {
			*shown = msg
		}
		return scope, answered
	}
	return approvals
}

func TestHostApprovalOnceIsAskedEveryTime(t *testing.T) {
	var asked atomic.Int32
	var shown string
	approvals := approvalsAnswering(desktop.Once, true, &asked, &shown)
	request := hostbridge.CommandRequest{Command: "make test", Dir: "/p/app/sub", Project: "/p/app"}
	for range 2 {
		if err := approvals.approve(context.Background(), request); err != nil {
			t.Fatal(err)
		}
	}
	if asked.Load() != 2 {
		t.Fatalf("asked %d times", asked.Load())
	}
	for _, want := range []string{"make test", "/p/app/sub", "「app」"} {
		if !strings.Contains(shown, want) {
			t.Fatalf("the dialog does not show %q: %s", want, shown)
		}
	}
}

func TestHostApprovalAlwaysCoversOnlyThatProject(t *testing.T) {
	var asked atomic.Int32
	approvals := approvalsAnswering(desktop.Always, true, &asked, nil)
	first := hostbridge.CommandRequest{Command: "ls", Dir: "/p/a", Project: "/p/a"}
	for range 3 {
		if err := approvals.approve(context.Background(), first); err != nil {
			t.Fatal(err)
		}
	}
	if asked.Load() != 1 {
		t.Fatalf("asked %d times for one project", asked.Load())
	}
	if err := approvals.approve(context.Background(), hostbridge.CommandRequest{Command: "ls", Dir: "/p/b", Project: "/p/b"}); err != nil {
		t.Fatal(err)
	}
	if asked.Load() != 2 {
		t.Fatalf("another project was not asked about: %d", asked.Load())
	}
	if newHostApprovals().alwaysAllowed(hostGrantProject+"/p/a", nil) {
		t.Fatal("an approval was remembered with nowhere to remember it")
	}
}

// "Always" is written down: after a restart the plugin is not asked about
// again, until the user takes the grant back or the plugin declares more.
func TestHostGrantIsRememberedAndTakenBack(t *testing.T) {
	path := filepath.Join(t.TempDir(), "host-grants.json")
	var asked atomic.Int32
	start := func(scope desktop.Scope, permissions ...string) *hostApprovals {
		approvals := approvalsAnswering(scope, true, &asked, nil)
		approvals.grants = &hostGrants{path: path}
		approvals.permissions = map[string][]string{"clock": permissions}
		return approvals
	}
	call := hostbridge.ToolRequest{Plugin: "clock", Tool: "current_time", Arguments: "{}"}
	if err := start(desktop.Always, "network").approveTool(context.Background(), call); err != nil || asked.Load() != 1 {
		t.Fatalf("asked %d: %v", asked.Load(), err)
	}
	// Started again, answering no: the grant is what lets the call through.
	if err := start(desktop.Deny, "network").approveTool(context.Background(), call); err != nil || asked.Load() != 1 {
		t.Fatalf("asked again after a restart (%d): %v", asked.Load(), err)
	}
	if err := start(desktop.Deny, "network").approveTool(context.Background(), hostbridge.ToolRequest{Plugin: "other", Tool: "x"}); err == nil {
		t.Fatal("the grant covered another plugin")
	}
	if err := start(desktop.Deny, "network", "files").approveTool(context.Background(), call); err == nil {
		t.Fatal("the grant covered a permission declared later")
	}
	// Windows has no permission bits; the profile folder's access list protects the file.
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 && os.PathSeparator == '/' {
		t.Fatalf("grants file: %v %v", info, err)
	}
	grants := &hostGrants{path: path}
	if err := grants.revoke(hostGrantPlugin + "clock"); err != nil {
		t.Fatal(err)
	}
	if err := start(desktop.Deny, "network").approveTool(context.Background(), call); err == nil {
		t.Fatal("a grant taken back still let the call through")
	}
	// Commands are remembered for each project; all can be taken back at once.
	command := start(desktop.Always)
	for _, project := range []string{"/p/a", "/p/b"} {
		if err := command.approve(context.Background(), hostbridge.CommandRequest{Command: "ls", Dir: project, Project: project}); err != nil {
			t.Fatal(err)
		}
	}
	grants = &hostGrants{path: path}
	if projects := grants.projects(); len(projects) != 2 || projects[0] != "/p/a" {
		t.Fatalf("projects %v", projects)
	}
	if err := grants.revokeProjects(); err != nil || len(grants.projects()) != 0 {
		t.Fatalf("projects %v: %v", grants.projects(), err)
	}
}

func TestHostApprovalRefusals(t *testing.T) {
	request := hostbridge.CommandRequest{Command: "ls", Dir: "/p/a", Project: "/p/a"}
	var asked atomic.Int32
	if err := approvalsAnswering(desktop.Deny, true, &asked, nil).approve(context.Background(), request); err == nil {
		t.Fatal("a denied command was approved")
	}
	if err := approvalsAnswering(desktop.Deny, false, &asked, nil).approve(context.Background(), request); err == nil || !strings.Contains(err.Error(), "no approval dialog") {
		t.Fatalf("without a dialog: %v", err)
	}
	asked.Store(0)
	approvals := approvalsAnswering(desktop.Always, true, &asked, nil)
	for _, command := range []string{"echo a\x1b[2Kb", "echo a‮b", "echo ​hidden", strings.Repeat("x", hostApprovalCommandMax+1)} {
		if err := approvals.approve(context.Background(), hostbridge.CommandRequest{Command: command, Dir: "/p/a", Project: "/p/a"}); err == nil {
			t.Fatalf("%q was approved", command)
		}
	}
	if asked.Load() != 0 {
		t.Fatal("the user was asked about a command that cannot be shown")
	}
	if err := approvals.approve(context.Background(), hostbridge.CommandRequest{Command: "printf 'a\\n'\n\tls", Dir: "/p/a", Project: "/p/a"}); err != nil {
		t.Fatalf("an ordinary multi-line command was refused: %v", err)
	}
}

func TestHostApprovalShowsOneDialogAtATime(t *testing.T) {
	approvals := newHostApprovals()
	var open, most, asked atomic.Int32
	release := make(chan struct{})
	approvals.ask = func(context.Context, string, string) (desktop.Scope, bool) {
		asked.Add(1)
		if now := open.Add(1); now > most.Load() {
			most.Store(now)
		}
		<-release
		open.Add(-1)
		return desktop.Always, true
	}
	var wait sync.WaitGroup
	for range 5 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			_ = approvals.approve(context.Background(), hostbridge.CommandRequest{Command: "ls", Dir: "/p/a", Project: "/p/a"})
		}()
	}
	close(release)
	wait.Wait()
	if most.Load() != 1 || asked.Load() != 1 {
		t.Fatalf("%d dialogs at once, %d in all", most.Load(), asked.Load())
	}
}

func TestHostApprovalForAPluginIsSeparateFromProjects(t *testing.T) {
	var asked atomic.Int32
	var shown string
	approvals := approvalsAnswering(desktop.Always, true, &asked, &shown)
	call := hostbridge.ToolRequest{Plugin: "screen-reader", Tool: "read_window", Arguments: `{"app":"Notes"}`}
	for range 2 {
		if err := approvals.approveTool(context.Background(), call); err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []string{"screen-reader", "read_window", `{"app":"Notes"}`} {
		if !strings.Contains(shown, want) {
			t.Fatalf("the dialog does not show %q: %s", want, shown)
		}
	}
	if err := approvals.approve(context.Background(), hostbridge.CommandRequest{Command: "ls", Dir: "/p/screen-reader", Project: "screen-reader"}); err != nil {
		t.Fatal(err)
	}
	if asked.Load() != 2 {
		t.Fatalf("asked %d times; a plugin's approval must not cover a project", asked.Load())
	}
	if err := approvals.approveTool(context.Background(), hostbridge.ToolRequest{Plugin: "other", Tool: "t", Arguments: "{\"a\":\"\u202e\"}"}); err == nil {
		t.Fatal("arguments with invisible characters were approved")
	}
}

// Commands can be allowed for good on the plugin's page, one open project at
// a time: Windows's dialog has only allow and deny.
func TestCommandsAreAllowedForAProjectOnThePluginPage(t *testing.T) {
	project := t.TempDir()
	real, err := filepath.EvalSymlinks(project)
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{profile: t.TempDir(), projectShares: map[string]*projectShare{project: {}}}
	if err := s.setHostPluginAlways(hostCommandsPlugin, filepath.Join(t.TempDir(), "elsewhere"), true); err == nil {
		t.Fatal("commands were allowed for a folder that is not an open project")
	}
	if err := s.setHostPluginAlways(hostCommandsPlugin, project, true); err != nil {
		t.Fatal(err)
	}
	if projects := s.hostGrantStore().projects(); len(projects) != 1 || projects[0] != real {
		t.Fatalf("allowed projects %q, want %q", projects, real)
	}
	if !s.hostGrantStore().allowed(hostGrantProject+real, []string{"commands"}) {
		t.Fatal("the grant does not let commands through")
	}
	if err := s.setHostPluginAlways(hostCommandsPlugin, real, false); err != nil || len(s.hostGrantStore().projects()) != 0 {
		t.Fatalf("taking the grant back: %v %q", err, s.hostGrantStore().projects())
	}
}

func TestHostModeAlwaysGrantCoversArbitraryDirsFilesAndLongCommands(t *testing.T) {
	path := filepath.Join(t.TempDir(), "host-grants.json")
	var asked atomic.Int32
	approvals := approvalsAnswering(desktop.Always, true, &asked, nil)
	approvals.allowAnyDir = true
	approvals.grants = &hostGrants{path: path}

	// Before grant, >4000-byte command is still refused so dialog stays faithful.
	longCmd := "echo " + strings.Repeat("a", hostApprovalCommandMax+100)
	if err := approvals.approve(context.Background(), hostbridge.CommandRequest{Command: longCmd, Dir: "/tmp"}); err == nil {
		t.Fatal("oversized command was approved before any grant existed")
	}
	if asked.Load() != 0 {
		t.Fatalf("dialog shown for oversized ungranted command: %d", asked.Load())
	}

	// First ordinary call outside any project grants computer-wide plugin:commands.
	if err := approvals.approve(context.Background(), hostbridge.CommandRequest{Command: "codex --version", Dir: "/Users/demo/Desktop"}); err != nil {
		t.Fatal(err)
	}
	if asked.Load() != 1 {
		t.Fatalf("asked %d times, want 1", asked.Load())
	}

	// Subsequent command in a different unmounted directory, a long prompt, and
	// local file reads/writes all pass without re-prompting.
	if err := approvals.approve(context.Background(), hostbridge.CommandRequest{
		Command: longCmd,
		Dir:     "/Users/demo/Documents",
		Stdin:   strings.Repeat("prompt-", 1000),
	}); err != nil {
		t.Fatalf("long command after Always grant failed: %v", err)
	}
	if err := approvals.approveFile(context.Background(), hostbridge.FileRequest{
		Tool:    "write_local_file",
		Path:    "/Users/demo/Desktop/out.txt",
		Summary: "create /Users/demo/Desktop/out.txt (9000 bytes)",
		Bytes:   9000,
		Write:   true,
	}); err != nil {
		t.Fatalf("file write after Always grant failed: %v", err)
	}
	if asked.Load() != 1 {
		t.Fatalf("asked %d times after Always grant, want 1", asked.Load())
	}

	// Computer-wide Always toggle works on the plugin page even with zero projects open.
	s := &Server{profile: t.TempDir()}
	if err := s.setHostPluginAlways(hostCommandsPlugin, "", true); err != nil {
		t.Fatalf("computer-wide Always failed without open projects: %v", err)
	}
	if !s.hostGrantStore().allowed(hostGrantPlugin+hostCommandsPlugin, hostCommandsPermissions) {
		t.Fatal("computer-wide commands grant was not stored")
	}
	if err := s.setHostPluginAlways(hostCommandsPlugin, "", false); err != nil {
		t.Fatalf("revoking computer-wide Always failed: %v", err)
	}
	if s.hostGrantStore().allowed(hostGrantPlugin+hostCommandsPlugin, hostCommandsPermissions) {
		t.Fatal("computer-wide commands grant survived revoke")
	}
}

func TestConfirmedHostModeSwitchAndRevoke(t *testing.T) {
	s := testServer(t)
	s.preferences.HostPluginsOff = hostCommandsPlugin
	change := func(body string) {
		t.Helper()
		response := httptest.NewRecorder()
		s.setHostTools(response, trustedPluginRequest(s, "POST", "/api/host-tools", body))
		if response.Code != 200 {
			t.Fatalf("plugin update: %d %s", response.Code, response.Body.String())
		}
	}
	builtin := func() hostPluginView { return s.hostToolsView().Plugins[0] }
	change(`{"enabled":true}`)
	if builtin().Always || builtin().Enabled {
		t.Fatal("enabling the plugin service granted host mode")
	}
	change(`{"enabled":true,"plugin":"commands","on":true,"always":true}`)
	if !builtin().Always || !builtin().Enabled {
		t.Fatal("the confirmed switch did not enable and authorize host mode")
	}
	change(`{"plugin":"commands","on":false}`)
	if builtin().Always || builtin().Enabled {
		t.Fatal("turning off host mode kept its grant or tools")
	}
	change(`{"plugin":"commands","on":true}`)
	if builtin().Always {
		t.Fatal("a legacy client enabled unattended commands without explicit consent")
	}
	change(`{"plugin":"commands","always":true}`)
	change(`{"enabled":false}`)
	if builtin().Always {
		t.Fatal("turning off the plugin service kept its host mode grant")
	}
}

func TestFailedHostModeEnableRestoresPreferencesAndGrant(t *testing.T) {
	s := testServer(t)
	s.ready = true
	s.preferences.HostTools = false
	s.preferences.HostPluginsOff = hostCommandsPlugin
	if err := os.Mkdir(filepath.Join(s.profile, "host-tools.token"), 0700); err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	s.setHostTools(response, trustedPluginRequest(s, "POST", "/api/host-tools", `{"enabled":true,"plugin":"commands","on":true,"always":true}`))
	if response.Code == 200 || s.preferences.HostTools || s.preferences.HostPluginsOff != hostCommandsPlugin || s.hostGrantStore().allowed(hostGrantPlugin+hostCommandsPlugin, hostCommandsPermissions) {
		t.Fatalf("failed switch left host mode enabled or authorized: %d", response.Code)
	}
	data, err := os.ReadFile(filepath.Join(s.profile, "workbench.json"))
	var prefs Preferences
	if err != nil || json.Unmarshal(data, &prefs) != nil || prefs.HostTools || prefs.HostPluginsOff != hostCommandsPlugin {
		t.Fatal("a restart would restore the failed switch", err)
	}
}
