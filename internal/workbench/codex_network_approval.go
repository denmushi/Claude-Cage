package workbench

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
)

// The approval adds network access to sandboxed exec_command calls within the
// active Codex session (once or for the remainder of the current ephemeral
// session). It never grants unrestricted execution or a persistent rule across
// sessions.
type codexNetworkRequest struct {
	Kind          string
	ItemID        string `json:"itemId"`
	EnvironmentID string `json:"environmentId"`
	Command       string
	Cwd           string
	Additional    json.RawMessage   `json:"additionalPermissions"`
	Decisions     []json.RawMessage `json:"availableDecisions"`
}

type codexNetworkDecision int

const (
	codexNetworkDeny codexNetworkDecision = iota
	codexNetworkAllowOnce
	codexNetworkAllowSession
)

func parseCodexNetworkDecision(out string, ok bool) codexNetworkDecision {
	if !ok {
		return codexNetworkDeny
	}
	switch strings.TrimSpace(out) {
	case "once":
		return codexNetworkAllowOnce
	case "session":
		return codexNetworkAllowSession
	default:
		return codexNetworkDeny
	}
}

func (r codexNetworkRequest) networkOnly() bool {
	var p struct {
		Network    *struct{ Enabled bool }
		FileSystem json.RawMessage
	}
	d := json.NewDecoder(bytes.NewReader(r.Additional))
	d.DisallowUnknownFields()
	if r.Kind != "command" || r.ItemID == "" || (r.EnvironmentID != "" && r.EnvironmentID != "local") || d.Decode(&p) != nil || p.Network == nil || !p.Network.Enabled || (len(p.FileSystem) > 0 && string(p.FileSystem) != "null") {
		return false
	}
	if !filepath.IsAbs(r.Cwd) || strings.TrimSpace(r.Command) == "" || len(r.Command) > 16384 || strings.ContainsFunc(r.Command+r.Cwd, func(v rune) bool {
		return (unicode.IsControl(v) && v != '\n' && v != '\t') || unicode.Is(unicode.Cf, v)
	}) {
		return false
	}
	return slices.ContainsFunc(r.Decisions, func(v json.RawMessage) bool { return string(v) == `"accept"` })
}

func codexNetworkAllowedCwd(project, session, rawCwd string) (string, bool) {
	cwd, err := filepath.EvalSymlinks(rawCwd)
	if err != nil {
		return "", false
	}
	for _, root := range []string{project, session} {
		real, err := filepath.EvalSymlinks(root)
		if err != nil || (cwd != real && !strings.HasPrefix(cwd, real+string(filepath.Separator))) {
			continue
		}
		return cwd, true
	}
	return "", false
}

func confirmCodexNetwork(ctx context.Context, project, session string, r codexNetworkRequest) codexNetworkDecision {
	cwd, ok := codexNetworkAllowedCwd(project, session, r.Cwd)
	if !ok {
		return codexNetworkDeny
	}
	data, err := json.Marshal(map[string]string{"cwd": cwd, "project": project, "command": r.Command})
	if err != nil {
		return codexNetworkDeny
	}
	out, ok := runCodexConfirmationOutput(ctx, data, "--confirm-codex-network")
	return parseCodexNetworkDecision(out, ok)
}
