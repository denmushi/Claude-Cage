package hostbridge

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/paths"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	defaultCommandTimeout = 2 * time.Minute
	maxCommandTimeout     = 30 * time.Minute
	commandOutputLimit    = 64 << 10
	jobRingBufferLimit    = 256 << 10

	defaultBackgroundTimeout = 30 * time.Minute
	maxBackgroundTimeout     = 6 * time.Hour
)

// Command runs shell commands and local file operations on this computer.
//
// When AllowAnyDir is false, Dirs reports the directories a command may start
// in (the first is the default). When AllowAnyDir is true, commands and local
// file tools may operate in any directory on this computer outside
// ProtectedDirs. DefaultDir supplies the active project in this mode, or an
// empty string to use the user's home directory. Without this callback, the
// first directory in Dirs is used when available.
//
// MapDir, if set, turns the directory a caller names into this computer's
// spelling of it, for callers that see the same directory under another path.
//
// Approve / ApproveFile, if set, are asked before each operation and refuse it
// by returning an error, whose text the caller sees.
//
// Jobs, if set, lets a command run in the background: the call returns at
// once and the caller reads the outcome later. Without it every call waits.
type Command struct {
	Dirs          func() []string
	MapDir        func(string) string
	Approve       func(context.Context, CommandRequest) error
	ApproveFile   func(context.Context, FileRequest) error
	Jobs          *Jobs
	AllowAnyDir   bool
	ProtectedDirs func() []string
	DefaultDir    func() string
}

// CommandRequest is one command awaiting approval. Dir is the directory it
// would run in and Project the allowed project directory that contains it (or
// empty when running outside any open project), both with symlinks resolved.
// Shell is empty when the platform's default shell is used.
type CommandRequest struct {
	Command        string
	Shell          string
	Dir            string
	Project        string
	Stdin          string
	Env            map[string]string
	Background     bool
	TimeoutSeconds int
}

type commandInput struct {
	Command        string            `json:"command" jsonschema:"the shell command to run"`
	Shell          string            `json:"shell,omitempty" jsonschema:"optional shell name; omit or use default for the system shell, or choose bash, sh, zsh on Unix or powershell, pwsh, bash, cmd on Windows"`
	Dir            string            `json:"dir,omitempty" jsonschema:"directory to run in (absolute path or ~ for home); defaults to the active project directory or home directory"`
	Stdin          string            `json:"stdin,omitempty" jsonschema:"optional standard input text piped to the command; useful for passing long prompts or data to local tools and agents"`
	Env            map[string]string `json:"env,omitempty" jsonschema:"optional extra environment variables for this command"`
	TimeoutSeconds int               `json:"timeout_seconds,omitempty" jsonschema:"stop the command after this many seconds; default 120, at most 1800; a background command defaults to 1800, at most 21600"`
	Background     bool              `json:"background,omitempty" jsonschema:"return at once with a job id instead of waiting; use for builds, test suites, other local agents, and anything that may take more than a minute, then read the result with command_job"`
}

func hostOSLabel() string {
	switch runtime.GOOS {
	case "darwin":
		return "macOS"
	case "windows":
		return "Windows"
	case "linux":
		return "Linux"
	default:
		return runtime.GOOS
	}
}

type commandOutput struct {
	Job          string `json:"job,omitempty"`
	Running      bool   `json:"running,omitempty"`
	ExitCode     int    `json:"exit_code"`
	Output       string `json:"output"`
	Truncated    bool   `json:"truncated,omitempty"`
	TimedOut     bool   `json:"timed_out,omitempty"`
	NextOffset   int    `json:"next_offset,omitempty"`
	SkippedBytes int    `json:"skipped_bytes,omitempty"`
	Warning      string `json:"warning,omitempty"`
}

//go:embed host-mode.md
var hostModeInstructions string

func (c Command) tool() *mcp.Tool {
	desc := fmt.Sprintf("Run a shell command on the user's computer (%s) and return its combined output and exit code.", hostOSLabel())
	tool := &mcp.Tool{Name: "run_command", Description: desc}
	if c.AllowAnyDir {
		tool.Description += "\n\n" + strings.TrimSpace(hostModeInstructions)
		// Claude needs the routing policy before it chooses Bash or searches for tools.
		tool.Meta = mcp.Meta{"anthropic/alwaysLoad": true}
	}
	return tool
}

// CommandToolInfos returns the canonical built-in tool descriptors for the
// commands plugin.
func CommandToolInfos(withJobs, withFiles bool) []ToolInfo {
	tools := []ToolInfo{
		{Name: "run_command", Description: "Run a shell command on the user's computer and return its output and exit code."},
	}
	if withJobs {
		tools = append(tools, ToolInfo{Name: "command_job", Description: "Read output from or stop a background command."})
	}
	if withFiles {
		tools = append(tools, fileToolInfos...)
	}
	return tools
}

