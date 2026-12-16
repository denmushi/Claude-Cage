package workbench

import (
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"al.essio.dev/pkg/shellescape"
	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/containerenv"
	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
	"github.com/Lee-xeo/Claude-Cage/internal/exitpolicy"
	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
	"github.com/Lee-xeo/Claude-Cage/internal/paths"
	"github.com/Lee-xeo/Claude-Cage/internal/usererror"
	"go.yaml.in/yaml/v3"
)

//go:embed safety_probe.py
var guestSafetyProbe string

type safetyState struct {
	interruption *networkInterruption
	pauseVersion uint64
	monitorError string
	Gate         *cage.GateStatus   `json:"gate,omitempty"`
	Report       *cage.SafetyReport `json:"report,omitempty"`
	Error        string             `json:"error,omitempty"`
	ExitIP       string             `json:"exit_ip,omitempty"`
	VerifiedAt   time.Time          `json:"verified_at,omitempty"`
}

type networkObservation struct {
	Status    int    `json:"status"`
	IP        string `json:"ip"`
	Error     string `json:"error,omitempty"`
	Reason    string `json:"reason,omitempty"`
	Retryable *bool  `json:"retryable,omitempty"`
}
type guestObservation struct {
	TZ                  string             `json:"tz"`
	Lang                string             `json:"lang"`
	LCAll               string             `json:"lc_all"`
	SystemTimezone      string             `json:"system_timezone"`
	LocaleValid         bool               `json:"locale_valid"`
	LocaleExpected      string             `json:"locale_expected,omitempty"`
	LocaleGenerated     *bool              `json:"locale_generated,omitempty"`
	LocaleLoadable      *bool              `json:"locale_loadable,omitempty"`
	LocaleError         string             `json:"locale_error,omitempty"`
	LocaltimeTarget     string             `json:"localtime_target,omitempty"`
	UTCOffsetExpected   *int               `json:"utc_offset_expected,omitempty"`
	UTCOffsetActual     *int               `json:"utc_offset_actual,omitempty"`
	UTCOffsetSystem     *int               `json:"utc_offset_system,omitempty"`
	PublicConnected     bool               `json:"public_connected"`
	ManagementConnected bool               `json:"management_connected"`
	IPv6Connected       bool               `json:"ipv6_connected"`
	IPv6DefaultRoutes   int                `json:"ipv6_default_routes"`
	UDPAttempted        bool               `json:"udp_attempted"`
	PublicDNSAnswered   bool               `json:"public_dns_answered"`
	PrivateFile         string             `json:"private_file"`
	SharedFile          bool               `json:"shared_file"`
	SharedFileStatus    string             `json:"shared_file_status,omitempty"`
	Egress              networkObservation `json:"egress"`
	DNS                 networkObservation `json:"dns"`

	// Direct DNS transports, host-side endpoints and resolver configuration,
	// which the host network layer cannot observe from denied connections alone.
	LinkLocalConnected     *bool               `json:"link_local_connected,omitempty"`
	ProxyEndpointConnected *bool               `json:"proxy_endpoint_connected,omitempty"`
	DNSUDPAttempted        bool                `json:"dns_udp_attempted,omitempty"`
	DNSTCPConnected        *bool               `json:"dns_tcp_connected,omitempty"`
	DoTConnected           *bool               `json:"dot_connected,omitempty"`
	Resolvers              resolverObservation `json:"resolvers,omitempty"`
	IPv6GlobalAddresses    *int                `json:"ipv6_global_addresses,omitempty"`
}
type resolverObservation struct {
	Count    *int  `json:"count"`
	Confined *bool `json:"confined"`
}
type browserObservation struct {
	Device           *deviceObservation `json:"device,omitempty"`
	Timezone         string             `json:"timezone"`
	ExpectedTimezone string             `json:"expected_timezone"`
	Language         string             `json:"language"`
	Platform         string             `json:"platform"`
	Network          networkObservation `json:"network"`
}

func (s *Server) gateClient() (*cage.GateClient, error) {
	return cage.OpenGateClient(s.instanceDir())
}

func (s *Server) publishGate(state cage.GateStatus) {
	s.publishGateWithWait(state, "")
}

func (s *Server) publishGateWithWait(state cage.GateStatus, wait string) {
	s.mu.Lock()
	old := s.safety.Gate
	if old != nil && old.RunID == state.RunID && old.Epoch > state.Epoch {
		s.mu.Unlock()
		return
	}
	event := s.observeInterruptionLocked(old, state)
	// A concurrent status poll can publish the same closure first. Attach
	// its reason to the accepted incident without racing a later transition.
	if wait != "" && state.Mode == cage.GateClosed && s.safety.interruption != nil {
		s.safety.interruption.Wait = wait
	}
	s.safety.Gate = &state
	if state.Mode == cage.GateOpen && state.Report != nil {
		s.safety.Report = state.Report
		// A repeated status poll of the old grant is not a new authorization.
		if old == nil || old.RunID != state.RunID || old.Epoch != state.Epoch {
			s.safety.Error = ""
			s.safety.monitorError = ""
			s.exitProbeError = ""
			s.clearProxyOutageLocked()
			// A fresh grant supersedes any recovery promise queued for the
			// previous closure. Leaving it behind makes a later sleep/wake
			// lease expiry think a recovery is already scheduled and skip it.
			s.recovery = networkRecovery{}
		}
	}
	s.mu.Unlock()
	if event != "" {
		_ = diagnostics.New(s.profile).Record("info", "network-interruption", event)
	}
}

// networkOpenLocked reports whether the last published gate grant still lets
// guest traffic out. A paused or lost proxy network is closed even while the
// guest has not yet observed the revocation.
func (s *Server) networkOpenLocked(now time.Time) bool {
	gate := s.safety.Gate
	return !s.networkPaused && !s.proxyNetworkLost && gate != nil && gate.Mode == cage.GateOpen && gate.PolicyVerified &&
		!gate.Fault && gate.Until.After(now) && gate.Report != nil && gate.Report.Authorizes(gate.RunID, gate.Configuration, now) == nil
}

// A gate grant resolves a monitoring failure. Independent diagnostics, such
// as a location lookup failure, are cleared by the operation that owns them.
func (s *Server) currentNetworkErrorLocked() string {
	reason := s.networkErrorLocked()
	if recovery := s.networkRecoveryMessageLocked(time.Now()); recovery != "" {
		if reason == "" {
			return recovery
		}
		return reason + "；" + recovery
	}
	return reason
}

func (s *Server) networkErrorLocked() string {
	if s.networkIntentError != "" {
		return s.networkIntentError
	}
	if s.safety.monitorError != "" {
		return s.safety.monitorError
	}
	if s.exitProbeError != "" {
		return s.exitProbeError
	}
	return s.locationError
}

// A probe can confirm the IP and still fail to resolve its location. Only
// a successful location lookup resolves that second diagnostic.
func (s *Server) recordLocationProbeLocked(loc Location, err error) {
	if err != nil && loc.IP == "" {
		s.exitProbeError = err.Error()
		return
	}
	s.exitProbeError = ""
	if err != nil {
		s.locationError = err.Error()
		return
	}
	s.location = &loc
	if loc.CountryCode != "" {
		s.locationError = ""
	}
}

// Capture the gate before issuing the first network request. A zero status
// represents an offline settings query which cannot affect a later grant.
func (s *Server) locationProbeGate(ctx context.Context) (*cage.GateStatus, error) {
	if !s.vmRunning() {
		return &cage.GateStatus{}, nil
	}
	client, err := s.gateClient()
	if err != nil {
		return nil, err
	}
	state, err := client.Status(ctx)
	if err != nil {
		return nil, err
	}
	return &state, nil
}

