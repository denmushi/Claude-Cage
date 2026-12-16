package workbench

// The agent adapter uses the same authenticated local workload as the desktop.
// It never follows the desktop gateway's currently selected remote connection.
import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
	"github.com/Lee-xeo/Claude-Cage/internal/remotehost"
)

const AgentProtocol = 1

type AgentOperation struct {
	Name         string         `json:"name"`
	Description  string         `json:"description"`
	Mutates      bool           `json:"mutates"`
	InputSchema  map[string]any `json:"input_schema"`
	method, path string
}

// Named operations are discoverable shortcuts for the same production handlers.
// AgentRequest also accepts UI endpoints so the shortcut list is not a permission boundary.
func AgentOperations() []AgentOperation {
	object := func(fields map[string]string) map[string]any {
		properties := map[string]any{}
		for name, kind := range fields {
			if kind == "array" {
				properties[name] = map[string]any{"type": kind, "items": map[string]string{"type": "string"}}
			} else {
				properties[name] = map[string]string{"type": kind}
			}
		}
		return map[string]any{"type": "object", "properties": properties, "additionalProperties": false}
	}
	from := func(value any) map[string]any { return agentSchema(reflect.TypeOf(value)) }

	var ops []AgentOperation
	add := func(name, description, method, path string, schema map[string]any) {
		ops = append(ops, AgentOperation{Name: name, Description: description, Mutates: method != "GET", InputSchema: schema, method: method, path: path})
	}
	get := func(name, description, path string) { add(name, description, "GET", path, object(nil)) }
	post := func(name, description, path string, schema map[string]any) {
		add(name, description, "POST", path, schema)
	}
	get("status", "Environment readiness, network checks and current job; while the account is locked returns only readiness and job progress with account_locked=true", "/api/status")
	get("account.status", "Account presence and lock state; no credentials", "/api/account")
	post("account.create", "Create an account only on an empty profile; user chooses the password. Returns a recovery_key once; deliver it privately to the user for secure storage", "/api/account/create", object(map[string]string{"username": "string", "password": "string", "confirm_password": "string", "avatar": "string"}))
	post("account.unlock", "Unlock using a user-provided password via private input", "/api/account/unlock", object(map[string]string{"password": "string"}))
	get("settings.get", "Read settings without proxy credentials", "/api/settings")
	post("settings.patch", "Merge specified fields under the operation lock; dry_run validates without writing; save_static_draft saves a pending non-mainland static IP baseline while keeping egress closed if live exit probing fails", "/api/agent/settings", object(map[string]string{"patch": "object", "dry_run": "boolean", "save_static_draft": "boolean"}))
	// Include the production Settings schema inside the patch field.
	ops[len(ops)-1].InputSchema["properties"].(map[string]any)["patch"] = from(Settings{})
	ops[len(ops)-1].InputSchema["properties"].(map[string]any)["patch"].(map[string]any)["properties"].(map[string]any)["exit_policy"] = object(map[string]string{"mode": "string", "scope": "string", "ip": "string", "country_code": "string", "region": "string", "city": "string"})
	post("settings.restore", "Restore the saved previous settings and restart the environment; inspect status and obtain permission to interrupt work first", "/api/restore", object(nil))
	get("proxy.status", "List source and node IDs without subscription URLs or node secrets", "/api/proxy")
	proxyFields := from(proxyInput{})["properties"].(map[string]any)
	proxy := func(action, description string, required []string, optional ...string) map[string]any {
		schema := object(nil)
		properties := schema["properties"].(map[string]any)
		for _, name := range slices.Concat(required, optional) {
			properties[name] = proxyFields[name]
		}
		if len(required) > 0 {
			schema["required"] = required
		}
		post("proxy."+action, description, "/api/proxy/"+action, schema)
		return schema
	}
	importSchema := proxy("import", "Create a source from a name and either Clash/Mihomo YAML, share links (content), or an HTTPS subscription (url). Check proxy_import counts and look up skipped nodes in proxy.status by source_id before retrying.", []string{"name"}, "content", "url", "host_download", "interval_hours")
	importSchema["anyOf"] = []map[string][]string{{"required": {"content"}}, {"required": {"url"}}}
	proxy("refresh", "Refresh the source id from proxy.status. Local sources need new content. Use confirm_refresh with the reviewed job ID to confirm a conflicting update.", []string{"id"}, "content", "host_download", "confirm_refresh")
	proxy("edit", "Edit a source by id from proxy.status. Supply its name, an optional subscription URL and the refresh interval in hours. Omitting the interval selects manual refresh.", []string{"id", "name"}, "url", "interval_hours")
	editNode := proxy("edit-node", "Set server and server_port on a local node, or reality_mlkem on a VLESS REALITY node. Use source to follow the subscription or local profile, on or off to retain a local choice across refreshes. Read id and node_id from proxy.status.", []string{"id", "node_id"}, "server", "server_port", "reality_mlkem")
	editNode["anyOf"] = []map[string][]string{{"required": {"server", "server_port"}}, {"required": {"reality_mlkem"}}}
	editNode["properties"].(map[string]any)["reality_mlkem"] = map[string]any{"type": "string", "enum": []string{"source", "on", "off"}}
	proxy("delete", "Remove the source identified by id from proxy.status.", []string{"id"})
	proxy("select", "Select one exit by node_id. For multiple hops use proxy.route.", []string{"node_id"}, "port")
	routeSchema := proxy("route", "Apply node_ids or structured hops in order from entry to final exit. The final hop must be a single node. If proxy_check_pending is true, the route was applied without verifying connectivity. Use settings.probe to check the exit.", nil, "node_ids", "hops", "port")
	routeSchema["oneOf"] = []map[string][]string{{"required": {"node_ids"}}, {"required": {"hops"}}}
	routeSchema["examples"] = []map[string][]string{{"node_ids": {"relay-node-id", "exit-node-id"}}}
	proxy("restart", "Restart the current proxy route, optionally changing its listening port.", nil, "port")
	proxy("stop", "Stop the proxy and close external networking.", nil)
	get("guest.options", "Whether the environment is new, and any installation an earlier version left unfinished", "/api/environment/guest-systems")
	get("initialization.status", "Read initial setup state; desktop_active indicates desktop first-run onboarding is active", "/api/environment/initialization")
	post(agentInitializationRecovery, "action: begin, install, release or complete; release lets the agent start the environment while desktop first-run onboarding is open; complete requires verified readiness", "/api/environment/initialization", object(map[string]string{"action": "string"}))
	post("environment.start", "Start or resume installation. Omit guest_system for an existing environment; returns state_conflict while desktop first-run onboarding is active unless initialization.set release was called", "/api/start", from(guestInstallRequest{}))
	post("environment.stop", "Stop the environment and active terminals; preserves persistent data", "/api/stop", object(nil))
	get("environment.versions", "Read installed component and tool versions", "/api/environment/versions")
	post("environment.update", "Update guest components; may restart guest services", "/api/environment/update", object(nil))
	post("environment.tools", "Update tools to this build's versions", "/api/environment/tools", object(nil))
	get("resources.get", "Read platform resource limits and recommendations", "/api/environment/resources")
	post("resources.set", "Save allocation={automatic,memory_gib,cpus}; send {} separately to apply and restart", "/api/environment/resources", object(map[string]string{"allocation": "object"}))
	ops[len(ops)-1].InputSchema["properties"].(map[string]any)["allocation"] = object(map[string]string{"automatic": "boolean", "memory_gib": "integer", "cpus": "integer"})
	get("storage.get", "Read storage location and migration prerequisites", "/api/environment/storage")
	post("storage.set", "Choose a new storage directory. Copy directory, has_environment and missing from storage.get into previous, migrate and missing. Migration stops running tasks.", "/api/environment/storage", from(storageChangeRequest{}))
	post("network.check", "Run existing safety checks; may reopen networking when checks pass", "/api/safety/check", object(nil))
	post("network.pause", "Close external networking and persist pause intent", "/api/safety/close", object(nil))
	post("project.open", "Grant access only to a user-authorized directory; add=true remembers the grant", "/api/projects/open", object(map[string]string{"workspace": "string", "add": "boolean", "activate": "boolean"}))
	post("project.save", "Save a named project with user-authorized folders. For a new project, omit workspace; the first folder becomes its stable default directory. To edit, provide its existing workspace and keep that folder. Returns approval if macOS authorization is needed; retry the same request after approval", "/api/projects/save", from(projectGroup{}))
	post("project.remove", "Remove a project and revoke every bound folder share. Close its terminals, running sessions and editors first. Preserve files and history", "/api/projects/remove", object(map[string]string{"workspace": "string"}))
	post("project.refresh", "Linux guests only: forget cached names and attributes of project files so host-side changes show at once", "/api/projects/refresh", object(nil))

	for _, action := range []string{"profile", "password", "lock", "logout", "suspend"} {
		schema := object(nil)
		if action == "profile" {
			schema = object(map[string]string{"username": "string", "avatar": "string"})
		}
		if action == "password" {
			schema = object(map[string]string{"old_password": "string", "password": "string", "confirm_password": "string"})
		}
		post("account."+action, "Same account action and verification as the workbench", "/api/account/"+action, schema)
	}
	get("appearance.get", "Read complete appearance and saved themes", "/api/appearance")
	post("appearance.set", "Save complete appearance using the workbench validator", "/api/appearance", from(Appearance{}))
	get("appearance.codex", "Read the same local Codex appearance import as the UI", "/api/appearance/codex")
	post("appearance.guest-theme", "Record and sync the resolved light or dark appearance variant to the guest environment when guest theme sync is enabled", "/api/appearance/guest-theme", object(map[string]string{"variant": "string"}))
	post("settings.probe", "Probe actual exit location for a complete settings draft", "/api/settings/probe", from(Settings{}))
	post("settings.dns_check", "Test configured encrypted DNS endpoints through the selected proxy for a complete settings draft", "/api/settings/dns-check", from(Settings{}))
	get("proxy.connections", "Inspect live proxy connections", "/api/proxy/connections")
	get("proxy.logs", "Inspect proxy logs", "/api/proxy/logs")
	post("proxy.delay", "Measure one node (node_id) or up to 300 nodes four at a time (node_ids); returns per-node results and the fastest working node as best without changing the selection", "/api/proxy/delay", object(map[string]string{"node_id": "string", "node_ids": "array"}))
	add("guest.reselect", "Clear only the same unstarted installation the UI can reselect", "DELETE", "/api/environment/guest-systems", object(map[string]string{"id": "string"}))
	get("claude-accounts.get", "Read account roster, quotas, scheduling and per-account setup notices", "/api/claude-accounts")
	post("claude-accounts.change", "Apply the same join, cancel, update, scheduling, refresh and removal actions as the UI", "/api/claude-accounts", from(claudeAccountInput{}))
	get("vault.get", "List metadata; passwords remain hidden exactly as in the UI", "/api/vault")
	post("vault.change", "Save/delete/unblock; reveal requires the same account_password reauthentication as the UI", "/api/vault", object(map[string]string{"action": "string", "entry": "object", "id": "string", "origin": "string", "account_password": "string"}))
	ops[len(ops)-1].InputSchema["properties"].(map[string]any)["entry"] = from(vaultEntry{})
	post("vault.browser", "Use the browser vault's existing save/fill/block actions", "/api/vault/browser", from(vaultBrowserInput{}))
	get("mobile.get", "Inspect paired mobile devices", "/api/mobile-pair")
	post("mobile.pair", "Generate a phone pairing invitation", "/api/mobile-pair", object(map[string]string{"admin": "string", "relay": "string"}))
	add("mobile.remove", "Remove one paired device by id, or all paired devices when id is omitted", "DELETE", "/api/mobile-pair", object(map[string]string{"id": "string"}))
	get("tailscale.get", "Read guest private-network state", "/api/tailscale")
	for _, action := range []string{"install", "connect", "login", "disconnect", "logout", "control-server", "add-key", "remove-key"} {
		schema := object(nil)
		if action == "add-key" || action == "remove-key" {
			schema = object(map[string]string{"key": "string"})
		} else if action == "control-server" {
			schema = object(map[string]string{"control_url": "string"})
		}
		post("tailscale."+action, "Run the same Tailscale action as the workbench", "/api/tailscale/"+action, schema)
	}
	get("browser.preferences.get", "Read the browser homepage", "/api/browser/preferences")
	post("browser.preferences.set", "Apply and persist the browser homepage with the same rollback as the UI", "/api/browser/preferences", object(map[string]string{"browser_home_url": "string"}))
	get("browser.tabs", "Read browser tabs and state", "/api/browser/tabs")
	for _, action := range []string{"settings", "cookies", "history", "extensions", "internal-page", "info", "new", "activate", "close", "navigate", "back", "forward", "reload", "editor", "editor-restart", "split"} {
		post("browser."+action, "Use the browser's existing workbench action", "/api/browser/"+action, from(browserInput{}))
	}
	get("favorites.get", "Read bookmarks and folders", "/api/favorites")
	post("favorites.change", "Save, move, reorder or delete using the same collection owner", "/api/favorites", from(favoriteChange{}))
	get("terminals.get", "Read terminal sessions", "/api/terminals")
	post("terminals.create", "Create the same shell/Claude terminal as the UI", "/api/terminals", from(terminalRequest{}))
	get("client.context", "Read the desktop connection generation; use desktop scope", "/api/client/context")
	get("client.hosts", "Read saved SSH hosts; use desktop scope", "/api/client/hosts")
	post("client.hosts.create", "Save an SSH host through the desktop store", "/api/client/hosts", from(remotehost.HostProfile{}))
	get("client.local-status", "Inspect local workload from the desktop chooser", "/api/client/local-status")
	for _, action := range []string{"candidate", "commit", "cancel", "disconnect", "local-stop"} {
		post("client."+action, "Use the desktop chooser's same explicit connection/candidate protocol", "/api/client/"+action, from(switchRequest{}))
	}
	post("client.trusted-login", "Use resume/enable/disable/protect through the desktop's native trusted-login owner; a fresh profile registers with account.create first", "/api/client/trusted-login", object(map[string]string{"action": "string", "password": "string", "connection_id": "string"}))
	post("native.submit", "Queue an existing native bridge action or clientPreferences request for the desktop window; use desktop scope", "/api/agent/native", object(map[string]string{"request": "object", "connection_id": "string"}))

	get("diagnostics.status", "Read log collection status", "/api/diagnostics")
	return ops
}