// CommandTools returns the canonical built-in tool names for the commands
// plugin.
func CommandTools(withJobs, withFiles bool) []string {
	infos := CommandToolInfos(withJobs, withFiles)
	names := make([]string, len(infos))
	for i, info := range infos {
		names[i] = info.Name
	}
	return names
}

// Tools reports the model tool names registered by Command.
func (c Command) Tools() []string {
	return CommandTools(c.Jobs != nil, c.AllowAnyDir)
}

// Prompts reports the prompt names registered by Command.
func (c Command) Prompts() []string {
	return []string{"commands"}
}

// PromptList describes the prompts registered by Command.
func (c Command) PromptList() []PromptInfo {
	desc := "Run a shell command on this computer."
	if c.AllowAnyDir {
		desc = "Run shell commands, launch apps, and read or edit local files anywhere on this computer."
	}
	return []PromptInfo{{Name: "commands", Description: desc}}
}

// Register adds the run_command tool, optional background job & local file
// tools, and the slash prompt.
func (c Command) Register(server *mcp.Server) {
	mcp.AddTool(server, c.tool(), func(ctx context.Context, _ *mcp.CallToolRequest, in commandInput) (*mcp.CallToolResult, commandOutput, error) {
		out, err := c.run(ctx, in)
		return nil, out, err
	})
	if c.Jobs != nil {
		c.Jobs.register(server)
	}
	if c.AllowAnyDir {
		c.registerFileTools(server)
	}
	promptDesc := "Run a shell command on this computer."
	if c.AllowAnyDir {
		promptDesc = "Run shell commands, launch apps, and read or edit local files anywhere on this computer."
	}
	if prompt, handler := buildPluginPrompt("commands", "Computer Commands", promptDesc, c.Tools()); prompt != nil {
		server.AddPrompt(prompt, handler)
	}
}

func validateCommandEnv(env map[string]string) error {
	for k, v := range env {
		if k == "" || strings.ContainsAny(k, "=\x00") {
			return fmt.Errorf("invalid environment variable name %q", k)
		}
		if strings.ContainsRune(v, '\x00') {
			return fmt.Errorf("environment variable %q contains NUL byte", k)
		}
	}
	return nil
}

func mergeEnv(base []string, extra map[string]string) []string {
	if len(extra) == 0 {
		return base
	}
	merged := append([]string(nil), base...)
	for k, v := range extra {
		replaced := false
		for i, entry := range merged {
			eq := strings.IndexByte(entry, '=')
			if eq <= 0 {
				continue
			}
			existing := entry[:eq]
			if existing == k || (runtime.GOOS == "windows" && strings.EqualFold(existing, k)) {
				merged[i] = k + "=" + v
				replaced = true
				break
			}
		}
		if !replaced {
			merged = append(merged, k+"="+v)
		}
	}
	return merged
}

func (c Command) run(ctx context.Context, in commandInput) (commandOutput, error) {
	if strings.TrimSpace(in.Command) == "" {
		return commandOutput{}, errors.New("command is empty")
	}
	if err := validateCommandEnv(in.Env); err != nil {
		return commandOutput{}, err
	}
	shell, err := normalizeShell(in.Shell)
	if err != nil {
		return commandOutput{}, err
	}
	dir, project, err := c.resolveDir(in.Dir)
	if err != nil {
		return commandOutput{}, err
	}
	if c.Approve != nil {
		if err := c.Approve(ctx, CommandRequest{
			Command:        in.Command,
			Shell:          shell,
			Dir:            dir,
			Project:        project,
			Stdin:          in.Stdin,
			Env:            in.Env,
			Background:     in.Background,
			TimeoutSeconds: max(0, in.TimeoutSeconds),
		}); err != nil {
			return commandOutput{}, err
		}
	}
	if in.Background {
		if c.Jobs == nil {
			return commandOutput{}, errors.New("background commands are not available")
		}
		timeout := defaultBackgroundTimeout
		if in.TimeoutSeconds > 0 {
			timeout = min(time.Duration(in.TimeoutSeconds)*time.Second, maxBackgroundTimeout)
		}
		return c.Jobs.start(in.Command, shell, dir, in.Stdin, in.Env, timeout)
	}
	timeout := defaultCommandTimeout
	if in.TimeoutSeconds > 0 {
		timeout = min(time.Duration(in.TimeoutSeconds)*time.Second, maxCommandTimeout)
	}
	output := &cappedBuffer{limit: commandOutputLimit}
	return execute(ctx, in.Command, shell, dir, in.Stdin, in.Env, timeout, output)
}

type commandOutputSink interface {
	Write([]byte) (int, error)
	String() string
	truncated() bool
}

