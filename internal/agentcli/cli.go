package agentcli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/containerenv"
	"github.com/Lee-xeo/Claude-Cage/internal/guestos"
	"github.com/Lee-xeo/Claude-Cage/internal/host"
	"github.com/Lee-xeo/Claude-Cage/internal/version"
	"github.com/Lee-xeo/Claude-Cage/internal/workbench"
)

type agentReply struct {
	Protocol int                   `json:"protocol"`
	Version  string                `json:"version"`
	Profile  string                `json:"config_path,omitempty"`
	Status   string                `json:"status"`
	Data     any                   `json:"data,omitempty"`
	Error    *workbench.AgentError `json:"error,omitempty"`
}

// A shell may leave its heredoc open at EOF. Inspect the current offset
// without consuming input. If the offset is unknown, keep rejecting nonempty files.
func pendingFileInput(f *os.File, size int64) bool {
	if size == 0 {
		return false
	}
	offset, err := f.Seek(0, io.SeekCurrent)
	return err != nil || offset < size
}

func Main(args []string, stdin io.Reader, stdout io.Writer) int {
	return runAgent(args, stdin, stdout, false)
}
func ClientMain(args []string, stdin io.Reader, stdout io.Writer) int {
	return runAgent(args, stdin, stdout, true)
}
func runAgent(args []string, stdin io.Reader, stdout io.Writer, clientOnly bool) int {
	reply := agentReply{Protocol: workbench.AgentProtocol, Version: version.Version, Status: "completed"}
	finish := func(data any, err error) int {
		reply.Data = data
		code := 0
		if err != nil {
			reply.Status = "error"
			code = 1
			var ae *workbench.AgentError
			if errors.As(err, &ae) {
				reply.Error = ae
			} else {
				reply.Error = &workbench.AgentError{Code: "operation_failed", Message: "Cage could not complete the operation. Inspect diagnostics.", NextAction: "doctor"}
			}
			if reply.Error.Code == "invalid_input" || reply.Error.Code == "unknown_operation" {
				code = 2
			}
			if reply.Error.Code == "account_locked" || reply.Error.Code == "account_missing" || reply.Error.Code == "user_action_required" {
				code = 3
			}
			if reply.Error.Code == "wait_timeout" {
				code = 4
			}
		}
		if json.NewEncoder(stdout).Encode(reply) != nil {
			return 1
		}
		return code
	}
	bad := func(message string) int {
		return finish(nil, &workbench.AgentError{Code: "invalid_input", Message: message, NextAction: "capabilities"})
	}
	command := "capabilities"
	if len(args) > 0 {
		command = args[0]
		args = args[1:]
	}
	operand := ""
	if command == "call" || command == "job" || command == "request" || command == "socket" {
		if len(args) == 0 {
			return bad("call needs NAME; job needs ID; request needs METHOD /api/PATH; socket needs /api/PATH.")
		}
		operand, args = args[0], args[1:]
	}
	requestPath := ""
	if command == "request" {
		if len(args) == 0 {
			return bad("request needs METHOD /api/PATH")
		}
		requestPath, args = args[0], args[1:]
	}
	flags := flag.NewFlagSet("cage agent", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	config := flags.String("config", os.Getenv(cage.ConfigEnv), "")
	input := flags.String("input", "", "")
	output := flags.String("output", "", "")
	wait := flags.Duration("wait", 0, "")
	defaultScope := "local"
	if clientOnly {
		defaultScope = "client"
	}
	scope := flags.String("scope", defaultScope, "")
	connection := flags.String("connection", "", "")
	contentType := flags.String("content-type", "application/json", "")
	_ = flags.Bool("json", true, "")
	if flags.Parse(args) != nil || flags.NArg() != 0 {
		return bad("Usage: cage agent capabilities|doctor|init|service.start|host.inspect|call NAME|request METHOD /api/PATH|socket /api/PATH|routes|job ID|diagnostics [--config PATH] [--input -|FILE] [--wait 5m] [--output PATH]")
	}
	if *wait < 0 || *wait > 24*time.Hour {
		return bad("--wait must be between 0 and 24h.")
	}
	if *scope != "local" && *scope != "client" && *scope != "desktop" && *scope != "selected" {
		return bad("scope must be local, client, desktop or selected")
	}
	if command != "call" && command != "request" && command != "socket" && command != "job" && command != "routes" && command != "doctor" && command != "diagnostics" && (*scope != defaultScope || *connection != "") {
		return bad("scope and connection apply to call, request, socket, job, routes, doctor and diagnostics")
	}
	if *input != "" && command != "call" && command != "request" {
		return bad("--input is valid only for call and request.")
	}
	if *output != "" && command != "diagnostics" && command != "request" {
		return bad("--output is valid only for diagnostics and request.")
	}
	if *wait != 0 && command != "call" && command != "job" {
		return bad("--wait is valid only for call and job.")
	}
	if *config == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return finish(nil, err)
		}
		*config = filepath.Join(home, ".claude-cage", "config.json")
		if clientOnly {
			*config = filepath.Join(home, ".claude-cage", "client", "config.json")
		}
	}
	path, err := filepath.Abs(*config)
	if err != nil {
		return finish(nil, err)
	}
	reply.Profile = path
	// Report only the flag and reason. Raw paths may contain credentials
	// when a caller accidentally passes a JSON object instead of a file.
	if *output != "" || command == "diagnostics" {
		if !filepath.IsAbs(*output) {
			return bad("--output requires an absolute new file path.")
		}
		parent, err := os.Stat(filepath.Dir(*output))
		if err != nil {
			return bad(localFileError("--output parent", err))
		}
		if !parent.IsDir() {
			return bad("--output parent is not a directory.")
		}
		if _, err := os.Lstat(*output); err == nil {
			return bad("Choose a new --output path; existing files are preserved.")
		} else if !os.IsNotExist(err) {
			return bad(localFileError("--output", err))
		}
	}
	var reader io.Reader
	if *input == "-" {
		reader = stdin
	} else if *input != "" {
		f, err := os.Open(*input)
		if err != nil {
			return bad(localFileError("--input", err))
		}
		defer f.Close()
		if info, err := f.Stat(); err != nil {
			return bad(localFileError("--input", err))
		} else if info.IsDir() {
			return bad("--input is a directory. Choose a file.")
		}
		reader = f
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	switch command {
	case "routes":
		response, err := workbench.AgentRequest(ctx, path, workbench.AgentTarget{Scope: *scope, Connection: *connection}, "GET", "/api/agent/routes", nil, "", "")
		return finish(response.Data, err)
	case "help", "--help", "capabilities":
		return finish(map[string]any{"platform": runtime.GOOS, "arch": runtime.GOARCH, "commands": []string{"capabilities", "doctor", "init", "service.start", "host.inspect", "call NAME", "request METHOD /api/PATH", "socket /api/PATH", "routes", "job ID", "diagnostics"}, "operations": workbench.AgentOperations(), "call": "call NAME accepts only names listed in operations; the other commands run directly as cage agent COMMAND", "routes": "agent routes reads the actual registered routes from the chosen live listener", "exit_codes": map[string]int{"completed_or_accepted": 0, "operation_failed": 1, "invalid_input": 2, "user_action_required": 3, "wait_timeout": 4}, "guide": "https://claude-cage.com/docs/agent/", "scope": "local: owning workload; desktop: client configuration; selected: explicit desktop connection generation; client: lightweight client listener", "request": map[string]any{"methods": []string{"GET", "POST", "PUT", "PATCH", "DELETE", "HEAD"}, "path": "relative /api/ endpoint from the UI", "binary": "--input FILE --content-type application/octet-stream; --output ABSOLUTE_NEW_FILE", "native": "call native.submit --scope desktop; request GET /api/agent/native/ID --scope desktop; use the same native action and connection_id as the open window"}, "job_retention": "the latest job and the job it replaced (initiator records agent/desktop/setup; canceled_by and superseded_by name the cancellation source and replacement job when a running job is canceled or replaced by a stop); query promptly and never resubmit an unknown mutation automatically"}, nil)
	case "init":
		if _, err := os.Stat(path); err == nil {
			if _, err := cage.Load(path); err != nil {
				return finish(nil, &workbench.AgentError{Code: "config_invalid", Message: "Existing configuration is invalid. Preserve it and export diagnostics.", NextAction: "diagnostics"})
			}
			return finish(map[string]bool{"created": false}, nil)
		} else if !os.IsNotExist(err) {
			return finish(nil, err)
		}
		if err := host.EnsurePrivateDir(filepath.Dir(path)); err != nil {
			return finish(nil, err)
		}
		data, err := json.Marshal(cage.DefaultConfig())
		if err == nil {
			err = host.CreatePrivateFile(path, append(data, '\n'))
		}
		return finish(map[string]bool{"created": err == nil}, err)
	case "service.start":
		if clientOnly {
			return finish(nil, &workbench.AgentError{Code: "user_action_required", Message: "Open the installed Cage client to start its connection service", NextAction: "open_desktop"})
		}
		if err := host.ConfigureWindowsRuntime(); err != nil {
			return finish(nil, err)
		}
		startup, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		if err := workbench.AgentStartService(startup, path); err != nil {
			return finish(nil, err)
		}
		return finish(map[string]bool{"service_ready": true}, nil)
	case "host.inspect":
		probe, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		return finish(guestos.Inspect(probe), nil)
	case "doctor":
		if *scope != "local" {
			endpoint := "/api/client/context"
			if *scope == "selected" {
				endpoint = "/api/status"
			}
			response, err := workbench.AgentRequest(ctx, path, workbench.AgentTarget{Scope: *scope, Connection: *connection}, "GET", endpoint, nil, "", "")
			return finish(map[string]any{"scope": *scope, "snapshot": response.Data, "note": "Read-only snapshot of the explicit target. No repairs were applied.", "host_virtualization": targetVirtualizationNote(*scope)}, err)
		}
		return finish(agentDoctor(ctx, path, clientOnly), nil)
	case "diagnostics":
		if *scope != "local" {
			result, err := workbench.AgentRequest(ctx, path, workbench.AgentTarget{Scope: *scope, Connection: *connection}, "GET", "/api/diagnostics/export", nil, "", *output)
			return finish(result, err)
		}
		if err := workbench.ExportAgentDiagnostics(path, *output); err != nil {
			return finish(nil, err)
		}
		return finish(map[string]string{"path": *output}, nil)
	case "socket":
		if *input != "" || *output != "" || *wait != 0 {
			return bad("socket uses NDJSON stdin/stdout and no input/output/wait flags")
		}
		inputStream, ok := stdin.(io.ReadCloser)
		if !ok {
			inputStream = io.NopCloser(stdin)
		}
		err := workbench.AgentSocket(ctx, path, workbench.AgentTarget{Scope: *scope, Connection: *connection}, operand, inputStream, stdout)
		return finish(nil, err)
	case "request":
		if reader == nil && operand != "GET" && operand != "HEAD" {
			reader = strings.NewReader("{}")
		}
		result, err := workbench.AgentRequest(ctx, path, workbench.AgentTarget{Scope: *scope, Connection: *connection}, operand, requestPath, reader, *contentType, *output)
		var shape struct {
			ID      string `json:"id"`
			Running bool   `json:"running"`
		}
		_ = json.Unmarshal(result.Data, &shape)
		if result.HTTPStatus == 202 || (shape.ID != "" && shape.Running) {
			reply.Status = "accepted"
		}
		return finish(result, err)
	case "call", "job":
		var data json.RawMessage
		if command == "call" && directCommand(operand) {
			return finish(nil, &workbench.AgentError{Code: "unknown_operation", Message: operand + " is a top-level command, not a call operation. Run cage agent " + operand + " without call.", NextAction: operand})
		}
		if command == "call" {
			body := []byte("{}")
			// Input is read only with --input. Data already waiting on stdin
			// means the caller expected it to be read; do not run the
			// operation as if no fields had been given.
			if f, ok := stdin.(*os.File); ok && *input == "" && pendingInput(f) {
				return bad("Standard input has data, but call reads input only with --input - or --input FILE. Repeat the call with --input -.")
			}
			if *input != "" {
				body, err = io.ReadAll(io.LimitReader(reader, (12<<20)+4))
				if err != nil {
					return bad(localFileError("--input", err))
				}
				// Windows PowerShell 5.1 writes a UTF-8 BOM by default (Set-Content -Encoding UTF8).
				body = bytes.TrimPrefix(body, []byte{0xEF, 0xBB, 0xBF})
			}
			var object map[string]json.RawMessage
			if len(body) > 12<<20 || json.Unmarshal(body, &object) != nil || object == nil {
				return bad("Input must be one JSON object of at most 12 MiB.")
			}
			for _, op := range workbench.AgentOperations() {
				if op.Name == operand && !op.Mutates && len(object) > 0 {
					return bad("Read operations accept no input fields.")
				}
			}
			data, err = workbench.AgentCallTarget(ctx, path, workbench.AgentTarget{Scope: *scope, Connection: *connection}, operand, body)
		} else {
			result, e := workbench.AgentRequest(ctx, path, workbench.AgentTarget{Scope: *scope, Connection: *connection}, "GET", "/api/agent/jobs/"+operand, nil, "", "")
			data, err = result.Data, e
		}
		if err != nil {
			return finish(nil, err)
		}

		var job workbench.Job
		_ = json.Unmarshal(data, &job)
		var shape map[string]json.RawMessage
		_ = json.Unmarshal(data, &shape)
		if _, isJob := shape["running"]; job.ID == "" || !isJob {
			var native struct {
				Status string `json:"status"`
				Error  string `json:"error"`
			}
			_ = json.Unmarshal(data, &native)
			if native.Status == "pending" || native.Status == "running" {
				reply.Status = "accepted"
			}
			if native.Status == "failed" {
				return finish(data, &workbench.AgentError{Code: "native_failed", Message: native.Error, NextAction: "status"})
			}
			return finish(data, nil)
		}
		if *wait > 0 && job.Running {
			data, err = agentWaitTarget(ctx, path, workbench.AgentTarget{Scope: *scope, Connection: *connection}, job.ID, *wait)
			if err != nil {
				return finish(data, err)
			}
			_ = json.Unmarshal(data, &job)
		}
		if job.Running {
			reply.Status = "accepted"
			return finish(data, nil)
		}
		if job.Canceled {
			message := "The original job was canceled. Inspect status before retrying."
			if job.CanceledBy != "" {
				message = "The original job was canceled by " + job.CanceledBy + ". Inspect status before retrying."
			}
			return finish(data, &workbench.AgentError{Code: "job_canceled", Message: message, NextAction: "status"})
		}
		if job.Error != "" {
			return finish(data, jobFailure(job))
		}
		return finish(data, nil)
	default:
		return bad("Unknown agent command. Run cage agent capabilities.")
	}
}