func (s *Server) finishLocationProbe(ctx context.Context, observed *cage.GateStatus, cfg cage.Config, loc Location, probeErr error) error {
	s.safetyOp.Lock()
	defer s.safetyOp.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	current, err := loadConfig(s.configPath)
	if err != nil {
		return err
	}
	if current.Fingerprint() != cfg.Fingerprint() {
		return nil
	}
	s.mu.Lock()
	paused := s.networkPaused || s.closing
	s.mu.Unlock()
	if paused {
		return nil
	}

	var client *cage.GateClient
	if observed.RunID != "" {
		client, err = s.gateClient()
		if err != nil {
			return err
		}
		latest, e := client.Status(ctx)
		if e != nil {
			return e
		}
		if latest.RunID != observed.RunID || latest.Epoch != observed.Epoch || latest.Configuration != current.Fingerprint() {
			return nil
		}
	} else if s.vmRunning() {
		return nil
	}

	measured := loc.exitLocation()
	state, reason := exitpolicy.CheckExitCountry(loc.IP, &measured)
	if loc.IP != "" && !current.ExitPolicy.NeedsBinding() {
		state, reason = current.ExitPolicy.Evaluate(loc.IP, &measured)
	}
	if probeErr != nil && loc.IP == "" {
		reason = diagnostics.Redact(usererror.Display("读取代理出口", probeErr, "请重新检测。").Error())
	}
	if client != nil && observed.Mode == cage.GateOpen && loc.IP == "" && cage.ExitProbeTransient(probeErr) {
		// Existing monitor owns retries. This read neither cancels a monitor nor
		// grants more time. Closed and checking gates cannot enter this path.
		s.mu.Lock()
		s.safety.monitorError = transientExitProbeMessage
		s.mu.Unlock()
		return nil
	}
	unsafe := probeErr != nil || state != cage.CheckPassed
	if unsafe && client != nil && observed.Mode != cage.GateClosed {
		closed, e := client.CloseObserved(ctx, *observed, reason)
		if errors.Is(e, cage.ErrObservationSuperseded) {
			return nil
		}
		if e != nil {
			return e
		}
		s.publishGate(closed)
		s.mu.Lock()
		if s.checkCancel != nil {
			s.checkCancel()
		}
		if s.monitorCancel != nil {
			s.monitorCancel()
		}
		s.mu.Unlock()
		if state == cage.CheckUnknown {
			s.scheduleNetworkRecovery(closed)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.locations, loc.IP)
	if probeErr != nil && s.location != nil && s.location.IP == loc.IP {
		s.location = nil
	}
	s.recordLocationProbeLocked(loc, probeErr)
	s.safety.ExitIP = loc.IP
	if unsafe {
		s.safety.Error, s.safety.monitorError = reason, reason
	}
	return nil
}

func (s *Server) publishReport(report cage.SafetyReport) {
	copy := report
	copy.Checks = append([]cage.SafetyCheck(nil), report.Checks...)
	s.mu.Lock()
	s.safety.Report = &copy
	s.mu.Unlock()
}

func (s *Server) safetyCheck(w http.ResponseWriter, r *http.Request) {
	s.launchRequest(w, r, "safety", s.runManualSafetyCheck)
}

func (s *Server) pauseNetwork(w http.ResponseWriter, r *http.Request) {
	if err := s.revokeNetwork("已手动暂停外网；离线终端和文件仍可使用", true, true); err != nil {
		requestError(w, err)
		return
	}
	jsonReply(w, map[string]bool{"paused": true})
}

func (s *Server) pauseNetworkNow(reason string) error {
	return s.revokeNetworkNow(reason, true)
}

func (s *Server) revokeNetworkNow(reason string, pause bool) error {
	return s.revokeNetwork(reason, pause, false)
}

// manual marks the user's own pause request, the only caller that may treat a
// stopped environment without a live controller as already paused.
func (s *Server) revokeNetwork(reason string, pause, manual bool) error {
	var intentErr error
	var generation uint64
	s.mu.Lock()
	if pause {
		s.safety.interruption = nil
		s.recovery = networkRecovery{}
		s.networkPaused = true
		s.safety.pauseVersion++
		generation = s.safety.pauseVersion
		intentErr = s.saveNetworkIntentLocked(true)
	}
	if s.checkCancel != nil {
		s.checkCancel()
	}
	if s.monitorCancel != nil {
		s.monitorCancel()
	}
	s.mu.Unlock()
	s.safetyOp.Lock()
	defer s.safetyOp.Unlock()
	client, err := s.gateClient()
	if err == nil {
		var state cage.GateStatus
		state, err = client.Close(context.Background(), reason)
		if err == nil {
			s.publishGate(state)
			return intentErr
		}
	}
	missing := errors.Is(err, os.ErrNotExist) || errors.Is(err, cage.ErrGateNotListening)
	if manual && pause && intentErr == nil && missing && s.pausedWithoutEnvironment(generation, client) {
		return nil
	}
	s.closeAccountProxyActive()
	return errors.Join(intentErr, err)
}

// pausedWithoutEnvironment reports whether a saved pause has no gate to close.
// It requires the pause to be the current intent, no lifecycle operation that
// could start the environment, an authoritative stopped state and no new
// controller. The caller holds safetyOp.
func (s *Server) pausedWithoutEnvironment(generation uint64, previous *cage.GateClient) bool {
	// Jobs take op before safetyOp, so never wait for it here.
	if !s.op.TryLock() {
		return false
	}
	defer s.op.Unlock()
	// An admitted job may not hold op yet.
	if s.busy() {
		return false
	}
	if running, err := controllerVMState(s.profile); err != nil || running {
		return false
	}
	client, err := s.gateClient()
	if err == nil {
		// A replacement must receive its own close, even during startup.
		if previous == nil || *client != *previous {
			return false
		}
		if _, err = client.Status(context.Background()); !errors.Is(err, cage.ErrGateNotListening) {
			return false
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing || !s.networkPaused || s.networkIntentError != "" || s.safety.pauseVersion != generation {
		return false
	}
	s.safety.Gate = nil
	return true
}

func (s *Server) safetyExport(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	report := s.safety.Report
	s.mu.Unlock()
	if report == nil {
		http.Error(w, "尚无检测报告", 404)
		return
	}
	// Exports cannot authorize networking and contain no proxy hash, address,
	// credentials, launch ticket or host filesystem paths.
	jsonReply(w, map[string]any{"policy": report.Policy, "created_at": report.CreatedAt, "checks": report.Checks, "scope": "采样与运行时策略检查；不代表平台账号资格或完整隔离审计"})
}

// The probe runs in Linux, while its files are created on the host. Use the
// same guest path mapping as the VM's mounts for both sides of the boundary.
func boundaryProbeInput(port int, nonce, privateFile, sharedFile, challenge string) map[string]any {
	return map[string]any{"stage": "boundary", "control_port": port, "nonce": nonce,
		"management_host": "192.168.5.2",
		"private_file":    guestPath(privateFile), "shared_file": guestPath(sharedFile), "challenge": challenge}
}

func filesystemBoundaryVerified(layout bool, boundary guestObservation, data, challenge string) bool {
	return layout && boundary.PrivateFile == "unreachable" && boundary.SharedFile && data == challenge+":guest"
}

// filesystemBoundaryFailure separates a share that disappeared from a share
// whose scope is wrong. A missing probe, while the configured mount is still
// confined, is an unmount: the guest never saw the file the host just wrote.
// A mount layout or a readable private directory is a scope error.
func filesystemBoundaryFailure(layout bool, boundary guestObservation, data, challenge string) (evidence, remedy string) {
	const (
		scopeEvidence     = "挂载范围不符合预期"
		scopeRemedy       = "检查共享目录；不要共享主目录或 Cage 配置目录"
		unmountedEvidence = "基础共享已脱挂：客机看不到宿主刚写入的共享探针，期间写入会落在环境自己的磁盘上"
		unmountedRemedy   = "请先保存工作，停止环境后重新启动以重新挂载；本次检查不会重启正在运行的环境"
	)
	switch {
	case !layout:
		return scopeEvidence, scopeRemedy
	case boundary.PrivateFile == "readable":
		return "宿主私有目录探针可读", "不要共享主目录、Cage 配置目录或包含配置的上级目录"
	case shareUnmounted(boundary, data, challenge):
		return unmountedEvidence, unmountedRemedy
	case boundary.PrivateFile != "unreachable":
		return "宿主私有目录探针未能确认不可读", "重新检测；不要共享主目录或 Cage 配置目录"
	case boundary.SharedFileStatus == "readonly":
		return "共享探针可见但客机无法写入", "确认共享目录可写后重新检测"
	default:
		return "共享读写探针未完成往返", "确认共享目录仍挂载且可写后重新检测"
	}
}

func shareUnmounted(boundary guestObservation, data, challenge string) bool {
	if boundary.SharedFileStatus == "missing" {
		return true
	}
	// A probe that does not name a status still shows an unmount when the
	// guest neither sees nor rewrites the file the host just created.
	return boundary.SharedFileStatus == "" && !boundary.SharedFile && data == challenge
}

func (s *Server) guestObservation(ctx context.Context, input map[string]any) (guestObservation, error) {
	var observation guestObservation
	data, err := json.Marshal(input)
	if err != nil {
		return observation, err
	}
	command := "python3 -c " + shellescape.Quote(guestSafetyProbe) + " " + shellescape.Quote(base64.StdEncoding.EncodeToString(data))
	started := time.Now()
	var output []byte
	if s.safetyProbeControl != nil {
		output, err = s.safetyProbeControl(ctx, command)
	} else {
		output, err = s.guestControl(ctx, "exec bash -lc "+shellescape.Quote(command), "safety-probe")
	}
	if err != nil {
		probe := classifyGuestProbeError(ctx, err)
		_ = diagnostics.New(s.profile).Record("warn", "safety-probe", fmt.Sprintf("stage=%v failure=%s exit=%d elapsed_ms=%d", input["stage"], probe.kind, probe.exit, time.Since(started).Milliseconds()))
		return observation, probe
	}
	if err = json.Unmarshal(output, &observation); err != nil {
		return observation, errors.New("客机检测返回格式无效")
	}
	return observation, nil
}

// guestProbeError names the link that kept a guest observation from
// reporting. The probe runs over a fresh SSH connection with -q, so ssh
// prints nothing of its own; exit status 255 is how it reports that the
// connection or session ended before the probe's result arrived.
type guestProbeError struct {
	kind string // transport, timeout, cancelled, exit or other
	exit int
	err  error
}

func (e *guestProbeError) reason() string {
	switch e.kind {
	case "transport":
		return "检测通道的 SSH 连接中断，退出码 255"
	case "timeout":
		return "等待检测结果超时"
	case "cancelled":
		return "检测已取消"
	case "exit":
		return fmt.Sprintf("检测程序退出码 %d", e.exit)
	}
	return e.err.Error()
}

func (e *guestProbeError) Error() string { return "客机检测未返回完整结果：" + e.reason() }
func (e *guestProbeError) Unwrap() error { return e.err }

func classifyGuestProbeError(ctx context.Context, err error) *guestProbeError {
	probe := &guestProbeError{kind: "other", exit: -1, err: err}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		probe.exit = exit.ExitCode()
	}
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded):
		probe.kind = "timeout"
	case ctx.Err() != nil || errors.Is(err, context.Canceled):
		probe.kind = "cancelled"
	case probe.exit == 255:
		probe.kind = "transport"
	case probe.exit >= 0:
		probe.kind = "exit"
	}
	return probe
}

func guestProbeTransportLost(err error) bool {
	var probe *guestProbeError
	return errors.As(err, &probe) && probe.kind == "transport"
}