// execute runs the command until it exits, the timeout passes or ctx ends,
// collecting its output in output, which may be read meanwhile.
func execute(ctx context.Context, command, shell, dir, stdin string, extraEnv map[string]string, timeout time.Duration, output commandOutputSink) (commandOutput, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd, err := shellCommand(command, shell)
	if err != nil {
		return commandOutput{}, err
	}
	cmd.Dir = dir
	cmd.Env = mergeEnv(cmd.Env, extraEnv)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	cmd.Stdout, cmd.Stderr = output, output
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Start(); err != nil {
		return commandOutput{}, err
	}
	checkGroup := observeCommandGroup(cmd.Process)
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var waitErr error
	select {
	case waitErr = <-done:
	case <-ctx.Done():
		// The command may have started children that hold the output open,
		// so end the whole tree rather than only the shell. Retry briefly
		// while waiting so a descendant that was mid-fork when the first
		// signal arrived does not survive and hold the output pipe open.
		killTree(cmd)
		ticker := time.NewTicker(150 * time.Millisecond)
		defer ticker.Stop()
		retries := 0
	waitLoop:
		for {
			select {
			case waitErr = <-done:
				break waitLoop
			case <-ticker.C:
				if retries < 5 {
					retries++
					killTree(cmd)
				}
			}
		}
	}

	result := commandOutput{Output: output.String(), Truncated: output.truncated()}
	// Freeze the command outcome before checking for surviving processes.
	// Checking also releases the Windows accounting handle, even on timeout.
	ctxErr := ctx.Err()
	remaining := checkGroup != nil && checkGroup()
	if ctxErr != nil {
		result.TimedOut = errors.Is(ctxErr, context.DeadlineExceeded)
		result.ExitCode = -1
		return result, nil
	}
	var exit *exec.ExitError
	switch {
	case waitErr == nil || errors.Is(waitErr, exec.ErrWaitDelay):
	case errors.As(waitErr, &exit):
		result.ExitCode = exit.ExitCode()
	default:
		return result, waitErr
	}
	// The shell has exited. Any surviving group members are outside the
	// completed command's control, including when polled via command_job.
	if remaining {
		result.Warning = "The command exited, but processes it started were still running on this computer. They are not managed by command_job."
	}
	return result, nil
}

// resolveDir returns the directory to run in and the allowed project directory
// that contains it (if any). When AllowAnyDir is false, directories outside
// Dirs are refused; when AllowAnyDir is true, any existing directory outside
// ProtectedDirs is accepted and an omitted directory uses fallbackBaseDir.
func (c Command) resolveDir(requested string) (dir, project string, err error) {
	if c.AllowAnyDir {
		return c.resolveFilePath(requested, true, true)
	}
	var dirs []string
	if c.Dirs != nil {
		dirs = c.Dirs()
	}
	if len(dirs) == 0 {
		return "", "", errors.New("no project directory is available")
	}
	if requested == "" {
		requested = dirs[0]
	} else {
		requested, err = expandHomePath(requested)
		if err != nil {
			return "", "", err
		}
		if c.MapDir != nil {
			requested = c.MapDir(requested)
		}
	}
	if !filepath.IsAbs(requested) {
		return "", "", fmt.Errorf("dir must be an absolute path: %s", requested)
	}
	// Symlinks are resolved on both sides so a link inside a project
	// directory cannot stand in for somewhere outside it.
	real, err := paths.Resolve(requested)
	if err != nil {
		return "", "", err
	}
	if info, statErr := os.Stat(real); statErr != nil {
		return "", "", statErr
	} else if !info.IsDir() {
		return "", "", fmt.Errorf("dir is not a directory: %s", requested)
	}
	if c.isProtected(real) {
		return "", "", fmt.Errorf("access to protected directory is not allowed: %s", real)
	}
	for _, allowed := range dirs {
		root, err := paths.Resolve(allowed)
		if err != nil {
			continue
		}
		if _, ok := paths.In(paths.Host(real), paths.Host(root)); ok {
			return real, root, nil
		}
	}
	return "", "", fmt.Errorf("dir is outside the project directories: %s", requested)
}

// cappedBuffer keeps the start and the end of the output, since the end
// usually holds the error and the start says what ran.
type cappedBuffer struct {
	limit   int
	mu      sync.Mutex
	head    bytes.Buffer
	tail    []byte
	dropped bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	written := len(p)
	headLimit, tailLimit := b.limit/4, b.limit-b.limit/4
	if room := headLimit - b.head.Len(); room > 0 {
		n := min(room, len(p))
		b.head.Write(p[:n])
		p = p[n:]
	}
	b.tail = append(b.tail, p...)
	if over := len(b.tail) - tailLimit; over > 0 {
		b.tail = append(b.tail[:0], b.tail[over:]...)
		b.dropped = true
	}
	return written, nil
}

func (b *cappedBuffer) truncated() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.dropped
}

func (b *cappedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.dropped {
		return b.head.String() + string(b.tail)
	}
	return b.head.String() + "\n[... output truncated ...]\n" + string(b.tail)
}
