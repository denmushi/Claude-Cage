package managedproxy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
	"github.com/Lee-xeo/Claude-Cage/internal/host"
	"go.yaml.in/yaml/v3"
)

// errCoreFromOtherInstall refuses to stop a core that is still running from
// another install directory. A record whose process has exited is stale
// whichever directory wrote it, and is discarded instead (#1439).
var errCoreFromOtherInstall = errors.New("Cage 代理进程不属于当前安装目录")

// Preserve causes for errors.Is/As without exposing private socket paths,
// request URLs, credentials or response contents in displayed/logged errors.
type coreError struct {
	stage  string
	err    error
	status int // HTTP status from the core API, 0 when no response arrived
}

func (e *coreError) Error() string {
	message := "Cage 代理核心操作失败（" + e.stage + "）"
	var nested *coreError
	var errno syscall.Errno
	var network net.Error
	switch {
	case e.err == nil:
		return message
	case errors.As(e.err, &nested):
		return message + ": " + nested.Error()
	case errors.Is(e.err, context.Canceled):
		return message + ": context canceled"
	case errors.Is(e.err, context.DeadlineExceeded):
		return message + ": context deadline exceeded"
	case errors.As(e.err, &errno):
		return fmt.Sprintf("%s: errno %d", message, errno)
	case errors.As(e.err, &network) && network.Timeout():
		return message + ": timeout"
	default:
		return fmt.Sprintf("%s: %T", message, e.err)
	}
}

func (e *coreError) Unwrap() error { return e.err }

// CorePath deliberately never searches PATH or another application's bundle.
func CorePath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return corePathFor(exe)
}

// corePathFor resolves symlinks first (macOS os.Executable keeps an install-cli
// alias), so only the real Cage executable's directory is searched.
func corePathFor(exe string) (string, error) {
	if runtime.GOOS != "windows" {
		resolved, err := filepath.EvalSymlinks(exe)
		if err != nil {
			return "", &coreError{stage: "解析 cage 可执行文件", err: err}
		}
		exe = resolved
	}
	name := "mihomo"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	for _, p := range []string{filepath.Join(filepath.Dir(exe), name), filepath.Join(filepath.Dir(exe), "..", "proxy-core", name)} {
		if st, e := os.Stat(p); e == nil && st.Mode().IsRegular() && (runtime.GOOS == "windows" || st.Mode()&0111 != 0) {
			return filepath.Clean(p), nil
		}
	}
	return "", missingCoreError(name, runtime.GOOS)
}

// missingCoreError names where CorePath looks, without the host path.
func missingCoreError(name, goos string) error {
	build := "源码构建请运行 make cage-core"
	if goos == "windows" {
		build = "源码构建请运行 scripts/build-windows.ps1"
	}
	return fmt.Errorf("Cage 随附代理核心缺失：%s 应与 cage 可执行文件位于同一目录，或位于其上级目录的 proxy-core 中；请重新安装完整应用，%s", name, build)
}
func Validate(ctx context.Context, profile string, s Store) error {
	core, err := CorePath()
	if err != nil {
		return err
	}
	b, err := s.Runtime(profile)
	if err != nil {
		return err
	}
	dir := Dir(profile)
	if err = host.EnsurePrivateDir(dir); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "validate-*.yaml")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = host.ProtectFile(f.Name()); err != nil {
		f.Close()
		return err
	}
	if _, err = f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return validateCoreConfig(ctx, profile, core, dir, f.Name())
}

type validationFailure struct {
	message string
	cause   error
}

func (e *validationFailure) Error() string { return e.message }
func (e *validationFailure) Unwrap() error { return e.cause }

// A validator may fail before writing any output. Keep its exit status even
// then, without copying command arguments or configuration into the event.
func validateCoreConfig(parent context.Context, profile, core, dir, config string) error {
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, core, "-t", "-d", dir, "-f", config)
	host.HideCommandWindow(cmd)
	cmd.Env = coreEnvironment(dir)
	log := diagnostics.New(profile)
	output := log.Stream("proxy-validation", "error")
	cmd.Stdout, cmd.Stderr = output, output
	err := cmd.Run()
	_ = output.Close()
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		_ = log.Record("error", "proxy-validation", ctx.Err().Error())
		if parent.Err() != nil {
			return parent.Err()
		}
		return &validationFailure{"代理核心启动超时，请查看私有代理日志", ctx.Err()}
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		_ = log.Record("error", "proxy-validation", fmt.Sprintf("exit_code=%d %s", exit.ExitCode(), exit.ProcessState))
		if exit.Exited() {
			return &validationFailure{"随附的 Mihomo 核心未通过配置校验，请核对节点协议和参数；可在设置的“日志与诊断”中导出诊断包查看校验记录；原配置已保留", exit}
		}
		return &validationFailure{"代理核心启动失败，请查看私有代理日志", exit}
	}
	cause := &coreError{stage: "启动配置校验", err: err}
	_ = log.Record("error", "proxy-validation", cause.Error())
	return &validationFailure{"无法启动 Cage 自带代理核心", cause}
}