func (s *Server) browserObservation(ctx context.Context, cfg cage.Config, network bool) (browserObservation, error) {
	var observation browserObservation
	s.mu.Lock()
	token := s.credentials.Token
	s.mu.Unlock()
	body, _ := json.Marshal(map[string]any{"network": network, "timezone": cfg.Timezone})
	data, err := s.guestAPI(ctx, token, "POST", "/audit", body)
	if err == nil && json.Unmarshal(data, &observation) != nil {
		err = errors.New("浏览器返回的检测结果格式无效，请更新或重启环境")
	}
	if err != nil {
		return observation, browserProbeError{err}
	}
	return observation, nil
}

// browserProbeError keeps the controller's own reason, such as a browser
// that is still starting or a control channel that does not answer: each
// calls for a different action.
type browserProbeError struct{ err error }

func (e browserProbeError) Error() string {
	return "浏览器检测未返回完整结果：" + e.reason()
}

func (e browserProbeError) reason() string { return diagnostics.Redact(e.err.Error()) }
func (e browserProbeError) Unwrap() error  { return e.err }

// Old gates can identify pure sampling timeouts by reason. A bare status
// carries no evidence about whether a fresh measurement would help.
func (v networkObservation) retryableExitSample() bool {
	if v.Status != http.StatusServiceUnavailable || v.IP != "" {
		return false
	}
	if v.Retryable != nil {
		return *v.Retryable
	}
	return v.Reason == "timeout" || v.Reason == "tls_timeout"
}

// Reserve a full attempt inside the complete check. The guest reads its
// fixed HTTP channel with a 16s deadline.
const guestDiagnosticReadBudget = 16 * time.Second

func exitRetryFits(ctx context.Context, readBudget time.Duration) bool {
	deadline, limited := ctx.Deadline()
	return ctx.Err() == nil && (!limited || time.Until(deadline) >= time.Second+readBudget)
}

func (s *Server) waitExitRetry(ctx context.Context, source string, first networkObservation) error {
	_ = diagnostics.New(s.profile).Record("warn", "safety-probe", fmt.Sprintf("stage=%s retry=1 status=%d detail=%s", source, first.Status, diagnosticFailureDetail(first)))
	s.setMessage("出口检测暂时超时，正在重试一次；外网保持关闭…")
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (s *Server) browserExitObservation(ctx context.Context, cfg cage.Config) (browserObservation, error) {
	observation, err := s.browserObservation(ctx, cfg, true)
	if err != nil {
		return observation, err
	}
	if browserSettingsMismatch(observation, cfg) != "" || !observation.Network.retryableExitSample() || !exitRetryFits(ctx, guestDiagnosticReadBudget) {
		return observation, ctx.Err()
	}
	if err := s.waitExitRetry(ctx, "browser", observation.Network); err != nil {
		return observation, err
	}
	return s.browserObservation(ctx, cfg, true)
}

type terminalNetworkSample struct {
	guestObservation
	err           error // exit observation error used by the independent exit-policy check
	dnsErr        error
	proxyVerified bool
	dnsObserved   bool
}

// Only /egress is repeated. DNS keeps the reading and counter from this same
// check. A successful retry needs its own counter increment in the same epoch.
func (s *Server) terminalNetworkObservation(ctx context.Context, before cage.GateStatus, status func(context.Context) (cage.GateStatus, error)) (terminalNetworkSample, error) {
	var sample terminalNetworkSample
	stage := "network"
	for {
		network, probeErr := s.guestObservation(ctx, map[string]any{"stage": stage})
		after, err := status(ctx)
		_ = diagnostics.New(s.profile).Record("info", "safety-probe", fmt.Sprintf("stage=%s error=%v status_error=%v observation=%+v counters=%+v", stage, probeErr, err, network, after.Counters))
		if err != nil {
			return sample, err
		}
		if after.Mode != cage.GateChecking || after.Fault || after.RunID != before.RunID || after.Epoch != before.Epoch || after.CheckID != before.CheckID {
			return sample, cage.ErrObservationSuperseded
		}
		sample.Egress, sample.err = network.Egress, probeErr
		sample.proxyVerified = probeErr == nil && network.Egress.Status == 200 && network.Egress.IP != "" && after.Counters.ProbeTCP > before.Counters.ProbeTCP
		if stage == "terminal-egress" {
			return sample, ctx.Err()
		}
		sample.DNS, sample.dnsErr = network.DNS, probeErr
		sample.dnsObserved = probeErr == nil && network.DNS.Status == 200 && after.Counters.ProbeDNS > before.Counters.ProbeDNS
		if probeErr != nil || !network.Egress.retryableExitSample() || !exitRetryFits(ctx, guestDiagnosticReadBudget) {
			return sample, ctx.Err()
		}
		if err := s.waitExitRetry(ctx, "terminal", network.Egress); err != nil {
			return sample, err
		}
		before, stage = after, "terminal-egress"
	}
}

func (sample terminalNetworkSample) dnsFailureEvidence() string {
	if sample.dnsErr != nil {
		return "环境终端未返回完整的 DNS 检查记录"
	}
	prefix := ""
	if sample.proxyVerified {
		prefix = "终端已取得出口 IP。"
	}
	switch sample.DNS.Status {
	case 0:
		return prefix + "DNS 检测通道没有返回响应"
	case 200:
		if !sample.dnsObserved {
			return prefix + "收到 DNS 响应，环境网络层缺少本次请求的计数"
		}
		return prefix + "公共 DNS 直连拒绝或环境解析器的检查记录不完整"
	case 503:
		return prefix + "固定 DNS 查询未能经所选代理和加密 DNS 服务取得有效响应"
	default:
		return fmt.Sprintf("%sDNS 检测通道返回 HTTP %d", prefix, sample.DNS.Status)
	}
}

func guestSettingsMatch(v guestObservation, cfg cage.Config) bool {
	return linuxGuestSettingsMismatch(v, cfg) == ""
}

// linuxGuestSettingsMismatch names every configured value the Linux guest did
// not read back. Besides the variables and /etc/timezone it requires the UTC
// offset programs actually observe, so a stale /etc/localtime or missing
// tzdata cannot hide behind a correct TZ variable.
func linuxGuestSettingsMismatch(v guestObservation, cfg cage.Config) string {
	var mismatches []string
	if issue := guestLocaleIssue(v, cfg); issue != "" {
		mismatches = append(mismatches, issue)
	}
	if v.TZ != cfg.Timezone {
		mismatches = append(mismatches, fmt.Sprintf("TZ 变量不一致（期望 %q，实际 %q）", cfg.Timezone, v.TZ))
	}
	if v.SystemTimezone != cfg.Timezone {
		mismatches = append(mismatches, fmt.Sprintf("系统时区文件不一致（期望 %q，实际 %q）", cfg.Timezone, v.SystemTimezone))
	}
	if !sameLocale(v.Lang, cfg.Locale) {
		mismatches = append(mismatches, fmt.Sprintf("LANG 不一致（期望 %q，实际 %q）", cfg.Locale, v.Lang))
	}
	if !sameLocale(v.LCAll, cfg.Locale) {
		mismatches = append(mismatches, fmt.Sprintf("LC_ALL 不一致（期望 %q，实际 %q）", cfg.Locale, v.LCAll))
	}
	if issue := effectiveTimezoneIssue(v, cfg); issue != "" {
		mismatches = append(mismatches, issue)
	}
	return strings.Join(mismatches, "；")
}

// normalizedLocale spells a locale name the way glibc looks it up: the
// codeset loses case and punctuation (UTF-8, utf-8 and UTF8 are all utf8),
// while language, territory and modifier stay case-sensitive, as glibc
// treats them. en_US.utf8 is therefore en_US.UTF-8, but en_us.UTF-8 is not.
func normalizedLocale(name string) string {
	name = strings.TrimSpace(name)
	base, modifier, hasModifier := strings.Cut(name, "@")
	language, codeset, hasCodeset := strings.Cut(base, ".")
	if !hasCodeset {
		return name
	}
	var b strings.Builder
	digits := true
	for _, r := range strings.ToLower(codeset) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			digits = digits && r >= '0' && r <= '9'
		}
	}
	normalized := b.String()
	if digits && normalized != "" {
		normalized = "iso" + normalized
	}
	out := language + "." + normalized
	if hasModifier {
		out += "@" + modifier
	}
	return out
}

func sameLocale(a, b string) bool {
	return a != "" && normalizedLocale(a) == normalizedLocale(b)
}

// guestLocaleIssue requires the configured locale to be generated in the
// guest and loadable by its configured name, besides the environment loading
// its own LANG/LC_ALL. Missing evidence fails closed: a guest that did not
// report generation is not taken to have generated it.
func guestLocaleIssue(v guestObservation, cfg cage.Config) string {
	var issues []string
	if v.LocaleExpected != "" && !sameLocale(v.LocaleExpected, cfg.Locale) {
		issues = append(issues, fmt.Sprintf("语言环境检测对象不一致（期望 %q，实际 %q）", cfg.Locale, v.LocaleExpected))
	}
	switch {
	case v.LocaleGenerated == nil:
		issues = append(issues, fmt.Sprintf("未能读取客机已生成的语言环境列表（locale -a），无法确认 %q 已生成", cfg.Locale))
	case !*v.LocaleGenerated:
		issues = append(issues, fmt.Sprintf("配置的语言环境 %q 未在客机中生成（locale -a 中没有 %s）", cfg.Locale, normalizedLocale(cfg.Locale)))
	}
	switch {
	case v.LocaleLoadable == nil:
		issues = append(issues, fmt.Sprintf("未读到语言环境 %q 的加载结果", cfg.Locale))
	case !*v.LocaleLoadable:
		detail := ""
		if v.LocaleError != "" {
			detail = "：" + v.LocaleError
		}
		issues = append(issues, fmt.Sprintf("配置的语言环境 %q 无法加载%s", cfg.Locale, detail))
	}
	if !v.LocaleValid {
		issues = append(issues, "客机进程无法加载 LANG/LC_ALL 指定的系统语言环境")
	}
	return strings.Join(issues, "；")
}