type AgentError struct {
	Code       string `json:"code"`
	Message    string `json:"message"`
	NextAction string `json:"next_action"`
	Retryable  bool   `json:"retryable"`
	HTTPStatus int    `json:"http_status,omitempty"`
	MeasuredIP string `json:"measured_ip,omitempty"`
}

func (e *AgentError) Error() string { return e.Message }

const (
	accountMissingRecovery      = "account-missing"
	agentCapabilitiesRecovery   = "capabilities"
	agentInitializationRecovery = "initialization.set"
)

// agentResponseError maps a controller response. Its recovery header names a
// more specific next step than the status code alone.
func agentResponseError(code int, recovery string) *AgentError {
	e := agentHTTPError(code)
	if code == http.StatusLocked && recovery == accountMissingRecovery {
		e.Code = "account_missing"
		e.Message = "Create the Cage account before configuring the environment."
		e.NextAction = "account.create"
	}
	return e
}

func agentHTTPError(code int) *AgentError {
	e := &AgentError{Code: "request_rejected", Message: "Cage rejected the operation. Check the input and run doctor.", NextAction: "doctor", HTTPStatus: code}
	switch code {
	case 401:
		// service.start reuses a running controller, so it cannot renew a
		// rejected session.
		e.Code = "authentication_failed"
		e.Message = "The controller rejected this session. Reopen the workbench from the Cage app, then retry."
		e.NextAction = "open_desktop"
	case 423:
		e.Code = "account_locked"
		e.Message = "Unlock Cage before configuring the environment."
		e.NextAction = "account.unlock"
	case 403:
		e.Code = "user_action_required"
		e.Message = "This operation requires a local system or account action."
		e.NextAction = "open_desktop"
	case 409:
		e.Code = "state_conflict"
		e.Message = "The environment state does not permit this operation. Read status before retrying."
		e.NextAction = "status"
	case 410:
		e.Code = "job_not_found"
		e.Message = "The original job is no longer available. Inspect state before submitting again."
		e.NextAction = "status"
	case 404:
		e.Code = "unsupported_operation"
		e.Message = "This controller or guest does not support the operation."
		e.NextAction = "capabilities"
	case 429, 503:
		e.Code = "service_busy"
		e.NextAction = "status"
		e.Retryable = true
	}
	return e
}

