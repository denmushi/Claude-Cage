package limaembed

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
)

// A Cage environment's host agent carries every connection of the guest
// through the egress gate. When the gate cannot be installed the agent must
// end before it starts the environment: started without it, the network
// stack would dial for the guest from the host directly.
func TestHostagentEndsWhenTheGateCannotBeInstalled(t *testing.T) {
	if os.Getenv("CAGE_TEST_HOSTAGENT_RUN") == "1" {
		// Reached past the gate only if Run goes on to start the agent.
		Run([]string{"hostagent", "gate-required"})
		os.Exit(0)
	}
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for name, configure := range map[string]func(t *testing.T, profile string) string{
		"missing configuration": func(_ *testing.T, profile string) string {
			return filepath.Join(profile, "config.json")
		},
		"unreadable configuration": func(t *testing.T, profile string) string {
			path := filepath.Join(profile, "config.json")
			if err := os.WriteFile(path, []byte("{not json"), 0600); err != nil {
				t.Fatal(err)
			}
			return path
		},
		"no applied proxy": func(t *testing.T, profile string) string {
			path := filepath.Join(profile, "config.json")
			data, err := json.Marshal(cage.DefaultConfig())
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			return path
		},
	} {
		t.Run(name, func(t *testing.T) {
			profile, state := t.TempDir(), t.TempDir()
			cmd := exec.Command(program, "-test.run=^TestHostagentEndsWhenTheGateCannotBeInstalled$")
			cmd.Env = append(os.Environ(), "CAGE_TEST_HOSTAGENT_RUN=1", cage.ConfigEnv+"="+configure(t, profile),
				"AGENT_VM_STATE_DIR="+state, "HOME="+state, "USERPROFILE="+state)
			output, err := cmd.CombinedOutput()
			if err == nil {
				t.Fatalf("the agent went on without the gate:\n%s", output)
			}
			exit, ok := err.(*exec.ExitError)
			if !ok || exit.ExitCode() != 1 {
				t.Fatalf("expected the agent to end with status 1, got %v:\n%s", err, output)
			}
			// Nothing of an environment was started or recorded.
			if entries, _ := os.ReadDir(filepath.Join(state, "lima")); len(entries) != 0 {
				t.Fatalf("an environment was touched: %v", entries)
			}
			if strings.Contains(string(output), "panic:") {
				t.Fatalf("ended by a panic rather than a refusal:\n%s", output)
			}
			// The reason is left where the workbench and an export find it.
			events, err := diagnostics.New(profile).EventsSince(time.Time{}, "vm-hostagent")
			if err != nil {
				t.Fatal(err)
			}
			refused := false
			for _, event := range events {
				refused = refused || strings.Contains(event.Message, "level=fatal")
			}
			if !refused {
				t.Fatalf("no refusal was recorded: %+v", events)
			}
		})
	}
}