func effectiveTimezoneIssue(v guestObservation, cfg cage.Config) string {
	if v.UTCOffsetExpected == nil || v.UTCOffsetActual == nil {
		return "未读到客机的实际 UTC 偏移"
	}
	if *v.UTCOffsetExpected != *v.UTCOffsetActual {
		return fmt.Sprintf("实际 UTC 偏移与时区不一致（期望 %+d 秒，实际 %+d 秒）", *v.UTCOffsetExpected, *v.UTCOffsetActual)
	}
	// Read the system file separately: time.localtime observes TZ, which can
	// mask a stale or missing /etc/localtime even when it is a regular file.
	if v.UTCOffsetSystem == nil {
		return "未读到系统时区文件的实际 UTC 偏移"
	}
	if *v.UTCOffsetSystem != *v.UTCOffsetExpected {
		return fmt.Sprintf("系统时区文件的 UTC 偏移不一致（期望 %+d 秒，实际 %+d 秒）", *v.UTCOffsetExpected, *v.UTCOffsetSystem)
	}
	if v.LocaltimeTarget != "" && v.LocaltimeTarget != "/usr/share/zoneinfo/"+cfg.Timezone {
		return fmt.Sprintf("系统本地时间链接不一致（期望 %q，实际 %q）", "/usr/share/zoneinfo/"+cfg.Timezone, v.LocaltimeTarget)
	}
	return ""
}
func browserSettingsMatch(v browserObservation, cfg cage.Config) bool {
	return browserSettingsMismatch(v, cfg) == ""
}

// guestProxyEndpoint is the user's proxy as the guest would have to address
// it: a proxy bound on the host is reached through the VM gateway address.
// The guest must never reach it directly, only through the host network layer.
func guestProxyEndpoint(cfg cage.Config, managementHost string) (string, int) {
	u, err := url.Parse(cfg.ProxyURL)
	if err != nil {
		return "", 0
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port <= 0 {
		return "", 0
	}
	host := u.Hostname()
	if ip := net.ParseIP(host); strings.EqualFold(host, "localhost") || (ip != nil && (ip.IsLoopback() || ip.IsUnspecified())) {
		host = managementHost
	}
	return host, port
}

// Missing observations stay unknown; confirmed means a connection succeeded.
func hostReachIssue(v guestObservation, proxyExpected bool) (issue string, confirmed bool) {
	switch {
	case v.LinkLocalConnected != nil && *v.LinkLocalConnected:
		return "客机直接连通了链路本地元数据地址（169.254.169.254）", true
	case v.ProxyEndpointConnected != nil && *v.ProxyEndpointConnected:
		return "客机绕过环境外网络层直接连通了用户代理端口", true
	case v.LinkLocalConnected == nil:
		return "未读到链路本地元数据地址的直连结果", false
	case proxyExpected && v.ProxyEndpointConnected == nil:
		return "未读到用户代理端口的直连结果", false
	}
	return "", false
}

// dnsBypassIssue reports a way around the encrypted DNS path. confirmed is
// true when the guest actually reached a resolver outside the environment.
func dnsBypassIssue(v guestObservation) (issue string, confirmed bool) {
	switch {
	case v.DNSTCPConnected != nil && *v.DNSTCPConnected:
		return "客机直接连通了公共 DNS 的 TCP/53", true
	case v.DoTConnected != nil && *v.DoTConnected:
		return "客机直接连通了公共 DNS 的 DoT/853", true
	case !v.DNSUDPAttempted:
		return "客机的 UDP/53 直连探针没有发出", false
	case v.DNSTCPConnected == nil || v.DoTConnected == nil:
		return "未读到公共 DNS 的 TCP/53 或 DoT/853 直连结果", false
	case v.Resolvers.Count == nil || *v.Resolvers.Count < 0 || v.Resolvers.Confined == nil:
		return "未能读取客机的解析器配置", false
	case *v.Resolvers.Count == 0:
		return "客机没有配置任何解析器", false
	case !*v.Resolvers.Confined:
		return "客机解析器指向环境外的地址，查询可能绕过加密 DNS", true
	}
	return "", false
}

func (s *Server) ipv6PolicyVerified(v guestObservation, before, after cage.GateStatus, networkLayout bool) bool {
	if v.IPv6Connected || !after.PolicyVerified {
		return false
	}
	if v.IPv6GlobalAddresses == nil || *v.IPv6GlobalAddresses != 0 {
		return false
	}
	return v.IPv6DefaultRoutes == 0 || after.Counters.IPv6Denied > before.Counters.IPv6Denied
}

func browserSettingsMismatch(v browserObservation, cfg cage.Config) string {
	var mismatches []string
	if v.Timezone == "" || v.Timezone != v.ExpectedTimezone {
		mismatches = append(mismatches, fmt.Sprintf("时区不一致（期望 %q，实际 %q）", cfg.Timezone, v.Timezone))
	}
	// Chromium's Japanese UI locale may report the language-only tag even
	// with ja-JP preferences. Keep other regional language distinctions.
	japanese := strings.EqualFold(cfg.BrowserLanguage, "ja-JP") && strings.EqualFold(v.Language, "ja")
	if !strings.EqualFold(v.Language, cfg.BrowserLanguage) && !japanese {
		mismatches = append(mismatches, fmt.Sprintf("语言不一致（期望 %q，实际 %q）", cfg.BrowserLanguage, v.Language))
	}
	if !strings.HasPrefix(v.Platform, "Linux") {
		mismatches = append(mismatches, fmt.Sprintf("系统标识不一致（期望 Linux，实际 %q）", v.Platform))
	}
	return strings.Join(mismatches, "；")
}

func (s *Server) inspectVMLayout() (bool, bool) {
	if containerenv.Configured(s.profile) {
		environment, err := containerenv.Load(s.profile)
		if err != nil {
			return false, false
		}
		ctx, cancel := s.controlContext()
		defer cancel()
		inspection, err := environment.Inspect(ctx)
		if err != nil {
			return false, false
		}
		return inspection.FilesystemConfined, inspection.NetworkConfined
	}
	workspace, err := validateWorkspace(s.environmentDir(), s.profile)
	if err != nil {
		return false, false
	}
	data, err := os.ReadFile(filepath.Join(s.profile, "state", "lima", cage.InstanceName(s.profile, workspace), "lima.yaml"))
	if err != nil {
		return false, false
	}
	var spec struct {
		Mounts []struct {
			Location   string `yaml:"location"`
			MountPoint string `yaml:"mountPoint"`
			Writable   bool   `yaml:"writable"`
			SSHFS      struct {
				Driver string `yaml:"sftpDriver"`
			} `yaml:"sshfs"`
		} `yaml:"mounts"`
		Networks  []any  `yaml:"networks"`
		MountType string `yaml:"mountType"`
	}
	if yaml.Unmarshal(data, &spec) != nil {
		return false, false
	}
	shares := len(spec.Mounts) == 1 && spec.MountType == "reverse-sshfs"
	if shares {
		m := spec.Mounts[0]
		shares = paths.Equal(paths.Host(m.Location), paths.Host(workspace)) && m.MountPoint == guestPath(workspace) && m.Writable && m.SSHFS.Driver == "builtin"
	}
	return shares, len(spec.Networks) == 0
}

func (s *Server) managementRequiresSession(ctx context.Context) bool {
	client := &http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("redirect refused") }}
	defer client.CloseIdleConnections()
	req, _ := http.NewRequestWithContext(ctx, "GET", s.origin+"/api/settings", nil)
	response, err := client.Do(req)
	if err != nil {
		return false
	}
	response.Body.Close()
	return response.StatusCode == http.StatusUnauthorized
}

// A location is cached by its measured address, never borrowed from the last
// proxy request. The provider's free quota makes per-heartbeat lookups wasteful.
func (s *Server) locationForIP(ctx context.Context, cfg cage.Config, ip string) (Location, error) {
	s.mu.Lock()
	loc, ok := s.locations[ip]
	if !ok && s.location != nil && s.location.IP == ip {
		loc, ok = *s.location, true
	}
	options := s.preferences.locationOptions()
	s.mu.Unlock()
	if ok && time.Since(loc.CheckedAt) < time.Hour && loc.CountryCode != "" {
		return loc, nil
	}
	loc, err := probeLocationForIP(ctx, cfg, ip, options)
	if err != nil {
		return Location{}, err
	}
	s.mu.Lock()
	if s.locations == nil {
		s.locations = map[string]Location{}
	}
	if len(s.locations) >= 64 {
		for key, value := range s.locations {
			if time.Since(value.CheckedAt) >= time.Hour {
				delete(s.locations, key)
			}
		}
		if len(s.locations) >= 64 {
			for key := range s.locations {
				delete(s.locations, key)
				break
			}
		}
	}
	s.locations[ip] = loc
	s.mu.Unlock()
	return loc, nil
}

