package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"al.essio.dev/pkg/shellescape"

	"github.com/sylvinus/agent-vm/internal/cage"
	"github.com/sylvinus/agent-vm/internal/containerenv"
	"github.com/sylvinus/agent-vm/internal/diagnostics"
	"github.com/sylvinus/agent-vm/internal/exitpolicy"
	"github.com/sylvinus/agent-vm/internal/guestos"
	"github.com/sylvinus/agent-vm/internal/host"
	"github.com/sylvinus/agent-vm/internal/hostimage"
	"github.com/sylvinus/agent-vm/internal/managedproxy"
	"github.com/sylvinus/agent-vm/internal/usererror"
	"github.com/sylvinus/agent-vm/internal/vm"
	"github.com/sylvinus/agent-vm/internal/vmname"
)

var loadConfig = cage.Load

// previousDNSFile keeps the DNS options of previous-profile.json, whose
// configuration JSON does not carry them.
const previousDNSFile = "previous-dns.json"

var defaultConfig = cage.DefaultConfig

type guestCredentials struct {
	Token        string  `json:"token"`
	VNCPassword  string  `json:"-"`
	DisplayScale float64 `json:"display_scale"`
	DynamicScale bool    `json:"dynamic_scale"`
}

func (s *Server) workspaceLocked() string {
	if s.clientWorkspace != "" {
		return s.clientWorkspace
	}
	return s.preferences.Workspace
}
func (s *Server) workspace() string      { s.mu.Lock(); defer s.mu.Unlock(); return s.workspaceLocked() }
func (s *Server) environmentDir() string { return environmentWorkspace(s.profile) }
func (s *Server) sshTarget() string {
	if containerenv.Configured(s.profile) {
		return "cage-container"
	}
	return "lima-" + cage.InstanceName(s.profile, s.environmentDir())
}

func (s *Server) environmentPrepared() bool {
	if containerenv.Configured(s.profile) {
		environment, err := containerenv.Load(s.profile)
		if err != nil {
			return false
		}
		ctx, cancel := context.WithTimeout(s.lifetimeContext(), 3*time.Second)
		defer cancel()
		state, err := environment.State(ctx)
		return err == nil && state.Exists
	}
	return s.limaEnvironmentPrepared()
}

func (s *Server) limaEnvironmentPrepared() bool {
	// An intact existing VM instance carries its own config and disk and can
	// start even if the base template or version marker is missing.
	if dir := s.instanceDir(); dir != "" && limaInstanceReady(dir) {
		return true
	}
	if _, err := os.Stat(filepath.Join(s.profile, "state", ".agent-vm-base-version")); err != nil {
		return false
	}
	return limaInstanceReady(filepath.Join(s.profile, "state", "lima", vmname.Template))
}

func limaInstanceReady(dir string) bool {
	yamlInfo, err := os.Stat(filepath.Join(dir, "lima.yaml"))
	if err != nil || !yamlInfo.Mode().IsRegular() {
		return false
	}
	for _, disk := range []string{"disk", "diffdisk", "basedisk"} {
		if info, err := os.Stat(filepath.Join(dir, disk)); err == nil && info.Mode().IsRegular() {
			return true
		}
	}
	return false
}
func (s *Server) sshCommand(ctx context.Context, args ...string) *exec.Cmd {
	return s.sshCommandOptions(ctx, false, args...)
}
func (s *Server) sshCommandWithForwarding(ctx context.Context, args ...string) *exec.Cmd {
	return s.sshCommandOptions(ctx, true, args...)
}
func (s *Server) sshCommandOptions(ctx context.Context, maintenance bool, args ...string) *exec.Cmd {
	cfg := filepath.Join(s.instanceDir(), "ssh.config")
	base := []string{"-q", "-e", "none", "-F", cfg, "-o", "BatchMode=yes", "-o", "IdentitiesOnly=yes", "-o", "PermitLocalCommand=no", "-o", "PasswordAuthentication=no", "-o", "KbdInteractiveAuthentication=no", "-o", "ProxyCommand=none", "-o", "ProxyJump=none", "-o", "ConnectTimeout=3", "-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=2", "-o", "ForwardAgent=no", "-o", "IdentityAgent=none", "-o", "ForwardX11=no", "-o", "ClearAllForwardings=yes", "-o", "ControlPath=none"}
	if maintenance {
		for index, value := range base {
			if value == "ClearAllForwardings=yes" {
				base[index] = "ClearAllForwardings=no"
			}
		}
	}
	base = append(base, args...)
	cmd := exec.CommandContext(ctx, sshExecutable(), base...)
	cmd.Env = sshEnvironment()
	host.HideCommandWindow(cmd)
	return cmd
}
func (s *Server) guest(ctx context.Context, script string) ([]byte, error) {
	return s.guestControl(ctx, script, "")
}