func agentWait(parent context.Context, path, id string, duration time.Duration) (json.RawMessage, error) {
	return agentWaitTarget(parent, path, workbench.AgentTarget{}, id, duration)
}

func agentWaitTarget(parent context.Context, path string, target workbench.AgentTarget, id string, duration time.Duration) (json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(parent, duration)
	defer cancel()
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	var latest json.RawMessage
	for {
		select {
		case <-ctx.Done():
			return latest, &workbench.AgentError{Code: "wait_timeout", Message: "Waiting ended; the job may still be running. Query the same job id.", NextAction: "job " + id, Retryable: true}
		case <-tick.C:
			response, err := workbench.AgentRequest(ctx, path, target, "GET", "/api/agent/jobs/"+id, nil, "", "")
			data := response.Data
			if ctx.Err() != nil {
				continue
			}
			if err != nil {
				return latest, err
			}
			latest = data
			var job workbench.Job
			if json.Unmarshal(data, &job) != nil || job.ID != id {
				return data, &workbench.AgentError{Code: "job_not_found", Message: "Original job state is unavailable. Inspect status before retrying.", NextAction: "status"}
			}
			if !job.Running {
				return data, nil
			}
		}
	}
}

// jobFailure maps a finished, failed job. Only a failure the controller
// recorded as clearing by itself is retryable; everything else, including an
// interrupted or broken package state and missing permissions, is not.
func jobFailure(job workbench.Job) *workbench.AgentError {
	if job.Recovery == workbench.PackageManagerBusyRecovery {
		return &workbench.AgentError{
			Code:       "package_manager_busy",
			Message:    job.Error,
			NextAction: jobRetryAction(job.Kind),
			Retryable:  true,
		}
	}
	return &workbench.AgentError{Code: "job_failed", Message: job.Error, NextAction: "doctor"}
}