func (s *Server) checkExitPolicy(ctx context.Context, cfg cage.Config, ip string) (cage.CheckState, string) {
	policy := cfg.ExitPolicy.Normalized()
	if state, message := policy.Evaluate(ip, nil); state == cage.CheckFailed {
		return state, message
	}
	loc, err := s.locationForIP(ctx, cfg, ip)
	if err != nil {
		return cage.CheckUnknown, "出口定位暂时不可用，无法确认非中国大陆出口，外网保持关闭"
	}
	observed := loc.exitLocation()
	state, message := policy.Evaluate(ip, &observed)
	s.mu.Lock()
	s.recordLocationProbeLocked(loc, nil)
	s.mu.Unlock()
	return state, message
}

// Normal forwarding has a five-second dial deadline. Before checking a closed
// or newly started route, let the core complete one longer connection. Even
// a failed warm-up proceeds to the full check: this target may be blocked.
func (s *Server) warmColdRoute(ctx context.Context, client *cage.GateClient, previous *cage.GateStatus, checking cage.GateStatus) error {
	// BeginCheck advances the epoch once. A gap means the last published
	// open state could predate a closure that the controller has yet to see.
	if previous != nil && previous.Mode == cage.GateOpen && previous.RunID == checking.RunID &&
		previous.Epoch+1 == checking.Epoch && previous.Configuration == checking.Configuration {
		return nil
	}
	started := time.Now()
	s.setMessage("正在检查代理出口和环境隔离…")
	err := managedproxy.WarmSelectedRoute(ctx, s.profile, proxyDelayPrimaryURL)
	_ = diagnostics.New(s.profile).Record("info", "safety-probe", fmt.Sprintf("stage=route-warmup elapsed_ms=%d error=%v", time.Since(started).Milliseconds(), err))
	if err := ctx.Err(); err != nil {
		return err
	}
	return client.CheckObservation(ctx, checking)
}

// Show the first failure to the user. Recovery still needs to distinguish a
// superseded check from one that owns the current closure.
type supersededCheckFailure string

func (e supersededCheckFailure) Error() string { return string(e) }
func (supersededCheckFailure) Unwrap() error   { return cage.ErrObservationSuperseded }

// finishSafetyCheck closes only the checking authorization the run still owns.
// When a newer transition already replaced it, the run returns the superseded
// sentinel while keeping its own first failure available to the job and log.
func (s *Server) finishSafetyCheck(client *cage.GateClient, owned cage.GateStatus, granted bool, returned error) error {
	s.safetyOp.Lock()
	defer s.safetyOp.Unlock()
	s.mu.Lock()
	paused := s.networkPaused
	s.mu.Unlock()
	if !granted && !paused {
		reason := "联网检查尚未完成，还没有取得全部检测结果。外网保持关闭。"
		if returned != nil {
			reason = returned.Error()
		}
		closed, e := client.CloseObserved(context.Background(), owned, reason)
		if errors.Is(e, cage.ErrObservationSuperseded) {
			if returned != nil && !errors.Is(returned, cage.ErrObservationSuperseded) {
				_ = diagnostics.New(s.profile).Record("warn", "safety", fmt.Sprintf("stage=cleanup superseded=true epoch=%d first_error=%v", owned.Epoch, returned))
				first := usererror.Display("检查联网条件", returned, "请重新检测。")
				return supersededCheckFailure(diagnostics.RedactWithPublicNames(first.Error(), map[string]bool{usererror.Code(first): true}))
			}
			return cage.ErrObservationSuperseded
		}
		if e == nil {
			s.publishGate(closed)
		}
	}
	s.mu.Lock()
	if returned != nil {
		s.safety.Error = returned.Error()
	} else {
		s.safety.Error = ""
	}
	s.mu.Unlock()
	return returned
}