func (s *Server) guestControl(ctx context.Context, script, diagnosticSource string) ([]byte, error) {
	data, _, err := s.guestControlOutput(ctx, script, diagnosticSource, diagnosticSource != "")
	return data, err
}

func (s *Server) guestControlWithStderr(ctx context.Context, script string) ([]byte, string, error) {
	return s.guestControlOutput(ctx, script, "", true)
}

func (s *Server) guestControlOutput(ctx context.Context, script, diagnosticSource string, captureStderr bool) ([]byte, string, error) {
	// SSH enters the user's default shell. Run control scripts in Bash so
	// zsh initialization cannot change their redirection or error behavior.
	command := "exec /bin/bash --noprofile --norc -c " + shellescape.Quote(script)
	cmd := s.sshCommand(ctx, "-T", s.sshTarget(), "--", command)
	var stderr fileControlStderr
	if captureStderr {
		cmd.Stderr = &stderr
		if diagnosticSource != "" {
			defer func() {
				if len(stderr.data) > 0 {
					_ = diagnostics.New(s.profile).Record("warn", diagnosticSource, "guest control stderr: "+string(stderr.data))
				}
			}()
		}
	}
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, "", err
	}
	if err = cmd.Start(); err != nil {
		return nil, "", err
	}
	data, readErr := io.ReadAll(io.LimitReader(pipe, (64<<10)+1))
	if readErr != nil || len(data) > 64<<10 {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, string(stderr.data), errors.New("guest control response exceeded its limit")
	}
	if err = cmd.Wait(); err != nil {
		return nil, string(stderr.data), err
	}
	return data, string(stderr.data), nil
}
func (s *Server) attach() error {
	if err := s.requireStorageReady(); err != nil {
		return err
	}
	if err := s.requireCurrentLinuxTransferMount(); err != nil {
		return err
	}
	ctx, cancel := s.controlContext()
	defer cancel()
	if containerenv.Configured(s.profile) {
		environment, err := containerenv.Load(s.profile)
		if err != nil {
			return err
		}
		state, err := environment.State(ctx)
		if err != nil {
			return err
		}
		if !state.Running {
			return errors.New("环境尚未启动")
		}
		if !state.Ready {
			s.mu.Lock()
			s.ready = false
			s.mu.Unlock()
			if !state.MountsReady {
				failure := &projectShareError{Recovery: "environment-restart", Message: "容器文件共享需要重新连接，请保存工作后完整停止并重新启动环境；文件和登录状态会保留。"}
				_ = s.closeProxyGate(failure.Message)
				return failure
			}
			if !state.ResourcesVerified {
				return errors.New("容器资源限制尚未通过核验，请检查服务器资源配置")
			}
			return errors.New("容器网络与文件连接尚未就绪，请重试启动")
		}
	} else if !s.vmRunning() {
		return errors.New("环境尚未启动")
	}
	s.mu.Lock()
	reuseLogin := s.preferences.ReuseClaudeLogin
	s.mu.Unlock()
	b, err := s.guest(ctx, linuxLoginPreferences(reuseLogin)+"\n"+guestConnectionSnapshot)
	if err != nil {
		return errors.New("环境尚未准备好")
	}
	credentials, manifest, err := parseGuestConnection(b)
	s.mu.Lock()
	s.guestManifest = manifest
	message := ""
	if err != nil {
		s.ready = false
		message = err.Error()
	}
	s.setGuestUpdateLocked(guestComponentsUnavailable(err), message)
	s.mu.Unlock()
	if err != nil {
		if errors.Is(err, errGuestRecoveryRequired) {
			_ = s.closeProxyGate("环境组件清单缺失或上次更新中断，外网保持关闭")
		} else if errors.Is(err, errGuestUpdateRequired) {
			_ = s.closeProxyGate("环境组件需要更新，外网保持关闭")
		}
		return err
	}
	if _, err = s.guestAPI(ctx, credentials.Token, "GET", "/health", nil); err != nil {
		return err
	}
	s.mu.Lock()
	home := browserHomeURL(s.preferences)
	s.mu.Unlock()
	if err = s.setBrowserHome(ctx, credentials.Token, home); err != nil {
		return err
	}
	if containerenv.Configured(s.profile) {
		if err := s.recoverClientMounts(ctx); err != nil {
			return err
		}
	}
	s.mu.Lock()
	s.credentials = credentials
	s.ready = true
	s.mu.Unlock()
	if v := resolvedGuestTheme(s.profile); v != "" {
		s.applyGuestThemeAsync(v)
	}
	s.restoreProjectShares()
	s.ensureHostTools()
	s.ensureAccountProxy()
	s.desktopViews.background(s.changeDesktopVisibility)
	s.browserViews.background(s.changeBrowserVisibility)
	return nil
}
func (s *Server) monitor(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	skipped := 0
	for ctx.Err() == nil {
		timing := s.startMonitorTiming()
		if s.op.TryLock() {
			skipped = 0
			if !s.busy() {
				s.mu.Lock()
				ready := s.ready
				token := s.credentials.Token
				s.mu.Unlock()
				if !ready {
					_ = s.attach()
				} else {
					ctx, cancel := s.controlContext()
					_, err := s.guestAPI(ctx, token, "GET", "/health", nil)
					cancel()
					if err != nil {
						s.mu.Lock()
						s.ready = false
						s.mu.Unlock()
					} else {
						s.ensureHostTools()
						s.ensureAccountProxy()
					}
				}
				timing.stage("environment_health")
			} else {
				timing.result = "job_running"
			}
			s.op.Unlock()
		} else {
			skipped++
			timing.result = "operation_lock_busy"
		}
		timing.stages = append(timing.stages, fmt.Sprintf("consecutive_lock_skips=%d", skipped))
		s.recordMonitorTiming("environment", timing)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Server) runCage(args ...string) error {
	boot := len(args) > 0 && args[0] == "vm-start"
	if boot {
		if err := s.requireCurrentLinuxTransferMount(); err != nil {
			return err
		}
	}
	ctx := s.operationContext()
	// Setup and startup can both install dependencies. Downloads own their
	// inactivity timeouts; the operation context still permits an explicit stop.
	if !boot && (len(args) != 1 || args[0] != "setup") {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 30*time.Minute)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, s.exe, args...)
	host.HideCommandWindow(cmd)
	cmd.Dir = s.environmentDir()
	if cmd.Dir == "" {
		cmd.Dir = s.profile
	} else if len(args) > 0 && args[0] == "stop" {
		if info, err := os.Stat(cmd.Dir); err != nil || !info.IsDir() {
			cmd.Dir = s.profile
		}
	}
	cmd.Env = append(vm.ChildEnv(), cage.ConfigEnv+"="+s.configPath)
	execution := s.jobs.execution()
	if len(args) == 1 && args[0] == "setup" {
		cmd.Env = append(cmd.Env, "CAGE_SETUP_PROGRESS=1")
	}
	s.mu.Lock()
	mirror := s.preferences.DebianMirror
	tls12Compat := s.preferences.InstallTLS12Compat
	s.mu.Unlock()
	if mirror != "" {
		cmd.Env = append(cmd.Env, cage.DebianMirrorEnv+"="+mirror)
	}
	if tls12Compat {
		cmd.Env = append(cmd.Env, cage.InstallTLS12Env+"=1")
	}
	if boot {
		if v := resolvedGuestTheme(s.profile); v != "" {
			cmd.Env = append(cmd.Env, cage.GuestThemeEnv+"="+v)
		}
	}
	cmd.Env = append(cmd.Env, cage.JobEnv+"="+execution.id)
	cmd.Stdout, cmd.Stderr = execution, execution
	if err := cmd.Run(); err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return context.Canceled
		}
		action := map[string]string{"setup": "准备 Linux 环境", "vm-start": "启动环境", "down": "停止环境", "stop": "停止环境"}[args[0]]
		if action == "" {
			action = "执行环境操作"
		}
		if p := s.jobs.snapshot().SetupProgress; p != nil && p.Label != "" {
			action = strings.TrimPrefix(p.Label, "正在")
		}
		// CLI failures can include the original QEMU stderr before a generic
		// "Failed to start base VM" footer. Surface that reason in job.error.
		output := s.jobs.snapshot().Log
		if strings.Contains(output, cage.WindowsStartupMemoryLow) {
			return usererror.New(action, cage.WindowsStartupMemoryLow, "请关闭占用内存的应用，释放内存后重试。", err)
		}
		if strings.Contains(output, cage.QEMUGuestMemoryFailure) {
			return usererror.New(action, "虚拟机内存分配失败", "请关闭占用内存的应用，或在“计算资源”中调低内存上限后重试。", err)
		}
		for _, line := range strings.Split(output, "\n") {
			if _, reason, ok := strings.Cut(line, "Error: QEMU 启动失败："); ok {
				return fmt.Errorf("%s失败：虚拟机未能启动。QEMU 启动失败：%s。请查看操作详情；仍无法启动时，在设置中导出诊断包。", action, reason)
			}
		}
		if packageErr := packageInstallFailure(action, errors.Join(ctx.Err(), err), output); packageErr != nil {
			return packageErr
		}
		diagnostics.Log("error", "environment-operation", fmt.Sprintf("operation=%s error=%v context=%v", args[0], err, ctx.Err()))
		return executionFailure(action, errors.Join(ctx.Err(), err), output)
	}
	return nil
}
func setupProxyPreflightFailure(cause error) error {
	reason := "启动前的代理出口检查未通过"
	if errors.Is(cause, cage.ErrProxyConnectFailed) {
		// The SOCKS core can acknowledge CONNECT before dialing the upstream.
		// A failed exit probe alone cannot identify which hop failed.
		reason = "代理出口预检未通过，首跳状态未确定，请检查宿主机经物理网卡到首跳节点端口的连接"
	}
	detail := usererror.Display("验证代理出口", cause, "请重新检测；仍失败时导出诊断包。")
	return usererror.New("启动环境", reason, detail.Error(), cause)
}