// AgentStartService starts only an absent service. It never hands off, upgrades
// or stops an existing controller as a side effect of an agent call.
func AgentStartService(ctx context.Context, configPath string) error {
	profile := filepath.Dir(configPath)
	// A simultaneous start can hold the profile lock before publishing its
	// control record. Reuse that controller once it is ready.
	c, err := waitControllerReady(ctx, profile)
	if errors.Is(err, errControllerUnavailable) {
		c, err = startController(ctx, configPath)
		if err != nil {
			if ctx.Err() != nil {
				return &AgentError{Code: "service_start_timeout", Message: "The controller has not become ready. It may still be starting.", NextAction: "doctor", Retryable: true}
			}
			return &AgentError{Code: "service_start_failed", Message: "Cage could not start its controller.", NextAction: "doctor"}
		}
	} else if err != nil {
		return &AgentError{Code: "service_unavailable", Message: "The controller cannot be authenticated. Preserve its data and inspect diagnostics.", NextAction: "doctor"}
	}
	defer c.close()
	return agentCheckController(c, configPath)
}

// A native launcher can spell the same profile directory through a system
// alias (such as /tmp on macOS). Keep the configuration filename pinned.
func sameControllerConfig(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	a, b = filepath.Clean(a), filepath.Clean(b)
	if a == b {
		return true
	}
	if filepath.Base(a) != filepath.Base(b) {
		return false
	}
	left, err := os.Stat(filepath.Dir(a))
	if err != nil {
		return false
	}
	right, err := os.Stat(filepath.Dir(b))
	return err == nil && os.SameFile(left, right)
}