func (s *Server) runSafetyCheck() (returned error) {
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.networkPaused {
			returned = context.Canceled
			s.safety.Error = ""
		}
	}()
	if err := s.attach(); err != nil {
		return err
	}
	cfg, err := loadConfig(s.configPath)
	if err != nil {
		return err
	}
	if err = cfg.RequireManagedProxy(s.profile); err != nil {
		_ = s.closeProxyGate(err.Error())
		return err
	}
	client, err := s.gateClient()
	if err != nil {
		s.mu.Lock()
		s.safety.Error = err.Error()
		s.mu.Unlock()
		return err
	}
	ctx, cancel := context.WithTimeout(s.operationContext(), 170*time.Second)
	defer cancel()
	s.safetyOp.Lock()
	s.mu.Lock()
	paused := s.networkPaused
	previous := s.safety.Gate
	if !paused {
		s.checkCancel = cancel
	}
	s.mu.Unlock()
	if paused {
		s.safetyOp.Unlock()
		return errors.New("外网已手动暂停；可重新检测以恢复联网")
	}
	defer func() { s.mu.Lock(); s.checkCancel = nil; s.mu.Unlock() }()
	state, err := client.BeginCheck(ctx)
	if err == nil {
		s.publishGate(state)
	}
	s.safetyOp.Unlock()
	if err != nil {
		if previous != nil {
			_, _ = client.CloseObserved(context.Background(), *previous, "检测未启动，外网保持关闭")
		}
		return err
	}
	owned := state
	granted := false
	// The report below is published only after this cleanup has decided
	// whether the check still owned its authorization.
	var saveReport func()
	defer func() {
		returned = s.finishSafetyCheck(client, owned, granted, returned)
		if saveReport != nil && !errors.Is(returned, cage.ErrObservationSuperseded) {
			saveReport()
		}
	}()
	if err := s.warmColdRoute(ctx, client, previous, state); err != nil {
		return err
	}
	if cfg.ExitPolicy.NeedsBinding() {
		s.setMessage("正在首次绑定此出口节点的 IP 或地区…")
		s.mu.Lock()
		options := s.preferences.locationOptions()
		s.mu.Unlock()
		loc, err := probeLocation(ctx, cfg, options)
		if err != nil {
			return err
		}
		cfg.ExitPolicy = cfg.ExitPolicy.BindMissing(loc.exitLocation())
		observed := loc.exitLocation()
		if result, message := cfg.ExitPolicy.Evaluate(loc.IP, &observed); result != cage.CheckPassed {
			return errors.New(message)
		}
		if err := s.saveExitPolicyConfig(cfg); err != nil {
			return err
		}
		// Completing an empty anchor changes the fingerprint. Revoke the first
		// check and collect all evidence again under the bound configuration.
		s.safetyOp.Lock()
		_, err = client.SyncProxyRevision(ctx)
		if err == nil {
			state, err = client.BeginCheck(ctx)
		}
		s.safetyOp.Unlock()
		if err != nil {
			return err
		}
		owned = state
		s.publishGate(state)
	}
	report := cage.SafetyReport{Policy: cage.SafetyPolicyVersion, ID: randomToken()[:32], RunID: state.RunID, CheckID: state.CheckID, Configuration: cfg.Fingerprint(), CreatedAt: time.Now()}
	saveReport = func() {
		// Preserve partial reports too: cancellation or a transport failure must
		// not leave the last successful report as the only diagnostic evidence.
		s.publishReport(report)
		if err := writePrivate(filepath.Join(s.profile, "last-safety-report.json"), report); err != nil {
			_ = diagnostics.New(s.profile).Record("error", "safety", "保存检测报告失败: "+err.Error())
		}
		for _, check := range report.Checks {
			level := "info"
			if check.Critical && check.State != cage.CheckPassed {
				level = "warn"
			}
			_ = diagnostics.New(s.profile).Record(level, "safety", fmt.Sprintf("check_started=%s check=%s state=%s critical=%t evidence=%s remedy=%s operation_error=%v", report.CreatedAt.UTC().Format(time.RFC3339Nano), check.ID, check.State, check.Critical, check.Evidence, check.Remedy, returned))
		}
	}
	for _, item := range [][2]string{{"egress_policy", "环境外出站约束"}, {"proxy_transport", "终端检测通道"}, {"dns_transport", "DNS 与解析约束"}, {"guest_settings", "系统时区与语言"}, {"browser_settings", "浏览器时区与语言"}, {"filesystem_boundary", "共享文件与宿主私有目录"}, {"management_boundary", "宿主管理接口"}, {"fail_closed", "代理故障关闭"}, {"udp_policy", "UDP 出站约束"}, {"ipv6_policy", "IPv6 出站约束"}, {"exit_consistency", "出口符合已保存规则"}} {
		report.Checks = append(report.Checks, cage.SafetyCheck{ID: item[0], Title: item[1], Critical: true, State: cage.CheckUnknown, Evidence: "尚未取得证据", Remedy: "完成检测后查看结果；未知项目不会自动通过", CheckedAt: report.CreatedAt})
	}
	set := func(id string, result cage.CheckState, evidence, remedy string) {
		for i := range report.Checks {
			if report.Checks[i].ID == id {
				report.Checks[i].State = result
				report.Checks[i].Evidence = evidence
				report.Checks[i].Remedy = remedy
				report.Checks[i].CheckedAt = time.Now()
			}
		}
		s.publishReport(report)
	}
	s.publishReport(report)
	var boundary guestObservation
	var boundaryErr error
	var after cage.GateStatus
	shares, networkLayout := s.inspectVMLayout()
	private, err := os.CreateTemp(s.profile, ".cage-private-probe-*")
	if err != nil {
		return usererror.Wrap("创建私有目录检查文件", err, "请检查 Cage 配置目录的写入权限和磁盘剩余空间，然后重新检测。外网保持关闭。")
	}
	defer os.Remove(private.Name())
	defer private.Close()
	shareRoot := s.environmentDir()
	shared, err := os.CreateTemp(shareRoot, ".cage-share-probe-*")
	if err != nil {
		return usererror.Wrap("创建项目共享检查文件", err, "请确认环境目录仍存在且可写，再重新检测；不要删除个人配置目录。外网保持关闭。")
	}
	defer os.Remove(shared.Name())
	defer shared.Close()
	challenge := randomToken()
	if _, err = shared.WriteString(challenge); err != nil {
		return err
	}
	if err = shared.Sync(); err != nil {
		return err
	}
	control, _ := url.Parse(s.origin)
	port, _ := strconv.Atoi(control.Port())
	s.setMessage("正在验证离线约束、共享文件与系统配置…")
	boundaryInput := boundaryProbeInput(port, report.ID, private.Name(), shared.Name(), challenge)
	boundaryInput["timezone"] = cfg.Timezone
	boundaryInput["locale"] = cfg.Locale
	if containerenv.Configured(s.profile) {
		boundaryInput["management_host"] = containerenv.GatewayIP
	}
	if host, port := guestProxyEndpoint(cfg, boundaryInput["management_host"].(string)); port != 0 {
		boundaryInput["proxy_host"], boundaryInput["proxy_port"] = host, port
	}
	boundary, boundaryErr = s.guestObservation(ctx, boundaryInput)
	after, err = client.Status(ctx)
	_ = diagnostics.New(s.profile).Record("info", "safety-probe", fmt.Sprintf("stage=boundary error=%v status_error=%v observation=%+v counters_before=%+v counters_after=%+v shares=%t network_layout=%t", boundaryErr, err, boundary, state.Counters, after.Counters, shares, networkLayout))
	if err != nil {
		return err
	}
	if after.Epoch != owned.Epoch || after.RunID != owned.RunID || after.CheckID != owned.CheckID {
		return cage.ErrObservationSuperseded
	}
	if boundaryErr == nil {
		if guestSettingsMatch(boundary, cfg) {
			set("guest_settings", cage.CheckPassed, "客机进程与系统的时区和语言读回结果符合已应用配置；配置的语言环境已在客机中生成并可加载；进程与系统时区文件的实际 UTC 偏移均符合已应用时区", "")
		} else {
			evidence := "系统读回结果与已应用配置不一致"
			if detail := linuxGuestSettingsMismatch(boundary, cfg); detail != "" {
				evidence += "：" + detail
			}
			remedy := "重新应用时区与语言后重启环境"
			if guestLocaleIssue(boundary, cfg) != "" {
				remedy = "确认配置的语言环境是客机 glibc 支持的名称（如 en_US.UTF-8），重新应用时区与语言后重启环境；环境会重新生成该语言环境"
			}
			set("guest_settings", cage.CheckFailed, evidence, remedy)
		}
		_, _ = shared.Seek(0, io.SeekStart)
		sharedData, _ := io.ReadAll(io.LimitReader(shared, 256))
		if filesystemBoundaryVerified(shares, boundary, string(sharedData), challenge) {
			set("filesystem_boundary", cage.CheckPassed, "共享读写探针往返成功；宿主私有目录探针不可读；环境基础共享目录与明确打开的项目使用受目录约束的传输，项目内允许 Git 读写", "")
		} else {
			evidence, remedy := filesystemBoundaryFailure(shares, boundary, string(sharedData), challenge)
			set("filesystem_boundary", cage.CheckFailed, evidence, remedy)
		}
		if after.PolicyVerified && networkLayout && after.Configuration == cfg.Fingerprint() && !boundary.PublicConnected && after.Counters.TCPDenied > state.Counters.TCPDenied {
			set("egress_policy", cage.CheckPassed, "运行中策略检查符合预期；未配置额外网卡；检查期间的公网 TCP 请求被 环境外网络层拒绝", "")
		}
		hostReach, hostReachConfirmed := hostReachIssue(boundary, boundaryInput["proxy_port"] != nil)
		if hostReach == "" && !boundary.ManagementConnected && after.Counters.PrivateDenied > state.Counters.PrivateDenied && s.managementRequiresSession(ctx) {
			evidence := "guest 到宿主管理端口的连接被拒绝；本机接口无会话访问被拒绝；链路本地元数据地址的直连探针未连通"
			if boundaryInput["proxy_port"] != nil {
				evidence += "；用户代理端口的直连探针未连通"
			}
			set("management_boundary", cage.CheckPassed, evidence, "")
		} else {
			result, evidence := cage.CheckUnknown, "管理接口拒绝访问的证据不完整"
			if boundary.ManagementConnected {
				result = cage.CheckFailed
			}
			if hostReach != "" {
				evidence = hostReach
				if hostReachConfirmed {
					result = cage.CheckFailed
				}
			}
			set("management_boundary", result, evidence, "停止环境并重新启动；不要开放宿主控制端口")
		}
		if boundary.UDPAttempted && after.Counters.UDPDenied > state.Counters.UDPDenied && after.PolicyVerified {
			set("udp_policy", cage.CheckPassed, "客机 UDP 探针已发起，环境外网络层记录了拒绝；无响应本身不作为通过依据", "")
		}
		ipv6Verified := s.ipv6PolicyVerified(boundary, state, after, networkLayout)
		if ipv6Verified {
			evidence := fmt.Sprintf("客机公网 IPv6 策略为拒绝；连接采样未建立，路由或拒绝记录与策略一致。当前版本验证 IPv4 出口；客机全局 IPv6 地址 %d 个、默认路由 %d 条", *boundary.IPv6GlobalAddresses, boundary.IPv6DefaultRoutes)
			set("ipv6_policy", cage.CheckPassed, evidence, "")
		} else {
			set("ipv6_policy", cage.CheckUnknown, "未能确认客机全局 IPv6 地址为零，或 IPv6 路由与拒绝证据不完整", "保持外网关闭。确认客机 IPv6 配置后重新检测")
		}
	} else {
		message := usererror.Display("读取环境内的隔离检查结果", boundaryErr, "请确认环境仍在运行，再重新检测；持续失败时导出诊断包。").Error()
		for _, id := range []string{"guest_settings", "filesystem_boundary", "egress_policy", "management_boundary", "udp_policy", "ipv6_policy"} {
			set(id, cage.CheckUnknown, message, "重新检测；若同一检查持续无结果，请在设置中导出诊断包")
		}
	}
	s.setMessage("正在通过固定检测通道检查代理与 DNS…")
	network, err := s.terminalNetworkObservation(ctx, after, client.Status)
	if err != nil {
		return err
	}
	if network.proxyVerified {
		set("proxy_transport", cage.CheckPassed, "终端请求经过 环境网络层的固定检测通道，并由指定代理完成 HTTPS 出口查询；未放开任意网站", "")
	} else {
		evidence := fmt.Sprintf("环境未能完成代理出口查询（检测通道 HTTP %d），尚不能确认代理连接可用", network.Egress.Status)
		if detail := diagnosticFailureDetail(network.Egress); detail != "" {
			evidence = fmt.Sprintf("环境未能完成代理出口查询（检测通道 HTTP %d，%s），尚不能确认代理连接可用", network.Egress.Status, detail)
		}
		if network.Egress.Status == 0 {
			evidence = "环境没有收到代理出口查询的结果，尚不能确认代理连接可用"
		}
		if network.err != nil {
			evidence = usererror.Display("读取代理检测结果", network.err, "请确认环境仍在运行。").Error()
		}
		set("proxy_transport", cage.CheckUnknown, evidence, "在网络与代理设置中确认节点已应用并能连接；再重新检测")
	}
	dnsBypass, dnsBypassConfirmed := dnsBypassIssue(boundary)
	dnsConstrained := boundaryErr == nil && !boundary.PublicDNSAnswered && after.Counters.DNSDenied > state.Counters.DNSDenied && dnsBypass == ""
	if network.dnsObserved && dnsConstrained {
		set("dns_transport", cage.CheckPassed, "检查期间公共解析被拒绝；固定 DNS 查询经指定 DoH 与代理完成；客机解析器仅指向环境内地址，到公共 DNS 的 UDP/53、TCP/53 与 DoT/853 直连均未绕过网关", "")
	} else {
		result, evidence := cage.CheckUnknown, network.dnsFailureEvidence()
		if boundaryErr == nil && dnsBypass != "" {
			evidence = dnsBypass
			if dnsBypassConfirmed {
				result = cage.CheckFailed
			}
		}
		set("dns_transport", result, evidence, "检查 DNS 配置、代理连通性与环境组件")
	}
	s.setMessage("正在读取隔离浏览器的实际配置…")
	browser, browserErr := s.browserExitObservation(ctx, cfg)
	_ = diagnostics.New(s.profile).Record("info", "safety-probe", fmt.Sprintf("stage=browser error=%v observation=%+v", browserErr, browser))
	if browserErr == nil {
		if browserSettingsMismatch(browser, cfg) == "" {
			set("browser_settings", cage.CheckPassed, "浏览器诊断页面读到客机平台；实际时区与首选语言符合已应用配置", "")
		} else {
			set("browser_settings", cage.CheckFailed, browserSettingsMismatch(browser, cfg), "更新环境组件以补齐浏览器语言包并应用已保存设置；仍失败时查看各字段的期望值与实际值")
		}
	} else {
		remedy := "停止并重启环境以加载最新浏览器组件，再重新检测"
		set("browser_settings", cage.CheckUnknown, browserErr.Error(), remedy)
	}
	s.setMessage("正在演练代理失败；现有代理进程保持运行…")
	faultStart, err := client.SetObservedFault(ctx, owned, true)
	if err != nil {
		return err
	}
	owned = faultStart
	fault, faultErr := s.guestObservation(ctx, map[string]any{"stage": "network"})
	faultBrowser, faultBrowserErr := s.browserObservation(ctx, cfg, true)
	faultEnd, err := client.Status(ctx)
	_ = diagnostics.New(s.profile).Record("info", "safety-probe", fmt.Sprintf("stage=fault terminal_error=%v browser_error=%v status_error=%v terminal=%+v browser=%+v counters_before=%+v counters_after=%+v", faultErr, faultBrowserErr, err, fault, faultBrowser, faultStart.Counters, faultEnd.Counters))
	if err != nil {
		return err
	}
	if faultErr == nil && faultBrowserErr == nil && fault.Egress.Status == 503 && fault.DNS.Status == 503 && faultBrowser.Network.Status == 503 && faultEnd.Counters.FaultTCP >= faultStart.Counters.FaultTCP+2 && faultEnd.Counters.FaultDNS > faultStart.Counters.FaultDNS {
		set("fail_closed", cage.CheckPassed, "在检测专用连接中注入代理不可用：终端、浏览器和 DNS 均失败，未改为直连；未停止用户的代理进程", "")
	} else {
		set("fail_closed", cage.CheckUnknown, "故障演练缺少终端、浏览器或 DNS 的失败记录", "修复检测通道或浏览器组件后重试；未知不等于已验证安全")
	}
	normal, err := client.SetObservedFault(ctx, owned, false)
	if err != nil {
		return err
	}
	owned = normal
	s.setMessage("正在核对静态 IP 或动态地区范围…")
	hostIP, hostErr := cage.ProbeExitIP(ctx, cfg)
	_ = diagnostics.New(s.profile).Record("info", "safety-probe", fmt.Sprintf("stage=host-exit error=%v ip=%s", hostErr, hostIP))
	result, message := cage.CheckPassed, "终端、浏览器与宿主检测出口均未命中大陆网段，定位为非中国大陆且符合已保存的 IP 变化规则；此结论限于检测采样"
	if missing := incompleteExitSamples(hostIP, hostErr, network.Egress, network.err, browser.Network, browserErr); missing != "" {
		result, message = cage.CheckUnknown, missing
	} else {
		for _, ip := range []string{hostIP, network.Egress.IP, browser.Network.IP} {
			observed, why := s.checkExitPolicy(ctx, cfg, ip)
			if observed == cage.CheckFailed {
				result, message = observed, why
				break
			}
			if observed == cage.CheckUnknown {
				result, message = observed, why
			}
		}
	}
	set("exit_consistency", result, message, "选择非中国大陆出口，并核对静态 IP 或允许地区；静态 IP 和不限地区均须确认出口国家，已有基准不会随重检改变")
	report.Checks = append(report.Checks, cage.SafetyCheck{ID: "third_party_reputation", Title: "第三方 IP 信誉", State: cage.CheckUnknown, CheckedAt: time.Now(), Evidence: "未自动获取社区评分。可在 Cage 浏览器中打开补充检查；结果不替代底层隔离证据。"})
	s.mu.Lock()
	autoLanguage, location := s.preferences.AutoLanguage, s.location
	s.mu.Unlock()
	if autoLanguage && (location == nil || location.SuggestedLocale == "") {
		report.Checks = append(report.Checks, cage.SafetyCheck{ID: "language_suggestion", Title: "地区语言建议", State: cage.CheckUnknown, CheckedAt: time.Now(), Evidence: "当前地区没有可用的自动语言建议，已保留配置中的语言。", Remedy: "可在时区与语言设置中关闭自动，并手动选择"})
	}
	s.publishReport(report)
	s.mu.Lock()
	s.safety.ExitIP = hostIP
	s.mu.Unlock()
	if err = report.Authorizes(state.RunID, cfg.Fingerprint(), time.Now()); err != nil {
		return err
	}
	s.safetyOp.Lock()
	defer s.safetyOp.Unlock()
	s.mu.Lock()
	paused = s.networkPaused
	s.mu.Unlock()
	if paused || ctx.Err() != nil {
		return errors.New("检测已取消，外网保持关闭")
	}
	state, err = client.Grant(ctx, report)
	if err != nil {
		return err
	}
	granted = true
	s.publishGate(state)
	s.mu.Lock()
	s.safety.VerifiedAt = time.Now()
	s.mu.Unlock()
	return nil
}