func (s *Server) startEnvironment(syncTimezone bool) error {
	return s.startEnvironmentDisk(syncTimezone, false)
}

func (s *Server) startEnvironmentDisk(syncTimezone, rebuild bool) error {
	s.desktopViews.reset()
	s.browserViews.reset()
	s.controlSession.close()
	s.desktopStatus.invalidate()
	defer s.desktopStatus.invalidate()
	if err := s.requireStorageReady(); err != nil {
		return err
	}
	if err := s.requireCurrentLinuxTransferMount(); err != nil {
		return err
	}
	pending, err := guestos.LoadInstallation(s.profile)
	if err != nil || (pending != nil && !hostimage.IsLinux(pending.System)) {
		return errors.New("请从首次安装入口继续原生客户机安装")
	}
	linuxSystem, err := s.installedLinuxSystem()
	if err != nil {
		return err
	}
	if pending != nil {
		prepared, err := hostimage.Load(filepath.Join(s.profile, "state", "guest-media"))
		if err != nil || pending.Media == "" || prepared != pending.Source {
			return errors.New("请从首次安装入口完成本机系统材料准备")
		}
	}
	if _, err := validateWorkspace(s.environmentDir(), s.profile); err != nil {
		return err
	}
	if containerenv.Configured(s.profile) {
		environment, err := containerenv.Load(s.profile)
		if err != nil {
			return err
		}
		state, err := environment.State(s.operationContext())
		if err != nil {
			return err
		}
		if state.Running && !state.MountsReady {
			s.mu.Lock()
			s.ready = false
			s.mu.Unlock()
			failure := &projectShareError{Recovery: "environment-restart", Message: "容器文件共享需要重新连接，请保存工作后完整停止并重新启动环境；文件和登录状态会保留。"}
			_ = s.closeProxyGate(failure.Message)
			return failure
		}
	} else {
		// A container's share is sshfs over a quoted path, a VM's is Lima's.
		if err := mountableEnvironmentDir(s.environmentDir()); err != nil {
			return err
		}
		if err := cage.ValidateProfileLimaSocketPaths(s.profile); err != nil {
			return err
		}
	}
	cfg, err := loadConfig(s.configPath)
	if err != nil {
		return err
	}
	if err = cfg.RequireManagedProxy(s.profile); err != nil {
		_ = s.closeProxyGate(err.Error())
		return err
	}
	{
		p, e := managedproxy.Load(s.profile)
		if e != nil {
			return e
		}
		if p.Selected == "" || p.Endpoint() != cfg.ProxyURL || p.Revision != cfg.ProxyRevision {
			return errors.New("内置代理配置未应用，请重新选择节点")
		}
		name, e := physicalProxyInterface(s.operationContext())
		if e != nil {
			_ = s.closeProxyGate(e.Error())
			return e
		}
		configPath := filepath.Join(managedproxy.Dir(s.profile), "config.yaml")
		// DNS settings saved since the core started reach it here: the save
		// already restarts the environment, so reloading the core now adds no
		// further outage and its resolvers match guest DNS and the check.
		if !managedproxy.BindingMatches(configPath, name) || proxyDNSOutdated(p, cfg) || !managedproxy.Running(s.operationContext(), s.profile, p) {
			// Every core start changes the report generation, including recovery.
			if e = s.activateProxy(p, cfg); e != nil {
				return e
			}
			cfg, e = loadConfig(s.configPath)
			if e != nil {
				return e
			}
		}
	}

	if !rebuild {
		attachErr := s.attach()
		if guestComponentsUnavailable(attachErr) {
			return s.synchronizeEnvironment()
		}
		if attachErr == nil {
			client, gateErr := s.gateClient()
			if gateErr == nil {
				state, e := client.Status(context.Background())
				if e == nil {
					if state.Mode == cage.GateOpen && state.Report != nil && state.Report.Authorizes(state.RunID, cfg.Fingerprint(), time.Now()) == nil {
						s.publishGate(state)
						return nil
					}
					return s.checkNetworkIfWanted()
				}
			}
			s.setMessage("正在重启环境以加载 VM 外网络门槛…")
			if err := s.stopEnvironment(); err != nil {
				return err
			}
		}
	}
	s.mu.Lock()
	preferences := s.preferences
	auto := preferences.AutoTimezone || preferences.AutoLanguage
	s.mu.Unlock()
	s.setMessage("正在验证代理出口…")
	loc, probeErr := probeEnvironmentLocation(s.operationContext(), cfg, preferences)
	if s.operationContext().Err() != nil {
		return s.operationContext().Err()
	}
	if err := s.finishLocationProbe(cfg, loc, probeErr); err != nil {
		return err
	}
	if probeErr != nil && !s.environmentPrepared() {
		return setupProxyPreflightFailure(probeErr)
	}
	if cfg.ExitPolicy.NeedsBinding() && loc.IP != "" && !s.vmRunning() {
		bound := cfg.ExitPolicy.BindMissing(loc.exitLocation())
		if bound != cfg.ExitPolicy {
			cfg.ExitPolicy = bound
			if err = s.saveExitPolicyConfig(cfg); err != nil {
				return err
			}
		}
	}
	if auto && syncTimezone && !s.vmRunning() && probeErr == nil {
		observed := loc.exitLocation()
		within, _ := cfg.ExitPolicy.Evaluate(loc.IP, &observed)
		updated := cfg
		if within == cage.CheckPassed {
			updated = autoRegionSettings(cfg, preferences, loc)
		}
		if updated != cfg {
			// Changing a live hostagent's profile is forbidden. Stop before replacing it.
			s.setMessage("正在应用出口所在地的时区与语言建议…")
			if err = s.stopEnvironment(); err != nil {
				return err
			}
			cfg = updated
			if err = writePrivate(s.configPath, cfg); err != nil {
				return err
			}
		}
	} else if probeErr != nil {
		s.setMessage("代理出口无法通过检查，正在启动离线环境…")
	}
	if !containerenv.Configured(s.profile) && !s.limaEnvironmentPrepared() {
		s.setMessage("首次准备 Linux 环境与开发工具，可能需要数分钟…")
		job := s.jobs.execution()
		job.setSetupProgress(&SetupProgress{Phase: "image", System: linuxSystem, Label: "正在准备 " + guestProgressName(linuxSystem) + " 镜像"})
		if err = s.runCage("setup"); err != nil {
			return err
		}
		job.setSetupProgress(&SetupProgress{Phase: "services", Label: "正在启动本机环境"})
		defer job.setSetupProgress(nil)
	}
	s.setMessage("正在启动本机环境与共享文件…")
	boot := []string{"vm-start"}
	if rebuild {
		boot = append(boot, "--reset")
	}
	if err = s.runCage(boot...); err != nil {
		return err
	}
	for i := 0; i < 8; i++ {
		if s.operationContext().Err() != nil {
			return s.operationContext().Err()
		}
		if err = s.attach(); err == nil {
			return s.checkNetworkIfWanted()
		}
		time.Sleep(time.Second)
	}
	return errors.New("环境已启动，但浏览器连接尚未就绪。请重试连接或查看操作详情。")
}
func (s *Server) stopEnvironment() (returned error) {
	s.desktopStatus.invalidate()
	defer s.desktopStatus.invalidate()
	explicitStop := s.jobs.snapshot().Kind == "stop"
	defer func() {
		if explicitStop && returned == nil {
			returned = managedproxy.Stop(s.profile)
		}
	}()
	s.setMessage("正在停止 Cage 环境…")
	if (explicitStop || s.jobs.snapshot().Kind == "storage") && cage.InstanceJobID(filepath.Join(s.profile, "state"), "base-building") != "" {
		if err := s.runCage("stop", "--keep-proxy", "base-building"); err != nil {
			return err
		}
	}
	if client, err := s.gateClient(); err == nil {
		if state, e := client.Close(context.Background(), "环境正在停止"); e == nil {
			s.publishGate(state)
		}
	}
	s.mu.Lock()
	s.ready = false
	s.credentials = guestCredentials{}
	s.guestManifest = nil
	s.setGuestUpdateLocked(false, "")
	s.safety.Error = ""
	for use := range s.hostCLIUses {
		if use.cancel != nil {
			use.cancel()
		}
	}
	s.mu.Unlock()
	s.terminals.closeAll()
	s.mobileCLI.stopAll()
	s.desktopAppOps.cancelAll()
	s.closeProjectShares()
	s.closeHostTools()
	s.closeAccountProxy()
	s.notifications.stopWatcher()
	if _, err := os.Stat(filepath.Join(s.instanceDir(), "lima.yaml")); !containerenv.Configured(s.profile) && os.IsNotExist(err) {
		return nil
	}
	// Internal restarts keep the already validated core alive. Explicit stop
	// releases it above only after the environment has stopped successfully.
	if err := s.runCage("stop", "--keep-proxy"); err != nil {
		return err
	}
	return nil
}