func agentCheckController(c *controllerClient, configPath string) error {
	want, err := currentController()
	if err != nil || !want.matches(c.launch.Controller) || c.launch.DesktopGateway || c.launch.ClientOnly {
		return &AgentError{Code: "controller_mismatch", Message: "Use the CLI shipped with the running workload. No controller was replaced.", NextAction: "open_desktop"}
	}
	if !sameControllerConfig(c.launch.ConfigPath, configPath) {
		return &AgentError{Code: "config_path_mismatch", Message: "This directory's controller uses a different configuration filename. Use its original absolute config path.", NextAction: "doctor"}
	}
	return nil
}

func agentConnect(ctx context.Context, configPath string) (*controllerClient, error) {
	c, err := connectController(filepath.Dir(configPath))
	if err != nil {
		return nil, &AgentError{Code: "service_unavailable", Message: "The local Cage controller is unavailable. Run the top-level command cage agent service.start (not call), open the Cage app, or run doctor.", NextAction: "service.start"}
	}
	fail := func(err error) (*controllerClient, error) { c.close(); return nil, err }
	if err := agentCheckController(c, configPath); err != nil {
		return fail(err)
	}
	u, _ := url.Parse(c.launch.URL)
	code, err := c.callContext(ctx, "POST", "/api/session", map[string]string{"token": u.Fragment}, nil)
	if err != nil || code != 200 {
		return fail(agentHTTPError(401))
	}
	c.setTrustedViewCookie(u)
	return c, nil
}