// jobRetryAction names the operation that submits the same work again.
func jobRetryAction(kind string) string {
	switch kind {
	case "start", "setup":
		return "environment.start"
	case "environment-update":
		return "environment.update"
	case "environment-tools":
		return "environment.tools"
	}
	return "status"
}

// environmentCheck reads status. A ready environment whose gate is closed
// refuses guest connections, so it is not reported as ready (#761).
func environmentCheck(state json.RawMessage) (code, status, next string) {
	var view struct {
		Ready     bool          `json:"ready"`
		Running   bool          `json:"vm_running"`
		Update    bool          `json:"environment_update_required"`
		Job       workbench.Job `json:"job"`
		BaseBuild *struct {
			Instance string `json:"instance"`
		} `json:"untracked_base_build"`
		NetworkError  string `json:"network_error"`
		NetworkPaused bool   `json:"network_paused"`
		NetworkOpen   *bool  `json:"network_open"`
		Safety        struct {
			Gate *struct {
				Mode string `json:"mode"`
			} `json:"gate"`
		} `json:"safety"`
	}
	_ = json.Unmarshal(state, &view)
	switch {
	case view.Job.Running:
		return "job_running", "waiting", "job " + view.Job.ID
	case view.BaseBuild != nil && view.BaseBuild.Instance == "base-building":
		return "untracked_base_build", "blocked", "environment.stop"
	case view.Job.Error != "" && view.Job.Recovery == workbench.PackageManagerBusyRecovery:
		return "package_manager_busy", "blocked", jobRetryAction(view.Job.Kind)
	case view.Job.Error != "":
		return "job_failed", "blocked", "diagnostics"
	case view.Update:
		return "environment_update_required", "blocked", "environment.update"
	case !view.Running || !view.Ready:
		return "environment_not_ready", "blocked", "environment.start"
	case view.NetworkError != "":
		return "network_not_ready", "blocked", "inspect_network_policy"
	case view.NetworkPaused:
		return "network_paused", "blocked", "network.check"
	case view.Safety.Gate != nil && view.Safety.Gate.Mode == cage.GateChecking:
		return "network_checking", "waiting", "status"
	case view.NetworkOpen != nil && !*view.NetworkOpen:
		return "network_closed", "blocked", "network.check"
	}
	return "environment_ready", "ok", ""
}