// proxyDNSOutdated reports whether the core was configured with other DNS
// endpoints than the saved settings (the environment's DoH list and the node
// resolvers).
func proxyDNSOutdated(p managedproxy.Store, cfg cage.Config) bool {
	return !slices.Equal(p.CoreDNS(), cfg.DNSEndpoints()) || !slices.Equal(p.NodeResolvers(), cfg.BootstrapEndpoints())
}

var (
	startPreflightProxy = managedproxy.StartPreflight
	proxyCoreRunning    = managedproxy.Running
)

func needsBootstrapPreflight(old, candidate cage.Config, p managedproxy.Store) bool {
	return !slices.Equal(old.BootstrapEndpoints(), candidate.BootstrapEndpoints()) ||
		(p.Selected != "" && !slices.Equal(p.NodeResolvers(), candidate.BootstrapEndpoints()))
}

// probeCandidateLocation probes exit IP and location for candidate settings.
// When the effective node bootstrap DNS differs from the saved config or the
// active core's resolvers, it validates through an isolated temporary core so
// replacing a failing bootstrap resolver can recover without touching the
// active proxy or guest gate (#748).
func (s *Server) probeCandidateLocation(ctx context.Context, old, candidate cage.Config, prefs Preferences) (Location, bool, error) {
	p, err := managedproxy.Load(s.profile)
	if err != nil {
		return Location{}, false, err
	}
	probeCfg := candidate
	usedPreflight := false
	if needsBootstrapPreflight(old, candidate, p) {
		p.GuestDNS = candidate.DNSEndpoints()
		p.BootstrapDNS = candidate.BootstrapEndpoints()
		preflight, err := startPreflightProxy(ctx, s.profile, p)
		if err != nil {
			return Location{}, true, err
		}
		defer preflight.Close()
		probeCfg.ProxyURL = preflight.Endpoint
		usedPreflight = true
	}
	loc, err := probeEnvironmentLocation(ctx, probeCfg, prefs)
	return loc, usedPreflight, err
}

