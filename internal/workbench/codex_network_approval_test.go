package workbench

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const codexApprovalFrame = `{"id":9,"method":"item/commandExecution/requestApproval","params":{"kind":"command","turnId":"turn","threadId":"thread","itemId":"exec","environmentId":"local","cwd":"/project","command":"./loopback-test","additionalPermissions":{"network":{"enabled":true},"fileSystem":null},"availableDecisions":["accept","cancel"]}}`

func TestCodexNetworkApproval(t *testing.T) {
	// The working folder must be absolute on the host running Codex.
	cwd, _ := json.Marshal(filepath.Join(filepath.VolumeName(t.TempDir()), string(filepath.Separator), "project"))
	frame := strings.Replace(codexApprovalFrame, `"/project"`, string(cwd), 1)
	for _, tc := range []struct {
		before, after string
		reply         codexNetworkDecision
		want          bool
	}{
		{"", "", codexNetworkDeny, false},
		{"", "", codexNetworkAllowOnce, true},
		{"", "", codexNetworkAllowSession, true},
		{`"environmentId":"local"`, `"environmentId":"other"`, codexNetworkAllowOnce, false},
		{`"fileSystem":null`, `"fileSystem":{"write":["/"]}`, codexNetworkAllowOnce, false},
		{`"fileSystem":null`, `"futureScope":true`, codexNetworkAllowOnce, false},
		{`"network":{"enabled":true}`, `"network":null`, codexNetworkAllowOnce, false},
		{`"kind":"command"`, `"kind":"writeStdin"`, codexNetworkAllowOnce, false},
		{`"turnId":"turn"`, `"turnId":"old"`, codexNetworkAllowOnce, false},
		{`"threadId":"thread"`, `"threadId":"old"`, codexNetworkAllowOnce, false},
		{`"accept","cancel"`, `"cancel"`, codexNetworkAllowOnce, false},
	} {
		data := frame
		if tc.before != "" {
			data = strings.Replace(frame, tc.before, tc.after, 1)
		}
		var m codexEvent
		if err := json.Unmarshal([]byte(data), &m); err != nil {
			t.Fatal(err)
		}
		prompted := false
		c := codexConversation{thread: "thread", turn: "turn", approveNetwork: func(r codexNetworkRequest) codexNetworkDecision { prompted = true; return tc.reply }}
		decision := c.requestReply(m)["result"].(map[string]string)["decision"]
		if prompted != (tc.before == "") || (decision == "accept") != tc.want {
			t.Fatalf("replacement %q, asked %v, decision %q", tc.before, prompted, decision)
		}
	}
}

func TestCodexNetworkApprovalSessionScope(t *testing.T) {
	project := t.TempDir()
	sessionDir := t.TempDir()
	outside := t.TempDir()
	sub := filepath.Join(project, "sub")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	makeEvent := func(cwd, extra string) codexEvent {
		rawCwd, _ := json.Marshal(cwd)
		data := strings.Replace(codexApprovalFrame, `"/project"`, string(rawCwd), 1)
		if extra != "" {
			data = strings.Replace(data, `"fileSystem":null`, extra, 1)
		}
		var m codexEvent
		if err := json.Unmarshal([]byte(data), &m); err != nil {
			t.Fatal(err)
		}
		return m
	}

	t.Run("allow_once_prompts_every_time", func(t *testing.T) {
		prompts := 0
		c := codexConversation{
			thread: "thread",
			turn:   "turn",
			networkCwdAllowed: func(cwd string) bool {
				_, ok := codexNetworkAllowedCwd(project, sessionDir, cwd)
				return ok
			},
			approveNetwork: func(r codexNetworkRequest) codexNetworkDecision {
				prompts++
				return codexNetworkAllowOnce
			},
		}
		for i := 1; i <= 2; i++ {
			decision := c.requestReply(makeEvent(project, ""))["result"].(map[string]string)["decision"]
			if decision != "accept" || prompts != i {
				t.Fatalf("call %d: decision=%q prompts=%d", i, decision, prompts)
			}
		}
	})

	t.Run("allow_session_skips_reprompt_but_enforces_scope", func(t *testing.T) {
		prompts := 0
		c := codexConversation{
			thread: "thread",
			turn:   "turn",
			networkCwdAllowed: func(cwd string) bool {
				_, ok := codexNetworkAllowedCwd(project, sessionDir, cwd)
				return ok
			},
			approveNetwork: func(r codexNetworkRequest) codexNetworkDecision {
				prompts++
				return codexNetworkAllowSession
			},
		}
		// First command prompts and enables session-wide network approval.
		if got := c.requestReply(makeEvent(project, ""))["result"].(map[string]string)["decision"]; got != "accept" || prompts != 1 {
			t.Fatalf("first call: decision=%q prompts=%d", got, prompts)
		}
		// Second command in project subdirectory auto-approves without prompting.
		if got := c.requestReply(makeEvent(sub, ""))["result"].(map[string]string)["decision"]; got != "accept" || prompts != 1 {
			t.Fatalf("second call in project subdir: decision=%q prompts=%d", got, prompts)
		}
		// Next turn in the same session also reuses the session approval.
		c.turn = "turn-2"
		m := makeEvent(sessionDir, "")
		m.Params.TurnID = "turn-2"
		if got := c.requestReply(m)["result"].(map[string]string)["decision"]; got != "accept" || prompts != 1 {
			t.Fatalf("next turn call: decision=%q prompts=%d", got, prompts)
		}
		// Out-of-project cwd is still rejected even with session network approval.
		mOut := makeEvent(outside, "")
		mOut.Params.TurnID = "turn-2"
		if got := c.requestReply(mOut)["result"].(map[string]string)["decision"]; got != "cancel" || prompts != 1 {
			t.Fatalf("outside cwd call: decision=%q prompts=%d", got, prompts)
		}
		// Filesystem escalation is still rejected even with session network approval.
		mEsc := makeEvent(project, `"fileSystem":{"write":["/"]}`)
		mEsc.Params.TurnID = "turn-2"
		if got := c.requestReply(mEsc)["result"].(map[string]string)["decision"]; got != "cancel" || prompts != 1 {
			t.Fatalf("filesystem escalation call: decision=%q prompts=%d", got, prompts)
		}
	})
}

func TestParseCodexNetworkDecision(t *testing.T) {
	for _, tc := range []struct {
		out  string
		ok   bool
		want codexNetworkDecision
	}{
		{"once\n", true, codexNetworkAllowOnce},
		{"session\n", true, codexNetworkAllowSession},
		{"once", false, codexNetworkDeny},
		{"", true, codexNetworkDeny},
		{"always", true, codexNetworkDeny},
	} {
		if got := parseCodexNetworkDecision(tc.out, tc.ok); got != tc.want {
			t.Fatalf("parseCodexNetworkDecision(%q, %v) = %v, want %v", tc.out, tc.ok, got, tc.want)
		}
	}
}