func AgentCall(ctx context.Context, configPath, operation string, input json.RawMessage) (json.RawMessage, error) {
	return AgentCallTarget(ctx, configPath, AgentTarget{}, operation, input)
}

func agentValidateInput(input json.RawMessage, op AgentOperation) error {
	if len(input) == 0 {
		input = json.RawMessage(`{}`)
	}
	var value map[string]json.RawMessage
	if json.Unmarshal(input, &value) != nil || value == nil {
		return &AgentError{Code: "invalid_input", Message: "Expected one JSON object.", NextAction: "capabilities"}
	}
	properties := op.InputSchema["properties"].(map[string]any)
	for key := range value {
		if _, ok := properties[key]; !ok {
			return &AgentError{Code: "invalid_input", Message: "Unknown input field for " + op.Name + ". " + op.Description, NextAction: "capabilities"}
		}
	}
	return nil
}

func AgentJob(ctx context.Context, configPath, id string) (json.RawMessage, error) {
	if len(id) != 12 || strings.Trim(id, "0123456789abcdef") != "" {
		return nil, &AgentError{Code: "invalid_input", Message: "Expected a 12-character job id.", NextAction: "status"}
	}
	return agentRequest(ctx, configPath, "GET", "/api/agent/jobs/"+id, nil)
}

func agentRequest(ctx context.Context, configPath, method, path string, input json.RawMessage) (json.RawMessage, error) {
	response, err := AgentRequest(ctx, configPath, AgentTarget{}, method, path, strings.NewReader(string(input)), "application/json", "")
	return response.Data, err
}

func (s *Server) agentRoutes(mux routeRegistrar) {
	mux.HandleFunc("GET /api/agent/jobs/{id}", func(w http.ResponseWriter, r *http.Request) {
		job, ok := s.jobs.find(r.PathValue("id"))
		if !ok {
			http.Error(w, "Original job no longer available", http.StatusGone)
			return
		}
		jsonReply(w, job)
	})
	mux.HandleFunc("POST /api/agent/settings", s.agentSettings)
}