func API(ctx context.Context, profile, method, path string, body any, reply any) error {
	return apiOnSocket(ctx, Socket(profile), method, path, body, reply)
}

func apiOnSocket(ctx context.Context, socketPath, method, path string, body any, reply any) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return requestOnSocket(ctx, socketPath, method, path, body, reply)
}

// ProbeDelay measures one node against one target using the interactive speed-test budget.
func ProbeDelay(ctx context.Context, profile, route, target string) (int, error) {
	return probeDelay(ctx, profile, route, target, 5*time.Second)
}

// WarmSelectedRoute gives the applied chain time for its first connection
// after a network change. A controller probe supplies no guest exit evidence.
func WarmSelectedRoute(ctx context.Context, profile, target string) error {
	_, err := probeDelay(ctx, profile, Group, target, 20*time.Second)
	return err
}

func probeDelay(ctx context.Context, profile, route, target string, budget time.Duration) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, budget+5*time.Second)
	defer cancel()
	path := fmt.Sprintf("/proxies/%s/delay?timeout=%d&url=%s", url.PathEscape(route), budget.Milliseconds(), url.QueryEscape(target))
	var result struct {
		Delay int `json:"delay"`
	}
	err := requestOnSocket(ctx, Socket(profile), http.MethodGet, path, nil, &result)
	return result.Delay, err
}