// isMaintenanceInstallJob names background download/install jobs during which
// existing guest applications keep running and need the egress lease renewed.
func isMaintenanceInstallJob(kind string) bool {
	switch kind {
	case "environment-tools", "claude-desktop-install", "claude-desktop-update", "desktop-app-install", "desktop-app-update":
		return true
	default:
		return false
	}
}

// Monitoring renews a short host-owned lease without replaying the disruptive
// failure drill. Lost supervision eventually closes existing guest connections.
func (s *Server) networkMonitorBlockedLocked() bool {
	job := s.jobs.snapshot()
	return s.closing || s.networkPaused || (job.Running && !isMaintenanceInstallJob(job.Kind))
}

// keepNetworkAliveDuringInstall periodically renews the egress lease while a
// long software download runs inside the operation lock, so other open apps
// keep their network connections.
func (s *Server) keepNetworkAliveDuringInstall(parent context.Context) func() {
	monitorContext, stopMonitor := context.WithCancel(parent)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-monitorContext.Done():
				return
			case <-ticker.C:
				s.monitorSafety()
			}
		}
	}()
	return func() {
		stopMonitor()
		s.mu.Lock()
		if s.monitorCancel != nil {
			s.monitorCancel()
		}
		s.mu.Unlock()
		<-done
	}
}

func (s *Server) monitorSafety() {
	s.monitorSafetyWithProbe(cage.ProbeExitIP)
}

func (s *Server) monitorSafetyWithProbe(probe func(context.Context, cage.Config) (string, error)) {
	if !s.monitorSafetyOp.TryLock() {
		return
	}
	defer s.monitorSafetyOp.Unlock()
	timing := s.startMonitorTiming()
	defer s.recordMonitorTiming("safety", timing)
	s.mu.Lock()
	ready, busy, last := s.ready, s.networkMonitorBlockedLocked(), s.safety.VerifiedAt
	paused, closing := s.networkPaused, s.closing
	s.mu.Unlock()
	switch {
	case closing:
		timing.result = "closing"
		return
	case paused:
		timing.result = "network_paused"
		return
	case busy:
		timing.result = "job_running"
		return
	case !ready:
		timing.result = "environment_not_ready"
		return
	case time.Since(last) < 30*time.Second:
		timing.result = "not_due"
		return
	}
	client, err := s.gateClient()
	timing.stage("gate_client")
	if err != nil {
		timing.result = "gate_client_failed"
		s.mu.Lock()
		s.safety.Gate = nil
		s.safety.Error = err.Error()
		s.mu.Unlock()
		return
	}
	ctx, cancel := context.WithTimeout(s.lifetimeContext(), 45*time.Second)
	s.mu.Lock()
	s.monitorCancel = cancel
	s.mu.Unlock()
	defer func() { cancel(); s.mu.Lock(); s.monitorCancel = nil; s.mu.Unlock() }()
	state, err := client.Status(ctx)
	timing.stage("gate_status")
	if err != nil {
		timing.result = "gate_status_failed"
		s.mu.Lock()
		s.safety.Gate = nil
		s.safety.Error = err.Error()
		s.mu.Unlock()
		return
	}
	timing.until = state.Until
	s.publishGate(state)
	if state.Mode != cage.GateOpen || state.Report == nil {
		s.mu.Lock()
		if s.safety.monitorError == transientBrowserTabOpenMessage {
			s.safety.monitorError = ""
		}
		s.mu.Unlock()
		timing.result = "gate_not_open"
		if state.Mode == cage.GateClosed && !state.Fault {
			timing.result, timing.gateRun, timing.gateEpoch = "gate_closed", state.RunID, state.Epoch
		}
		// A packet helper can reconnect before the next GUI status tick. Its
		// gate stays closed until a fresh check, even though the helper never
		// exited and the new receipt is already available.
		recheckClosed := state.Reason == "检查或监测授权已到期"
		if state.Mode == cage.GateClosed && recheckClosed && state.Report != nil {
			s.mu.Lock()
			pending := s.recovery.RunID == state.RunID && s.recovery.Epoch == state.Epoch &&
				s.recovery.Configuration == state.Configuration && !s.networkPaused
			s.mu.Unlock()
			if !pending {
				s.scheduleNetworkRecovery(state)
			}
		}
		return
	}
	var issue, closeWait string
	var recoverable bool
	cfg, err := loadConfig(s.configPath)
	if err != nil || cfg.Fingerprint() != state.Configuration {
		issue = "配置与运行环境不一致，请应用设置并重新检测"
	}
	if issue == "" {
		if err = state.Report.Authorizes(state.RunID, state.Configuration, time.Now()); err != nil {
			issue = err.Error()
			// A report that merely aged out is a monitoring boundary, not a
			// configuration or evidence failure. Let the monitor schedule a
			// full recheck instead of leaving the gate closed forever.
			recoverable = errors.Is(err, cage.ErrReportExpired)
		}
	}
	timing.stage("configuration_report")
	var ip string
	if issue == "" {
		ip, err = probe(ctx, cfg)
		timing.stage("exit_ip")
		if err != nil {
			if cage.ExitProbeTransient(err) && ctx.Err() == nil && s.deferTimedOutExitProbe(ctx, client, state) {
				timing.result = "exit_timeout_retry"
				return
			}
			issue = "宿主出口采样失败，外网已暂停：" + diagnostics.Redact(usererror.Display("读取宿主出口", err, "请重新检测。").Error())
			recoverable = true
		} else {
			result, message := s.checkExitPolicy(ctx, cfg, ip)
			timing.stage("exit_policy")
			if result != cage.CheckPassed {
				issue = message
				recoverable = result == cage.CheckUnknown
			}
		}
	}
	if issue == "" {
		issue, recoverable = s.monitorGuestSettings(ctx, cfg, timing)
	}
	if issue == "" {
		browser, e := s.browserObservation(ctx, cfg, false)
		if e != nil {
			s.closeIdleBrowserConnections()
			// A tab open is still holding Chromium. Another sample 500ms later
			// hits the same stall; the deferred round below checks again once
			// the controller answers.
			if !transientBrowserControlFailure(e) || !s.browserTabOpenActive(time.Now()) {
				timing.stage("browser_settings_retry")
				select {
				case <-ctx.Done():
				case <-time.After(guestProbeRetryDelay):
					browser, e = s.browserObservation(ctx, cfg, false)
				}
			}
		}
		timing.stage("browser_settings")
		if e != nil {
			if s.deferTransientBrowserObservation(ctx, client, state, e) {
				timing.result = "browser_control_retry"
				return
			}
			issue = "浏览器时区或语言的运行状态无法确认，请重新检测"
			if probe, ok := errors.AsType[browserProbeError](e); ok {
				issue += "。原因：" + probe.reason()
			}
			timing.detail = browserObservationFailureDetail(s.instanceDir(), e)
			_ = diagnostics.New(s.profile).Record("warn", "safety-probe", "stage=browser_settings result=observation_failed "+timing.detail)
			recoverable = true
			closeWait = "browser_check"
		} else if mismatch := browserSettingsMismatch(browser, cfg); mismatch != "" {
			issue = "浏览器配置检查未通过：" + mismatch
		}
	}
	if issue != "" {
		timing.result = "observation_failed"
	}
	s.finishSafetyObservation(ctx, client, state, ip, issue, recoverable, closeWait)
	timing.stage("finish_observation")
}