type jobRecoveryError struct {
	Recovery string
	Err      error
}

func (e *jobRecoveryError) Error() string { return e.Err.Error() }
func (e *jobRecoveryError) Unwrap() error { return e.Err }

func (s *Server) apply(v savedProfile, validate bool) error {
	return s.applyWithOptions(v, validate, false)
}

func (s *Server) applyWithOptions(v savedProfile, validate, saveStaticDraft bool) error {
	old, err := loadConfig(s.configPath)
	if err != nil {
		return err
	}
	// Network endpoints are generated by the node manager, including restore.
	v.Config.ProxyURL, v.Config.ProxyRevision = old.ProxyURL, old.ProxyRevision
	// The guest identity lives outside settings and is loaded anew on each read.
	v.Config.GuestProfile = old.GuestProfile
	s.mu.Lock()
	oldPrefs := s.preferences
	resumeVersion := s.safety.pauseVersion
	if execution := s.jobs.execution(); execution.id != "" {
		resumeVersion = execution.pauseVersion
	}
	wasReady := vmAlive(s.profile, s.environmentDir())
	s.mu.Unlock()
	changed := old != v.Config || oldPrefs.AutoTimezone != v.Preferences.AutoTimezone || oldPrefs.AutoLanguage != v.Preferences.AutoLanguage
	var pendingStaticDraftErr error
	if changed && validate && old.RequireManagedProxy(s.profile) == nil {
		s.setMessage("正在验证新出口，现有环境保持运行…")
		loc, usedPreflight, e := s.probeCandidateLocation(s.operationContext(), old, v.Config, v.Preferences)
		if !usedPreflight {
			if err := s.finishLocationProbe(v.Config, loc, e); err != nil {
				return err
			}
		}
		if e != nil {
			if loc.IP == "" {
				manualStatic := v.Config.ExitPolicy.Mode == "static" && v.Config.ExitPolicy.IP != ""
				staticChanged := v.Config.ExitPolicy.Mode == "static" && v.Config.ExitPolicy != old.ExitPolicy
				staticAllowed := false
				if manualStatic {
					countryState, countryMsg := exitpolicy.CheckExitCountry(v.Config.ExitPolicy.IP, nil)
					if countryState == cage.CheckFailed {
						return errors.New("静态 IP 基准未保存：" + countryMsg)
					}
					staticAllowed = true
				}
				if saveStaticDraft && staticAllowed {
					// Offline static draft never treats manual input as live
					// observation evidence and never authorizes outbound traffic.
					v.Config.Timezone, v.Config.Locale, v.Config.BrowserLanguage = old.Timezone, old.Locale, old.BrowserLanguage
					pendingStaticDraftErr = e
				} else {
					if staticChanged {
						errMsg := fmt.Errorf("静态 IP 基准未保存，原规则保持不变：%w", e)
						if staticAllowed {
							return &jobRecoveryError{Recovery: "static-ip-draft-available", Err: errMsg}
						}
						return errMsg
					}
					return e
				}
			} else if v.Preferences.AutoTimezone || v.Preferences.AutoLanguage {
				return e
			}
		} else {
			v.Config = autoRegionSettings(v.Config, v.Preferences, loc)
		}
		if pendingStaticDraftErr == nil {
			v.Config.ExitPolicy = v.Config.ExitPolicy.BindMissing(loc.exitLocation())
			observed := loc.exitLocation()
			if result, message := v.Config.ExitPolicy.Evaluate(loc.IP, &observed); result != cage.CheckPassed {
				if result == cage.CheckUnknown && e != nil && !v.Preferences.AutoTimezone && !v.Preferences.AutoLanguage {
					return errors.New("时区和语言已选择手动设置，但所有出口仍须确认国家或地区。请重试位置检测或切换节点；静态 IP 和不限地区不能跳过大陆出口检查，原配置保持不变")
				}
				return errors.New(message)
			}
		}
	}
	if changed {
		if err := s.resumeNetworkIntentAt(resumeVersion); err != nil {
			return err
		}
		if s.operationContext().Err() != nil {
			return s.operationContext().Err()
		}
		if err = writePrivate(filepath.Join(s.profile, "previous-profile.json"), savedProfile{old, oldPrefs}); err != nil {
			return err
		}
		if err = cage.SaveDNSOptionsFile(filepath.Join(s.profile, previousDNSFile), old.DNS); err != nil {
			return err
		}
		if err = s.stopEnvironment(); err != nil {
			return err
		}
		if pendingStaticDraftErr != nil {
			_ = s.closeProxyGate("已保存待验证的静态 IP 基准，实时出口与完整检查通过前外网保持关闭")
		}
	}
	// A project is a live directory grant in the same VM, never a lifecycle change.
	if v.Preferences.Workspace != "" && s.vmRunning() {
		s.setMessage("正在连接项目文件夹…")
		if _, err = s.connectProject(v.Preferences.Workspace, true); err != nil {
			return err
		}
	}
	loginPrefsCommitted := false
	if !changed && oldPrefs.ReuseClaudeLogin != v.Preferences.ReuseClaudeLogin && s.vmRunning() {
		if err := s.syncLoginPreferences(s.operationContext(), v.Preferences.ReuseClaudeLogin); err != nil {
			return err
		}
		defer func() {
			if !loginPrefsCommitted {
				_ = s.syncLoginPreferences(s.operationContext(), oldPrefs.ReuseClaudeLogin)
			}
		}()
	}
	if v.Config.RequireManagedProxy(s.profile) == nil {
		err = s.saveExitPolicyConfig(v.Config)
	} else {
		err = writePrivate(s.configPath, v.Config)
	}
	if err == nil {
		// Older versions reject unknown configuration fields, so the extra
		// resolvers live in their own file beside the configuration.
		if err = cage.SaveDNSOptions(s.configPath, v.Config.DNS); err != nil {
			_ = writePrivate(s.configPath, old)
		}
	}
	if err != nil {
		return err
	}
	if err = writePrivate(filepath.Join(s.profile, "workbench.json"), v.Preferences); err != nil {
		_ = writePrivate(s.configPath, old)
		_ = cage.SaveDNSOptions(s.configPath, old.DNS)
		return err
	}
	loginPrefsCommitted = true
	s.mu.Lock()
	s.preferences = v.Preferences
	token, ready := s.credentials.Token, s.ready
	s.mu.Unlock()
	s.jobs.execution().settingsSaved()
	if !changed && ready && browserHomeURL(oldPrefs) != browserHomeURL(v.Preferences) {
		ctx, cancel := s.controlContext()
		defer cancel()
		if err = s.setBrowserHome(ctx, token, browserHomeURL(v.Preferences)); err != nil {
			return fmt.Errorf("设置已保存，但浏览器暂时未能应用默认网站，请恢复连接后重试：%w", err)
		}
	}
	if changed && wasReady {
		s.setMessage("正在重新连接客机…")
		if err = s.startEnvironment(false); err != nil {
			var network networkCheckError
			if errors.As(err, &network) {
				return fmt.Errorf("设置已保存，环境已启动。外网仍关闭，修复以下问题后可重新检测：%w", err)
			}
			return fmt.Errorf("设置已保存，环境尚未恢复就绪。请核对客机状态后重试启动：%w", err)
		}
	} else if changed && pendingStaticDraftErr == nil && v.Config.RequireManagedProxy(s.profile) == nil {
		if p, loadErr := managedproxy.Load(s.profile); loadErr == nil && p.Selected != "" && p.Endpoint() == v.Config.ProxyURL && p.Revision == v.Config.ProxyRevision && proxyDNSOutdated(p, v.Config) && proxyCoreRunning(s.operationContext(), s.profile, p) {
			s.setMessage("正在应用内置代理节点…")
			if err = s.activateProxy(p, v.Config); err != nil {
				return fmt.Errorf("设置已保存，但重启内置代理核心失败：%w", err)
			}
		}
	}
	if pendingStaticDraftErr != nil {
		return staticDraftPendingError{fmt.Errorf("已保存待验证的静态 IP 基准（%s），外网保持关闭。待代理恢复后请重新检测联网，实时出口、国家与隔离检查全部通过前不会放行外网：%w", v.Config.ExitPolicy.IP, pendingStaticDraftErr)}
	}
	return nil
}