func requestOnSocket(ctx context.Context, socketPath, method, path string, body any, reply any) error {
	tr := &http.Transport{Proxy: nil, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "unix", socketPath)
	}}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("redirect refused") }}
	var data []byte
	var err error
	if body != nil {
		data, err = json.Marshal(body)
		if err != nil {
			return &coreError{stage: "api.encode", err: err}
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://cage-proxy"+path, bytes.NewReader(data))
	if err != nil {
		return &coreError{stage: "api.request", err: err}
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := client.Do(req)
	if err != nil {
		return &coreError{stage: "api.transport", err: err}
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return &coreError{stage: fmt.Sprintf("api.http-%d", res.StatusCode), status: res.StatusCode}
	}
	if reply != nil {
		if err := json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(reply); err != nil {
			return &coreError{stage: "api.decode", err: err}
		}
	}
	return nil
}

// DelayFailure gives the UI a stable label independently of the localized
// message. Unknown failures carry no claim about whether a node is loaded.
type DelayFailure struct {
	Code string
	error
}

// DelayError explains a failed /proxies/{id}/delay call. Checked against the
// bundled mihomo v1.19.33 hub/route: 404 when the node is not loaded
// (findProxyByName), 504 when the test timed out, 503 when the node failed to
// connect or respond, 400 for an invalid query. 408 is not sent by that version
// and is treated as a timeout only for forward compatibility. Only fixed text and the API stage are
// reported; node addresses and core output stay out of the message.
func DelayError(err error) error {
	var core *coreError
	if !errors.As(err, &core) {
		return fmt.Errorf("测速失败：%w", err)
	}
	switch {
	case core.status == http.StatusNotFound:
		return &DelayFailure{"unloaded", errors.New("节点未载入核心；请先应用节点以载入当前列表")}
	case core.status == http.StatusGatewayTimeout || core.status == http.StatusRequestTimeout:
		return &DelayFailure{"timeout", errors.New("测速超时：节点已载入核心，但 5 秒内没有收到测速地址的响应；请检查节点或上游代理")}
	case core.status == http.StatusServiceUnavailable:
		return &DelayFailure{"upstream", errors.New("测速失败：节点已载入核心，但连接节点或上游代理时出错；请检查节点或上游代理")}
	case core.status != 0:
		return fmt.Errorf("测速失败：代理核心返回 HTTP %d", core.status)
	case strings.HasPrefix(core.stage, "api.transport"):
		return fmt.Errorf("代理核心未运行或无法连接；请先应用节点。%w", err)
	default:
		return fmt.Errorf("测速失败：%w", err)
	}
}

// DelayTimedOut reports whether a raw /proxies/{id}/delay error is the core's
// timeout reply, which another target may still answer.
func DelayTimedOut(err error) bool {
	var core *coreError
	return errors.As(err, &core) && (core.status == http.StatusGatewayTimeout || core.status == http.StatusRequestTimeout)
}

func Running(ctx context.Context, profile string, s Store) bool {
	return RunningStage(ctx, profile, s) == ""
}

// RunningStage reports a fixed diagnostic stage code when the managed proxy
// core is not ready for the selected route. It never includes node addresses,
// credentials, headers, or host paths.
func RunningStage(ctx context.Context, profile string, s Store) string {
	return runningStageError(checkRunning(ctx, profile, s))
}

func runningStageError(err error) string {
	if err == nil {
		return ""
	}
	var core *coreError
	if errors.As(err, &core) && core.stage != "" {
		if errors.Is(err, context.DeadlineExceeded) {
			return core.stage + ".timeout"
		}
		return core.stage
	}
	if errors.Is(err, ErrLocalProxyNode) {
		return "route.local_node"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	return "route"
}

func checkRunning(ctx context.Context, profile string, s Store) error {
	if _, err := s.Route(); err != nil {
		return err
	}
	bound, err := BoundInterface(filepath.Join(Dir(profile), "config.yaml"))
	if err != nil || bound == "" {
		return &coreError{stage: "readiness.bound-interface", err: err}
	}
	return checkRunningSocket(ctx, Socket(profile), bound, s)
}

func checkRunningSocket(ctx context.Context, socketPath, bound string, s Store) error {
	var cfg struct {
		Port         int    `json:"mixed-port"`
		Interface    string `json:"interface-name"`
		UnifiedDelay bool   `json:"unified-delay"`
	}
	var group struct {
		Now string `json:"now"`
	}
	if err := apiOnSocket(ctx, socketPath, "GET", "/configs", nil, &cfg); err != nil {
		return &coreError{stage: "readiness.configs", err: err}
	}
	if cfg.Port != s.Port {
		return &coreError{stage: "readiness.port"}
	}
	if cfg.Interface != bound {
		return &coreError{stage: "readiness.interface"}
	}
	if !cfg.UnifiedDelay {
		return &coreError{stage: "readiness.unified-delay"}
	}
	if err := apiOnSocket(ctx, socketPath, "GET", "/proxies/"+Group, nil, &group); err != nil {
		return &coreError{stage: "readiness.group", err: err}
	}
	if group.Now != s.Selected {
		return &coreError{stage: "readiness.selection"}
	}
	if s.HasRelayGroups() {
		hops, err := s.ResolveRoute()
		if err != nil {
			return err
		}
		for _, hop := range hops {
			if hop.Relay == nil {
				continue
			}
			var relayGroup struct {
				Type string   `json:"type"`
				All  []string `json:"all"`
			}
			if err := apiOnSocket(ctx, socketPath, "GET", "/proxies/"+hop.GroupName, nil, &relayGroup); err != nil {
				return &coreError{stage: "readiness.relay-group", err: err}
			}
			if !relayGroupMatches(relayGroup.Type, relayGroup.All, hop) {
				return &coreError{stage: "readiness.relay-group"}
			}
		}
	}
	return nil
}
func label(profile string) string {
	h := sha256.Sum256([]byte(profile))
	return fmt.Sprintf("local.claude-cage.managed-proxy.%x", h[:8])
}

// coreReadyTimeout matches Linux and Windows; a freshly signed core can take
// several seconds on its first launch.
const coreReadyTimeout = 15 * time.Second

// errCoreExitedDuringStart is returned when the proxy process leaves before
// it is ready. The startup wait must observe that exit instead of sitting
// out the full readiness timeout (#1612).
var errCoreExitedDuringStart = errors.New("代理核心启动失败，请查看私有代理日志")

// waitForCoreReady polls check until the core is ready, the process exits,
// the timeout elapses, or ctx is canceled. A closed exited channel fails the
// wait immediately, including before the first poll.
func waitForCoreReady(ctx context.Context, exited <-chan struct{}, timeout time.Duration, check func() error) error {
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	var last error
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-exited:
			return errCoreExitedDuringStart
		case <-timer.C:
			// A plain "not ready" poll is not a reason of its own. Windows
			// passes the last readiness error so the timeout keeps it.
			if last == nil || errors.Is(last, errCoreNotReady) {
				return errors.New("代理核心启动超时，请查看私有代理日志")
			}
			return errors.Join(errors.New("代理核心启动超时，请查看私有代理日志"), last)
		case <-ticker.C:
			last = check()
			if last == nil {
				// An exit or cancellation during the readiness request wins.
				select {
				case <-exited:
					return errCoreExitedDuringStart
				default:
					return ctx.Err()
				}
			}
		}
	}
}

// errCoreNotReady is the poll result while the core has not opened its API.
// It is not shown to the user.
var errCoreNotReady = errors.New("core not ready")

// proxyPortReleaseTimeout bounds how long a stop waits for this core's own
// process to drop the listener. bootout can return while that process is
// still exiting. A port held by anything else is left for the start preflight.
const proxyPortReleaseTimeout = 2 * time.Second

func configuredMixedPort(profile string) int {
	b, err := os.ReadFile(filepath.Join(Dir(profile), "config.yaml"))
	if err != nil || len(b) == 0 || len(b) > maxStoreSize {
		return 0
	}
	var cfg struct {
		Port int `yaml:"mixed-port"`
	}
	if yaml.Unmarshal(b, &cfg) != nil {
		return 0
	}
	return cfg.Port
}

func portIsFree(port int) bool {
	ln, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return false
	}
	_ = ln.Close()
	return true
}