// directCommand reports top-level commands that agents sometimes pass to call
// because next_action names them.
func directCommand(name string) bool {
	for _, op := range workbench.AgentOperations() {
		if op.Name == name {
			return false
		}
	}
	switch name {
	case "capabilities", "doctor", "init", "service.start", "host.inspect", "routes", "diagnostics":
		return true
	}
	return false
}

// inspectHost is the same read-only probe as cage agent host.inspect. Tests
// replace it to cover every host outcome on one platform.
var inspectHost = guestos.Inspect

const clientVirtualizationNote = "轻量客户端连接远程主机，本机不运行虚拟机，无需本机虚拟化。远程主机的虚拟化由该主机检查：在远程主机上运行 cage agent doctor 或 cage agent host.inspect。"

// hostVirtualizationCheck reports whether this machine can run the local
// Debian environment, before one is installed. It reuses host.inspect's
// preflight, so it never enables features, edits boot settings or starts a
// VM. Backends that do not run a local VM say so rather than reporting a
// host failure, and a probe that could not observe the host stays unknown.
func hostVirtualizationCheck(ctx context.Context, profile string, clientOnly bool) map[string]any {
	check := func(code, status, next, message string) map[string]any {
		return map[string]any{"code": code, "status": status, "next_action": next, "message": message, "platform": runtime.GOOS + "/" + runtime.GOARCH}
	}
	switch {
	case clientOnly:
		return check("host_virtualization_not_applicable", "not_applicable", "", clientVirtualizationNote)
	case containerenv.Configured(profile):
		return check("host_virtualization_not_applicable", "not_applicable", "",
			"此配置使用容器运行时，不启动本机虚拟机，不检查本机硬件虚拟化。")
	}
	probe, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	r := inspectHost(probe)
	switch {
	case r.WorkbenchSupport == "unsupported-host":
		return check("host_virtualization_unsupported", "blocked", "use_remote_host", r.Detail+" 本机无法运行 Debian 环境，可改为连接远程主机。")
	case r.HostCheckPassed:
		return check("host_virtualization_ready", "ok", "", r.Detail)
	case r.Undetermined:
		return check("host_virtualization_unknown", "unknown", "host.inspect",
			r.Detail+" 当前上下文无法确认本机虚拟化，这不是主机不支持的结论；请在宿主普通终端运行 cage agent host.inspect 复核。")
	default:
		detail := r.Detail
		if detail == "" {
			detail = "本机虚拟化检查未通过。"
		}
		return check("host_virtualization_unavailable", "blocked", "fix_host_virtualization",
			detail+"\nCage 不会修改系统功能或启动设置；按上述说明由用户或管理员处理并重启后，重新运行 cage agent doctor。")
	}
}