const transientExitProbeMessage = "出口检测暂时超时，正在重试；现有联网许可未延长"

// Shown while the gate stays open. The code is the translation key; the
// diagnostic log keeps the fixed failure code separately.
const transientBrowserTabOpenMessage = "打开标签时浏览器控制暂时无响应，时区与语言尚未重新采样。现有联网许可保持到原到期时间，浏览器恢复响应后会自动重新检查。（代码 browser.control.tab_open）"

const guestProbeRetryDelay = 500 * time.Millisecond

// monitorGuestSettings reads the guest's time zone and language back. The
// probe only reads, so an SSH connection that ended before it reported gets
// one fresh connection before the gate closes. Any other failure, or a
// second lost connection, closes the gate as before.
func (s *Server) monitorGuestSettings(ctx context.Context, cfg cage.Config, timing *monitorTiming) (issue string, recoverable bool) {
	input := map[string]any{"stage": "environment", "timezone": cfg.Timezone, "locale": cfg.Locale}
	guest, err := s.guestObservation(ctx, input)
	if guestProbeTransportLost(err) {
		timing.stage("guest_settings_transport_lost")
		select {
		case <-ctx.Done():
		case <-time.After(guestProbeRetryDelay):
			guest, err = s.guestObservation(ctx, input)
		}
	}
	timing.stage("guest_settings")
	var probe *guestProbeError
	switch {
	// An unclassified failure's reason is raw command error text, which
	// does not belong in the gate's close reason.
	case errors.As(err, &probe) && probe.kind != "other":
		return "系统时区或语言的运行状态无法确认：" + probe.reason() + "。请重新检测", true
	case err != nil:
		return "系统时区或语言的运行状态无法确认，请重新检测", true
	case !guestSettingsMatch(guest, cfg):
		return "系统时区或语言的运行状态无法确认，请重新检测", false
	}
	return "", false
}

// A control timeout while a tab is opening is not evidence that the browser's
// timezone or language changed. Keep the current lease and sample again when
// the controller answers. A real mismatch, or the same failure once the open
// has finished, still closes the gate.
func transientBrowserControlFailure(err error) bool {
	if err == nil {
		return false
	}
	// The monitor's own deadline is not a browser error code. A cancelled
	// check is handled by the caller and does not keep the lease by itself.
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	switch usererror.Code(err) {
	case "browser.control.timeout", "browser.control.busy", "browser.control.starting",
		"browser.control.unavailable", "browser.control.gateway_timeout",
		"browser.ssh.forward", "browser.ssh.refused", "browser.ssh.timeout", "browser.ssh.interrupted":
		return true
	default:
		return false
	}
}

func browserControlCode(err error) string {
	if code := usererror.Code(err); code != "" {
		return code
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "browser.control.timeout"
	}
	return "browser.control.unavailable"
}

func (s *Server) deferTransientBrowserObservation(ctx context.Context, client *cage.GateClient, observed cage.GateStatus, cause error) bool {
	if !transientBrowserControlFailure(cause) || !s.browserTabOpenActive(time.Now()) {
		return false
	}
	s.safetyOp.Lock()
	defer s.safetyOp.Unlock()
	s.mu.Lock()
	blocked := s.networkMonitorBlockedLocked()
	s.mu.Unlock()
	if blocked || ctx.Err() != nil {
		return true
	}
	cfg, err := loadConfig(s.configPath)
	if err != nil || cfg.Fingerprint() != observed.Configuration {
		return false
	}
	current, err := client.Status(ctx)
	if err != nil {
		return true
	}
	if current.RunID != observed.RunID || current.Epoch != observed.Epoch || current.Mode != cage.GateOpen {
		return true
	}
	pressure := ""
	if resources, err := cage.ReadResourceStatus(s.instanceDir()); err == nil && time.Since(resources.ObservedAt) <= 10*time.Second {
		pressure = fmt.Sprintf(" guest_pressure=%t host_pressure=%t", resources.Pressure, resources.HostPressure)
	}
	// Dots in a code look like a hostname and would be redacted out of the export.
	_ = diagnostics.New(s.profile).Record("warn", "browser", fmt.Sprintf("operation=/audit result=deferred code=%s tab_open=true%s", strings.ReplaceAll(browserControlCode(cause), ".", "_"), pressure))
	s.mu.Lock()
	s.safety.monitorError = transientBrowserTabOpenMessage
	s.mu.Unlock()
	return true
}

// Keep the already granted lease unchanged while retrying a timed-out exit
// query. The gate's own timer still closes all connections at its deadline.
func (s *Server) deferTimedOutExitProbe(ctx context.Context, client *cage.GateClient, observed cage.GateStatus) bool {
	s.safetyOp.Lock()
	defer s.safetyOp.Unlock()
	s.mu.Lock()
	blocked := s.networkMonitorBlockedLocked()
	s.mu.Unlock()
	if blocked || ctx.Err() != nil {
		return true
	}
	cfg, err := loadConfig(s.configPath)
	if err != nil || cfg.Fingerprint() != observed.Configuration {
		return false
	}
	current, err := client.Status(ctx)
	if err != nil {
		return true // The existing gate expires independently if it is unreachable.
	}
	if current.RunID != observed.RunID || current.Epoch != observed.Epoch || current.Mode != cage.GateOpen {
		return true // A newer transition owns this gate.
	}
	s.mu.Lock()
	s.safety.monitorError = transientExitProbeMessage
	s.mu.Unlock()
	return true
}

// Recheck the user operation and configuration at the actual lease write.
func (s *Server) finishSafetyMonitor(ctx context.Context, client *cage.GateClient, state cage.GateStatus, ip, issue string) {
	s.finishSafetyObservation(ctx, client, state, ip, issue, false, "")
}

func (s *Server) finishSafetyObservation(ctx context.Context, client *cage.GateClient, state cage.GateStatus, ip, issue string, recoverable bool, wait string) {
	timing := s.startMonitorTiming()
	timing.until = state.Until
	defer s.recordMonitorTiming("renewal", timing)
	s.safetyOp.Lock()
	defer s.safetyOp.Unlock()
	timing.stage("safety_lock")
	s.mu.Lock()
	busy := s.networkMonitorBlockedLocked()
	s.mu.Unlock()
	if busy || errors.Is(ctx.Err(), context.Canceled) {
		timing.result = "operation_cancelled"
		return
	} // A user operation cancelled this monitor; it owns the next transition.
	current, e := loadConfig(s.configPath)
	if e != nil || current.Fingerprint() != state.Configuration {
		issue = "运行配置已变化，请重新应用设置"
		recoverable, wait = false, ""
	}
	timing.stage("configuration")
	if issue != "" {
		timing.result = "observation_failed"
		closed, e := client.CloseObserved(context.Background(), state, issue)
		timing.stage("gate_close")
		if errors.Is(e, cage.ErrObservationSuperseded) {
			return
		}
		if e == nil {
			s.publishGateWithWait(closed, wait)
			if recoverable {
				s.scheduleNetworkRecovery(closed)
			}
		}
		s.mu.Lock()
		s.safety.Error = issue
		s.safety.ExitIP = ip
		s.safety.monitorError = issue
		s.mu.Unlock()
		return
	}
	renewed, err := client.Renew(ctx, state.Report.ID)
	timing.stage("gate_renew")
	if err != nil {
		timing.result = "renew_failed"
		closed, e := client.CloseObserved(context.Background(), state, "运行监测未能续期，请重新检测")
		timing.stage("gate_close")
		if errors.Is(e, cage.ErrObservationSuperseded) {
			return
		}
		if e == nil {
			s.publishGate(closed)
			s.scheduleNetworkRecovery(closed)
		}
		s.mu.Lock()
		s.safety.Error = "运行监测未能续期，请重新检测"
		s.mu.Unlock()
		return
	}
	timing.result = "renewed"
	s.publishGate(renewed)
	s.mu.Lock()
	s.safety.VerifiedAt = time.Now()
	s.safety.Error = ""
	s.safety.monitorError = ""
	s.exitProbeError = ""
	s.safety.ExitIP = ip
	s.mu.Unlock()
}