// waitWhileOwnProcessHoldsPort polls only while ownProcess reports that this
// core is still alive. Once that process is gone, or the wait expires, the
// caller returns success so a later listen can tell a foreign listener from
// a core that has not exited yet.
func waitWhileOwnProcessHoldsPort(port int, timeout time.Duration, ownProcess func() bool) {
	if port <= 0 || port > 65535 {
		return
	}
	deadline := time.Now().Add(timeout)
	for ownProcess() && time.Now().Before(deadline) {
		if portIsFree(port) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// launchdJobPID reads the pid line from `launchctl print`. PID 0 and 1 are
// ignored so a missing or implausible value never becomes a wait target.
func launchdJobPID(output string) int {
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 || fields[0] != "pid" || fields[1] != "=" {
			continue
		}
		pid, err := strconv.Atoi(fields[2])
		if err == nil && pid > 1 {
			return pid
		}
	}
	return 0
}

// Only launchd uses this probe. The PID is never used to terminate a process.
func launchdProcessAlive(pid int) bool {
	if pid <= 1 {
		return false
	}
	process, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	defer process.Release()
	return process.Signal(syscall.Signal(0)) == nil
}

// stopDarwinService boots the job out, then waits only while that job's
// process is still alive. A port held by another program does not fail Stop;
// Start's listen reports it as a real conflict.
func stopDarwinService(profile string, bootout func() error, ownProcess func() bool) error {
	if bootout() != nil {
		return errors.New("未能停止 Cage 专属代理进程")
	}
	waitWhileOwnProcessHoldsPort(configuredMixedPort(profile), proxyPortReleaseTimeout, ownProcess)
	return nil
}

// launchdStartArgs registers the per-profile job and then starts that job.
func launchdStartArgs(uid int, label, plist string) (bootstrap, kickstart []string) {
	domain := "gui/" + strconv.Itoa(uid)
	return []string{"bootstrap", domain, plist}, []string{"kickstart", domain + "/" + label}
}

// TN3179: tell macOS which app owns this per-user launch agent. A
// standalone CLI has no enclosing bundle. Read the actual identifier so
// the Intel test build is associated with its own app.
func launchdBundleID(executable string) string {
	resources := filepath.Dir(executable)
	contents := filepath.Dir(resources)
	if filepath.Base(resources) != "Resources" || filepath.Base(contents) != "Contents" ||
		!strings.EqualFold(filepath.Ext(filepath.Dir(contents)), ".app") {
		return ""
	}
	path := filepath.Join(contents, "Info.plist")
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
		return ""
	}
	out, err := exec.Command("/usr/bin/plutil", "-extract", "CFBundleIdentifier", "raw", "-expect", "string", path).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func launchdServicePlist(profile, executable, configPath string) string {
	escape := func(s string) string { var b bytes.Buffer; _ = xml.EscapeText(&b, []byte(s)); return b.String() }
	association := ""
	if id := launchdBundleID(executable); id != "" {
		association = `<key>AssociatedBundleIdentifiers</key><array><string>` + escape(id) + `</string></array>`
	}
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?><!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd"><plist version="1.0"><dict><key>Label</key><string>%s</string><key>ProgramArguments</key><array><string>%s</string><string>log-relay</string><string>proxy</string></array><key>EnvironmentVariables</key><dict><key>HOME</key><string>%s</string><key>PATH</key><string>/usr/bin:/bin</string><key>CLAUDE_CAGE_CONFIG</key><string>%s</string></dict>%s<key>RunAtLoad</key><true/></dict></plist>`, escape(label(profile)), escape(executable), escape(Dir(profile)), escape(configPath), association)
}

func servicePath(profile string) string { return filepath.Join(Dir(profile), "managed-service.plist") }
func Stop(profile string) error {
	if runtime.GOOS == "windows" {
		return stopWindowsCore(profile)
	}
	if runtime.GOOS == "linux" {
		return stopLinuxCore(profile)
	}
	if _, err := os.Stat(servicePath(profile)); os.IsNotExist(err) {
		return nil
	}
	if runtime.GOOS != "darwin" {
		return errors.New("内置代理当前支持 macOS")
	}
	domain := "gui/" + strconv.Itoa(os.Getuid())
	service := domain + "/" + label(profile)
	printed, err := exec.Command("launchctl", "print", service).CombinedOutput()
	if err != nil {
		return nil
	}
	pid := launchdJobPID(string(printed))
	return stopDarwinService(profile, func() error {
		return exec.Command("launchctl", "bootout", domain, servicePath(profile)).Run()
	}, func() bool { return launchdProcessAlive(pid) })
}
func Start(ctx context.Context, profile string, s Store) error {
	if _, err := s.Route(); err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		return startWindowsCore(ctx, profile, s)
	}
	if runtime.GOOS == "linux" {
		return startLinuxCore(ctx, profile, s)
	}
	if runtime.GOOS != "darwin" {
		return errors.New("内置代理当前支持 macOS")
	}
	name, err := EgressInterface(ctx, profile)
	if err != nil {
		return err
	}
	path := filepath.Join(Dir(profile), "config.yaml")
	if BindingMatches(path, name) && Running(ctx, profile, s) {
		return nil
	}
	if err := Validate(ctx, profile, s); err != nil {
		return err
	}
	if err := Stop(profile); err != nil {
		return err
	}
	// Never attach to or kill an unknown listener, even if it uses our port.
	l, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", s.Port))
	if err != nil {
		return errors.New("Cage 代理端口已被占用，请更换独立端口")
	}
	l.Close()
	_, err = CorePath()
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(Socket(profile)), 0700); err != nil {
		return err
	}
	if err = os.Chmod(filepath.Dir(Socket(profile)), 0700); err != nil {
		return err
	}
	b, err := s.Runtime(profile)
	if err != nil {
		return err
	}
	b, err = BindInterface(b, name)
	if err != nil {
		return err
	}
	if err = Write(path, b); err != nil {
		return err
	}
	_ = os.Remove(Socket(profile))
	executable, err := host.Executable()
	if err != nil {
		return err
	}
	configPath := os.Getenv("CLAUDE_CAGE_CONFIG")
	if configPath == "" {
		configPath = filepath.Join(profile, "config.json")
	}
	plist := launchdServicePlist(profile, executable, configPath)

	if err = Write(servicePath(profile), []byte(plist)); err != nil {
		return err
	}
	bootstrap, kickstart := launchdStartArgs(os.Getuid(), label(profile), servicePath(profile))
	if exec.CommandContext(ctx, "launchctl", bootstrap...).Run() != nil {
		return errors.New("无法启动 Cage 自带代理核心")
	}
	// RunAtLoad is only a request: a GUI domain in on-demand-only mode keeps
	// the job pending. Start it explicitly; without -k a running job is kept.
	// The readiness wait below still decides whether the core is usable.
	if err := exec.CommandContext(ctx, "launchctl", kickstart...).Run(); err != nil {
		diagnostics.Log("warn", "proxy", "launchd kickstart failed; waiting for RunAtLoad")
	}
	// launchd owns the process, so there is no exit channel to watch. A nil
	// channel is never selected; readiness and cancellation still share the
	// same wait as Linux and Windows.
	if err := waitForCoreReady(ctx, nil, coreReadyTimeout, func() error {
		if Running(ctx, profile, s) {
			return nil
		}
		return errCoreNotReady
	}); err != nil {
		_ = Stop(profile)
		return err
	}
	if err = os.Chmod(Socket(profile), 0600); err != nil {
		_ = Stop(profile)
		return err
	}
	return nil
}