func (s *Server) networkMonitorBlockedReason() string {
	if s.storageRecoveryStatus().Required {
		return "storage_recovery_pending"
	}
	return ""
}

// Only this phase needs the lifecycle lock. Full safety observation runs in its
// own loop, including while project operations hold the lifecycle lock.
func (s *Server) monitorNetworkTick(observed proxyInterfaceObservation, timing *monitorTiming) {
	if reason := s.networkMonitorBlockedReason(); reason != "" {
		timing.result = reason
		return
	}
	s.applyProxyInterfaceObservation(observed)
	timing.stage("physical_interface_apply")
	s.checkProxyHealth()
	timing.stage("proxy_health")
	s.recoverNetwork()
	timing.stage("recovery")
	s.refreshProxySubscriptions()
	timing.stage("subscriptions")
}

func (s *Server) monitorNetwork(ctx context.Context) {
	runNetworkMonitor(ctx, func(skipped *int) { s.runNetworkMonitorTick(ctx, skipped) })
}

func runNetworkMonitor(ctx context.Context, tick func(*int)) {
	skipped := 0
	for ctx.Err() == nil {
		tick(&skipped)
		// Start the interval after the round finishes so a slow probe never
		// causes another round to start immediately.
		timer := time.NewTimer(5 * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (s *Server) runNetworkMonitorTick(ctx context.Context, skipped *int) {
	timing := s.startMonitorTiming()
	defer s.recordMonitorTiming("network", timing)
	if reason := s.networkMonitorBlockedReason(); reason != "" {
		*skipped = 0
		timing.result = reason
		return
	}
	observed := s.observeProxyInterface(ctx)
	timing.stage("physical_interface")
	if ctx.Err() != nil {
		timing.result = "cancelled"
		return
	}
	s.withNetworkMonitorLock(timing, skipped, func() {
		if ctx.Err() != nil {
			timing.result = "cancelled"
			return
		}
		s.monitorNetworkTick(observed, timing)
	})
}

func (s *Server) withNetworkMonitorLock(timing *monitorTiming, skipped *int, tick func()) {
	s.mu.Lock()
	// Publish ownership with acquisition so project requests can distinguish
	// the monitor from a lifecycle operation and wait only for the former.
	yielded := s.projectOperationWaiters > 0
	acquired := !yielded && s.op.TryLock()
	if acquired {
		s.networkMonitorDone = make(chan struct{})
	}
	s.mu.Unlock()
	switch {
	case acquired:
		*skipped = 0
		defer func() {
			s.mu.Lock()
			s.op.Unlock()
			close(s.networkMonitorDone)
			s.networkMonitorDone = nil
			s.mu.Unlock()
		}()
		tick()
	case yielded:
		*skipped = 0
		timing.result = "project_operations_waiting"
	default:
		*skipped += 1
		timing.result = "operation_lock_busy"
		timing.stages = append(timing.stages, fmt.Sprintf("consecutive_lock_skips=%d", *skipped))
	}
}

func vmAlive(profile, workspace string) bool {
	if containerenv.Configured(profile) {
		environment, err := containerenv.Load(profile)
		if err != nil {
			return false
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		state, err := environment.State(ctx)
		return err == nil && state.Running
	}
	if workspace == "" {
		return false
	}
	b, e := os.ReadFile(filepath.Join(profile, "state", "lima", cage.InstanceName(profile, workspace), "cage-running.json"))
	if e != nil {
		return false
	}
	var record struct {
		PID     int    `json:"pid"`
		Started string `json:"started"`
	}
	if json.Unmarshal(b, &record) != nil || record.PID < 1 {
		return false
	}
	return processExists(record.PID) && cage.ProcessStartMatches(record.PID, record.Started)
}
func (s *Server) vmRunning() bool {
	return vmAlive(s.profile, s.environmentDir())
}