type lockedAgentStatus struct {
	AccountLocked bool           `json:"account_locked"`
	Ready         bool           `json:"ready"`
	Running       bool           `json:"vm_running"`
	NetworkOpen   bool           `json:"network_open"`
	NetworkPaused bool           `json:"network_paused"`
	Job           lockedAgentJob `json:"job"`
}

// This view is also used inside locked status responses. Only these fields may
// cross the account lock. In particular Job.Message can contain app titles or paths.
type lockedAgentJob struct {
	AccountLocked bool                 `json:"account_locked"`
	ID            string               `json:"id"`
	Kind          string               `json:"kind"`
	Initiator     string               `json:"initiator,omitempty"`
	Running       bool                 `json:"running"`
	Message       string               `json:"message"`
	Error         string               `json:"error,omitempty"`
	Canceled      bool                 `json:"canceled,omitempty"`
	CanceledBy    string               `json:"canceled_by,omitempty"`
	SupersededBy  string               `json:"superseded_by,omitempty"`
	SetupProgress *lockedSetupProgress `json:"setup_progress,omitempty"`
}

type lockedSetupProgress struct {
	Phase    string `json:"phase"`
	Received *int64 `json:"received,omitempty"`
	Total    int64  `json:"total,omitempty"`
}

// lockedAgentRead lets an agent keep following its job and the environment's
// readiness after the shared account was locked mid-job, for example when the
// desktop window quit. Other requests, including the workbench's own polling,
// keep receiving 423 so the window still shows its lock screen.
func (s *Server) lockedAgentRead(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodGet || r.Header.Get(jobInitiatorHeader) != jobInitiatorAgent {
		return false
	}
	if r.URL.Path == "/api/status" {
		running := s.vmRunning()
		job := lockedJob(s.jobs.snapshot())
		s.mu.Lock()
		view := lockedAgentStatus{AccountLocked: true, Ready: s.ready, Running: running, NetworkOpen: s.networkOpenLocked(time.Now()), NetworkPaused: s.networkPaused, Job: job}
		s.mu.Unlock()
		jsonReply(w, view)
		return true
	}
	id, ok := strings.CutPrefix(r.URL.Path, "/api/agent/jobs/")
	if !ok || id == "" || strings.Contains(id, "/") {
		return false
	}
	job, found := s.jobs.find(id)
	if !found {
		http.Error(w, "Original job no longer available", http.StatusGone)
		return true
	}
	jsonReply(w, lockedJob(job))
	return true
}

func lockedJob(job Job) lockedAgentJob {
	view := lockedAgentJob{
		AccountLocked: true, ID: job.ID, Kind: job.Kind, Initiator: job.Initiator,
		Running: job.Running, Canceled: job.Canceled, CanceledBy: job.CanceledBy,
		SupersededBy: job.SupersededBy,
	}
	switch {
	case job.Running:
		view.Message = "进行中"
	case job.Canceled:
		view.Message = "已取消"
	case job.Error != "":
		view.Message = "操作失败"
		view.Error = "解锁 Cage 后可查看失败原因"
	case job.ID != "":
		view.Message = "已完成"
	}
	if p := job.SetupProgress; p != nil {
		switch p.Phase {
		case "image", "packages", "tools", "services":
			view.SetupProgress = &lockedSetupProgress{Phase: p.Phase, Received: p.Received, Total: p.Total}
		}
	}
	return view
}

var agentOperationNames = sync.OnceValue(func() map[string]bool {
	names := map[string]bool{}
	for _, op := range AgentOperations() {
		names[op.Name] = true
	}
	return names
})

func agentRedact(data string) string {
	var value any
	if json.Unmarshal([]byte(data), &value) != nil {
		return diagnostics.Redact(data)
	}
	var clean func(any)
	clean = func(value any) {
		switch v := value.(type) {
		case map[string]any:
			for key, item := range v {
				if text, ok := item.(string); ok && (key == "error" || key == "log" || key == "message" || key == "reason" || strings.HasSuffix(key, "_error")) {
					v[key] = diagnostics.Redact(text)
				} else {
					clean(item)
				}
			}
		case []any:
			for _, item := range v {
				clean(item)
			}
		}
	}
	clean(value)
	body, _ := json.Marshal(value)
	return string(body)
}