// targetVirtualizationNote: a doctor aimed at another listener reads that
// target's snapshot; this machine's probe would not describe its host.
func targetVirtualizationNote(scope string) map[string]any {
	if scope == "client" {
		return map[string]any{"code": "host_virtualization_not_applicable", "status": "not_applicable", "next_action": "",
			"message": clientVirtualizationNote}
	}
	return map[string]any{"code": "host_virtualization_not_checked", "status": "unknown", "next_action": "host.inspect",
		"message": "doctor --scope " + scope + " 只读取所选目标的快照，本机虚拟化探测不能代表该目标所在主机。目标在本机时运行 cage agent host.inspect；远程主机请在该主机上运行 cage agent doctor。"}
}

func agentDoctor(ctx context.Context, path string, clientOnly bool) map[string]any {
	result := map[string]any{"note": "Read-only snapshot. No repairs were applied; missing services were not started."}
	checks := []map[string]any{}
	add := func(code, status, next string) {
		checks = append(checks, map[string]any{"code": code, "status": status, "next_action": next})
	}
	_, err := os.Stat(path)
	configMissing := os.IsNotExist(err)
	if configMissing {
		add("config_missing", "blocked", "init")
	} else if _, err := cage.Load(path); err != nil {
		add("config_invalid", "blocked", "diagnostics")
	} else {
		add("config_valid", "ok", "")
	}
	profile := filepath.Dir(path)
	if !clientOnly && !containerenv.Configured(profile) {
		switch err := cage.ValidateProfileLimaSocketPaths(profile); {
		case errors.Is(err, cage.ErrLimaSocketPathTooLong):
			checks = append(checks, map[string]any{"code": "lima_socket_path_too_long", "status": "blocked", "next_action": "use_shorter_local_config_or_storage_path", "message": err.Error()})
		case err != nil:
			checks = append(checks, map[string]any{"code": "lima_home_unavailable", "status": "blocked", "next_action": "diagnostics", "message": err.Error()})
		default:
			add("lima_socket_path", "ok", "")
		}
	}
	checks = append(checks, hostVirtualizationCheck(ctx, profile, clientOnly))
	for _, name := range []string{"account.json", "proxy/sources.json"} {
		if err := host.CheckPrivateFile(filepath.Join(profile, filepath.FromSlash(name))); err != nil && !os.IsNotExist(err) {
			add("private_file_permissions", "blocked", "repair_profile_permissions")
		}
	}
	data, err := workbench.AgentCall(ctx, path, "account.status", nil)
	if err != nil {
		code, next := "service_unavailable", "service.start"
		var ae *workbench.AgentError
		if errors.As(err, &ae) {
			code, next = ae.Code, ae.NextAction
		}
		if code == "service_unavailable" && configMissing {
			// service.start cannot load a configuration that init has not
			// created yet.
			next = "init"
		}
		add(code, "blocked", next)
		if _, err := os.Lstat(filepath.Join(profile, "account.json")); code == "service_unavailable" && !clientOnly && os.IsNotExist(err) {
			add("account_missing", "blocked", "account.create")
		}
	} else {
		var account struct {
			Exists   bool `json:"exists"`
			Unlocked bool `json:"unlocked"`
		}
		_ = json.Unmarshal(data, &account)
		if !account.Exists {
			add("account_missing", "blocked", "account.create")
		} else if !account.Unlocked {
			add("account_locked", "blocked", "account.unlock")
		} else {
			add("account_unlocked", "ok", "")
			if proxy, e := workbench.AgentCall(ctx, path, "proxy.status", nil); e == nil {
				result["proxy"] = proxy
				var view struct {
					Active        bool   `json:"active"`
					Running       bool   `json:"running"`
					State         string `json:"state"`
					RouteError    string `json:"route_error"`
					CoreAvailable *bool  `json:"core_available"`
					Sources       []any  `json:"sources"`
				}
				_ = json.Unmarshal(proxy, &view)
				if view.CoreAvailable != nil && !*view.CoreAvailable {
					// proxy.core_error names the expected location.
					add("proxy_core_missing", "blocked", "reinstall")
				}
				switch {
				case len(view.Sources) == 0:
					add("proxy_missing", "blocked", "proxy.import")
				case view.State == "unapplied" && view.RouteError == "":
					// Reapply the saved route. Selecting just its exit drops the relay hops.
					add("proxy_unapplied", "blocked", "proxy.restart")
				case !view.Active:
					add("proxy_unapplied", "blocked", "proxy.select")
				case !view.Running:
					add("proxy_stopped", "blocked", "proxy.restart")
				default:
					add("proxy_running", "ok", "")
				}
			} else {
				add("proxy_status_unavailable", "blocked", "diagnostics")
			}
			if state, e := workbench.AgentCall(ctx, path, "status", nil); e == nil {
				result["environment"] = state
				add(environmentCheck(state))
			} else {
				add("environment_status_unavailable", "blocked", "diagnostics")
			}
		}
	}
	result["checks"] = checks
	return result
}

func localFileError(option string, err error) string {
	switch {
	case errors.Is(err, os.ErrNotExist):
		return option + " not found."
	case errors.Is(err, os.ErrPermission):
		return option + " permission denied."
	default:
		return option + " is invalid or inaccessible."
	}
}