func (s *Server) agentSettings(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Patch           map[string]json.RawMessage `json:"patch"`
		DryRun          bool                       `json:"dry_run"`
		SaveStaticDraft bool                       `json:"save_static_draft"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if home, ok := in.Patch["browser_home_url"]; ok && !in.DryRun {
		if len(in.Patch) != 1 {
			w.Header().Set("X-Cage-Recovery", "browser.preferences.set")
			http.Error(w, "Change browser_home_url through browser.preferences.set separately from environment settings", 400)
			return
		}
		var value string
		if json.Unmarshal(home, &value) != nil {
			http.Error(w, "Invalid browser_home_url", 400)
			return
		}
		s.saveBrowserHome(w, r, value)
		return
	}
	if len(in.Patch) == 0 {
		http.Error(w, "patch must contain at least one setting", 400)
		return
	}
	propose := func() (savedProfile, error) {
		old, err := loadConfig(s.configPath)
		if err != nil {
			return savedProfile{}, err
		}
		s.mu.Lock()
		p := s.preferences
		s.mu.Unlock()
		data, _ := json.Marshal(settingsView(old, p))
		fields := map[string]json.RawMessage{}
		_ = json.Unmarshal(data, &fields)
		if err := mergeAgentSettings(fields, in.Patch); err != nil {
			return savedProfile{}, err
		}
		data, _ = json.Marshal(fields)
		var input Settings
		d := json.NewDecoder(bytes.NewReader(data))
		d.DisallowUnknownFields()
		if d.Decode(&input) != nil {
			return savedProfile{}, errors.New("unknown setting or invalid value")
		}
		if _, err := validateBrowserHome(input.BrowserHomeURL); err != nil {
			return savedProfile{}, err
		}
		c, p, err := proposedSettings(input, old, s.profile)
		return savedProfile{Config: c, Preferences: p}, err
	}
	// Validate even when a different job is running; the real mutation reloads
	// current settings only after acquiring the shared operation lock.
	v, err := propose()
	if err != nil {
		requestError(w, err)
		return
	}
	if in.DryRun {
		jsonReply(w, settingsView(v.Config, v.Preferences))
		return
	}
	s.launchRequest(w, r, "settings", func() error {
		v, err := propose()
		if err != nil {
			return err
		}
		return s.applyWithOptions(v, true, in.SaveStaticDraft)
	})
}

// An exit_policy patch must retain its existing IP/region anchor when only one
// field changes. Null never clears a setting implicitly.
func mergeAgentSettings(current, patch map[string]json.RawMessage) error {
	for key, value := range patch {
		value = bytes.TrimSpace(value)
		if bytes.Equal(value, []byte("null")) {
			return errors.New("settings cannot be null")
		}
		var nested map[string]json.RawMessage
		if len(value) > 0 && value[0] == '{' && json.Unmarshal(value, &nested) == nil {
			existing := map[string]json.RawMessage{}
			_ = json.Unmarshal(current[key], &existing)
			if existing == nil {
				existing = map[string]json.RawMessage{}
			}
			if err := mergeAgentSettings(existing, nested); err != nil {
				return err
			}
			value, _ = json.Marshal(existing)
		}
		current[key] = value
	}
	return nil
}

func agentSchema(t reflect.Type) map[string]any {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.Struct:
		properties := map[string]any{}
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			if f.PkgPath != "" {
				continue
			}
			if f.Anonymous {
				for name, schema := range agentSchema(f.Type)["properties"].(map[string]any) {
					properties[name] = schema
				}
				continue
			}
			name := strings.Split(f.Tag.Get("json"), ",")[0]
			if name != "" && name != "-" {
				properties[name] = agentSchema(f.Type)
			}
		}
		return map[string]any{"type": "object", "properties": properties, "additionalProperties": false}
	case reflect.Map:
		return map[string]any{"type": "object", "additionalProperties": agentSchema(t.Elem())}
	case reflect.Slice, reflect.Array:
		return map[string]any{"type": "array", "items": agentSchema(t.Elem())}
	case reflect.Bool:
		return map[string]any{"type": "boolean"}
	case reflect.Int, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint32, reflect.Uint64:
		return map[string]any{"type": "integer"}
	case reflect.Float32, reflect.Float64:
		return map[string]any{"type": "number"}
	default:
		return map[string]any{"type": "string"}
	}
}
