package cage

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
	"github.com/Lee-xeo/Claude-Cage/internal/usererror"
	"github.com/miekg/dns"
)

//go:embed browser-check.html
var browserCheckPage []byte

// ProbeExitIP sends a fixed request through the configured proxy. It does not
// include user headers, credentials, a report or arbitrary guest data.
func ProbeExitIP(ctx context.Context, cfg Config) (string, error) {
	e, err := NewEgress(cfg)
	if err != nil {
		return "", err
	}
	return probeExitIP(context.WithValue(ctx, selectedRouteProbe{}, true), e, exitProbeReachabilityURL)
}

// selectedRouteProbe marks a probe through the applied route, whose hops are
// the ones the core log consumer maps REALITY failures to.
type selectedRouteProbe struct{}

// exitProbeService is a fixed public IPv4 echo endpoint. Each one is reached
// only through the selected proxy, so any of them measures the same egress.
type exitProbeService struct {
	id, name, endpoint string
	// trace marks Cloudflare's key=value trace format, which carries the
	// client address on a single "ip=" line.
	trace bool
}

// The proxy resolves the names remotely. IPv4-only endpoints measure the same
// address family as the guest policy even when the proxy is dual-stack; the
// trace endpoint is an IPv4 literal, so its "ip=" line is the IPv4 exit.
// Services span distinct networks and operators (Cloudflare, AWS, Akamai,
// IPv4 literal, ipify, GeoJS) so blocking or throttling one provider does not
// prevent exit sampling.
var exitProbeServices = []exitProbeService{
	{id: "icanhazip", name: "主检测服务", endpoint: "https://ipv4.icanhazip.com/"},
	{id: "amazonaws", name: "AWS 备用服务", endpoint: "https://checkip.amazonaws.com/"},
	{id: "akamai", name: "Akamai 备用服务", endpoint: "https://whatismyip.akamai.com/"},
	{id: "cftrace", name: "IP 直连检测服务", endpoint: "https://1.1.1.1/cdn-cgi/trace", trace: true},
	{id: "ipify", name: "ipify 备用服务", endpoint: "https://api.ipify.org/"},
	{id: "geojs", name: "GeoJS 备用服务", endpoint: "https://ipv4.geojs.io/v1/ip"},
}

// exitProbeReachabilityURL is the fixed target of the node latency test. It is
// requested only after every exit service timed out, to tell a node that
// cannot reach the internet from one whose exit blocks the echo services; its
// response never supplies an exit IP.
const exitProbeReachabilityURL = "https://www.gstatic.com/generate_204"

// The exit check accepts only a public IPv4 address. A node whose exit
// cannot reach IPv4 destinations ends each request the same way as a
// handshake problem, with an EOF, so the advice for an EOF names that
// requirement beside the handshake and node causes instead of picking one.
const exitProbeIPv4Hint = "出口检测只接受公网 IPv4，节点出口只能访问 IPv6 地址时也可能这样中断，可先向代理服务商确认节点提供 IPv4 出口"

const (
	// exitProbeRequestTimeout bounds each individual echo service attempt.
	// 7s accommodates higher-RTT residential proxy chains while keeping
	// worst-case all-timeout (5*1s stagger + 7s = 12s) comfortably under
	// diagnosticProbeTimeout (14s).
	exitProbeRequestTimeout = 7 * time.Second
	// A slow service does not hold back the next one. Each service starts when
	// every earlier one has failed or after this delay, whichever comes first.
	// Worst-case all-timeout duration across exitProbeServices stays under
	// diagnosticProbeTimeout so guest/browser probes receive a 503 instead of
	// timing out without a status.
	exitProbeStagger = time.Second
	// diagnosticProbeTimeout bounds one synthetic guest/browser diagnostic probe.
	diagnosticProbeTimeout = 14 * time.Second
)

// An empty reachability URL skips the follow-up request after a timeout.
func probeExitIP(ctx context.Context, e *Egress, reachability string) (string, error) {
	transport := &http.Transport{Proxy: nil, DialContext: e.DialContext, DisableKeepAlives: true}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: exitProbeRequestTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("probe redirect refused") }}
	return probeExitIPServices(ctx, client, exitProbeServices, exitProbeStagger, reachability)
}

var (
	// ErrProxyConnectFailed reports that every exit probe failed while connecting
	// through the configured proxy (before TLS or HTTP response).
	ErrProxyConnectFailed = errors.New("proxy connect failed")
	// ErrTLSHandshakeFailed reports that every exit probe failed during TLS
	// handshake after connecting through the configured proxy (for example EOF
	// or timeout caused by large ClientHello packets on some proxy chains).
	ErrTLSHandshakeFailed = errors.New("tls handshake failed")
	// ErrExitProbeTimeout reports that every exit probe timed out waiting for a
	// live exit IP measurement.
	ErrExitProbeTimeout = errors.New("exit probe timed out")
	errNodeProbeTimeout = errors.New("node dial and all exit probes timed out")
	// ErrExitProbeBlocked reports that every exit probe timed out while the
	// same proxy reached the fixed reachability target, so the exit most
	// likely blocks the echo services rather than the node being down.
	ErrExitProbeBlocked = errors.New("exit probe services blocked by the proxy exit")
	// ErrRealityAuthFailed reports that the managed proxy core logged a failed
	// REALITY handshake with a proxy server while the exit probe ran.
	ErrRealityAuthFailed = errors.New("proxy REALITY authentication failed")
	// The remaining steps at which the managed proxy core logged that it
	// could not reach a node while the exit probe ran; reaching the node's
	// port is ErrProxyConnectFailed.
	ErrProxyBindFailed      = errors.New("proxy could not leave through its network interface")
	ErrProxyResolveFailed   = errors.New("proxy node address not resolved")
	ErrProxyHandshakeFailed = errors.New("proxy node did not accept the handshake")
	// ErrInterfaceDialRefused reports that Windows refused the managed proxy
	// core's own connection to a proxy server (WSAEADDRNOTAVAIL) while the
	// exit probe ran, so no request left the host.
	ErrInterfaceDialRefused = errors.New("proxy core dial refused by the host interface")
)

// ExitProbeTransient reports whether an exit probe failed only because every
// request timed out, with nothing but timeouts in the core's dial log
// meanwhile. The live monitor may take such a sample again within the network
// lease it already holds. Every other failure, such as a node that refused,
// failed authentication or closed the connection, is definite: the gate
// closes at once. Each return in probeExitIPServices that reports a timeout
// must keep this true; nothing else may.
func ExitProbeTransient(err error) bool {
	return errors.Is(err, ErrExitProbeTimeout) || errors.Is(err, errNodeProbeTimeout)
}

type exitProbeStageTiming struct {
	stage      string
	dialMS     int64
	tlsMS      int64
	ttfbMS     int64
	proxyError bool
	tlsError   bool
}

type exitProbeResult struct {
	index    int
	ip       string
	err      error
	duration time.Duration
	timing   exitProbeStageTiming
}

// probeExitIPServices returns the first valid public IPv4 reported by any
// service. Every request uses the same proxied client; no result is accepted
// unless it passes the same validation, so a fallback never widens the check.
func probeExitIPServices(ctx context.Context, client *http.Client, services []exitProbeService, stagger time.Duration, reachability string) (string, error) {
	probeStarted := time.Now()
	requestCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	results := make(chan exitProbeResult, len(services))
	start := func(index int) {
		go func() {
			started := time.Now()
			ip, timing, err := queryExitIPServiceTimed(requestCtx, client, services[index])
			results <- exitProbeResult{index: index, ip: ip, err: err, duration: time.Since(started), timing: timing}
		}()
	}
	failures := make([]string, len(services))
	allTimedOut := true
	allProxyConnectFailed := true
	allTLSHandshakeFailed := true
	allSchemeMismatch := true
	allHandshakeInterruptions := true
	allHandshakeUnanswered := true
	started, pending := 1, 1
	start(0)
	timer := time.NewTimer(stagger)
	defer timer.Stop()
	for pending > 0 {
		var result exitProbeResult
		select {
		case result = <-results:
		case <-timer.C:
			if started < len(services) && ctx.Err() == nil {
				start(started)
				started, pending = started+1, pending+1
				timer.Reset(stagger)
			}
			continue
		case <-ctx.Done():
			// Wait for started requests so diagnostics stay complete; their
			// shared context is already canceled.
			cancel()
			result = <-results
		}
		pending--
		if result.err == nil {
			return result.ip, nil
		}
		service := services[result.index]
		// Fixed service IDs survive URL redaction in exported diagnostics.
		diagnostics.Log("warn", "exit-probe", fmt.Sprintf("service=%s stage=%s dial_ms=%d tls_ms=%d ttfb_ms=%d duration_ms=%d error=%v cause=%v", service.id, result.timing.stage, result.timing.dialMS, result.timing.tlsMS, result.timing.ttfbMS, result.duration.Milliseconds(), result.err, errors.Unwrap(result.err)))
		failures[result.index] = service.name + "：" + result.err.Error()
		var networkError net.Error
		timedOut := errors.Is(result.err, context.DeadlineExceeded) || (errors.As(result.err, &networkError) && networkError.Timeout())
		if !timedOut {
			allTimedOut = false
		}
		if !result.timing.proxyError {
			allProxyConnectFailed = false
		}
		interrupted := result.timing.tlsError && connectionInterrupted(result.err)
		if !interrupted {
			allHandshakeInterruptions = false
		}
		if !interrupted && !(result.timing.tlsError && timedOut) {
			allHandshakeUnanswered = false
		}
		if !result.timing.tlsError {
			allTLSHandshakeFailed = false
		}
		if !errors.Is(result.err, http.ErrSchemeMismatch) {
			allSchemeMismatch = false
		}
		if pending == 0 && started < len(services) && ctx.Err() == nil {
			start(started)
			started, pending = started+1, pending+1
			timer.Reset(stagger)
		}
	}
	var reported []string
	for _, failure := range failures {
		if failure != "" {
			reported = append(reported, failure)
		}
	}
	if ctx.Err() != nil {
		return "", usererror.Wrap("通过所选代理查询出口 IP", ctx.Err(), "外网保持关闭。")
	}
	failure, onlyCoreTimeouts := coreDialFailure(probeStarted)
	if failure != nil && allHandshakeUnanswered {
		// The core never reached the node, so the tunnel carried nothing to a
		// target site: the timeout or EOF each service saw in its handshake is
		// a consequence, and what they suggest would not help. The core log is
		// shared with other traffic, so it never explains a request that got
		// an answer, a certificate or another error of its own.
		if selected, _ := ctx.Value(selectedRouteProbe{}).(bool); !selected {
			failure.Hop = ""
		}
		return "", dialFailureError(failure, reported, "外网保持关闭。", allTimedOut && onlyCoreTimeouts)
	}
	if allSchemeMismatch {
		// A plain HTTP answer proves the node is reachable, so the
		// connectivity check and the ClientHello hints would not help. Trojan
		// and similar servers hand unauthenticated or unparsable streams to a
		// fallback web server, which produces exactly this answer.
		return "", usererror.New("通过所选代理建立 TLS 连接", strings.Join(reported, "；"), "节点没有按代理协议转发请求，而是直接返回了网页响应，常见于节点的密码、协议、端口或传输设置与服务端不一致，或代理核心与该节点不兼容；请核对节点配置后重新导入并应用，或切换代理节点；外网保持关闭。", errors.Join(ErrTLSHandshakeFailed, http.ErrSchemeMismatch))
	}
	if allHandshakeInterruptions && coreInterfaceDialRefused(probeStarted) {
		// The core log is shared with concurrent requests. Its refusal can
		// explain an interrupted handshake, but never a response, timeout,
		// certificate failure or another specific error from this probe.
		return "", interfaceDialRefusedError(reported)
	}
	if allTLSHandshakeFailed && !allTimedOut {
		// The bundled core grants a SOCKS5 CONNECT before it dials the node,
		// so a refused, unauthenticated or unroutable node also ends here as
		// an EOF in the handshake. Only a proxy that reaches the plain
		// connectivity address has a handshake problem.
		if reachability != "" && ctx.Err() == nil {
			if reached, _ := proxyReaches(ctx, client, reachability); !reached {
				if diagnostics.Default() != nil && failure == nil {
					// The core logs every node it cannot reach, and it logged
					// none during this probe: the node most likely took the
					// connection and closed it without carrying anything.
					return "", usererror.Coded("node.forward.closed", "经代理节点转发请求", strings.Join(reported, "；"), "连通性检查地址同样没有应答，而代理核心没有记录到连接节点失败：节点很可能接受了连接，却没有转发数据。常见于节点的密码、UUID、加密方式或传输设置与服务端不一致，或服务商已停用该节点；REALITY 节点缺少 client-fingerprint，或 client-fingerprint、public-key、short-id 与服务端不一致时也会这样，可在节点 YAML 中添加 client-fingerprint: chrome 并核对 REALITY 参数。请更新订阅或核对节点配置后重新导入并应用，或切换节点。"+exitProbeIPv4Hint+"；外网保持关闭。", ErrProxyConnectFailed)
				}
				return "", usererror.New("代理节点无法连通", strings.Join(reported, "；"), "通过所选代理访问连通性检查地址也未成功，节点可能无法连通；请检查节点地址、端口、账号密码以及本机到节点的网络，或切换节点；"+exitProbeIPv4Hint+"；外网保持关闭。", ErrProxyConnectFailed)
			}
		}
		return "", usererror.New("TLS 握手失败", strings.Join(reported, "；"), "所选代理链路在 TLS 握手阶段中断（如返回 EOF）。"+exitProbeIPv4Hint+"；确认支持 IPv4 后，可尝试在“设置 → 网络与代理”开启“TLS ClientHello 分段传输兼容模式”；若使用未设置 client-fingerprint 的 VMess/VLESS/Trojan 等 TLS/gRPC 节点，也可尝试在节点 YAML 中添加 client-fingerprint: safari 或 firefox 后重新导入并应用，或切换代理节点；外网保持关闭。", ErrTLSHandshakeFailed)
	}
	if allTimedOut {
		title := "实时出口采样超时"
		next := "实时出口采样超时，请稍后重试或切换更稳定的代理节点；外网保持关闭。"
		cause := errors.Join(ErrExitProbeTimeout, context.DeadlineExceeded)
		if allTLSHandshakeFailed {
			title = "TLS 握手超时"
			next = "所选代理链路在 TLS 握手阶段超时，可尝试在“设置 → 网络与代理”开启“TLS ClientHello 分段传输兼容模式”；若使用未设置 client-fingerprint 的 VMess/VLESS/Trojan 等 TLS/gRPC 节点，也可尝试在节点 YAML 中添加 client-fingerprint: safari 或 firefox 后重新导入并应用，或切换代理节点；外网保持关闭。"
			cause = errors.Join(ErrTLSHandshakeFailed, cause)
		}
		if reachability != "" && ctx.Err() == nil {
			// Through the bundled core a SOCKS5 CONNECT is granted before the
			// node is dialed, so an unreachable node and an exit that blocks
			// the echo services both end as response timeouts.
			switch reached, timedOut := proxyReaches(ctx, client, reachability); {
			case reached:
				title = "实时出口采样超时"
				next = "所选代理可以访问连通性检查地址，但出口 IP 检测服务均无响应，可能被节点出口按域名屏蔽；请更换节点，或请代理服务商放行 ipv4.icanhazip.com、checkip.amazonaws.com、whatismyip.akamai.com、1.1.1.1、api.ipify.org 或 ipv4.geojs.io 中的任一地址；外网保持关闭。"
				cause = errors.Join(ErrExitProbeBlocked, cause)
			case timedOut:
				next = "通过所选代理访问连通性检查地址同样超时，节点可能无法连通；请检查节点地址、端口、账号密码以及本机到节点的网络，或切换节点；若节点使用 TLS/gRPC 且未设置 client-fingerprint（如 VMess+gRPC+TLS），可尝试在节点 YAML 中添加 client-fingerprint: safari 或 firefox 后重新导入并应用，或尝试在“设置 → 网络与代理”开启“TLS ClientHello 分段传输兼容模式”；外网保持关闭。"
			}
		}
		return "", usererror.New(title, strings.Join(reported, "；"), next, cause)
	}
	if allProxyConnectFailed {
		return "", usererror.New("代理连接失败", strings.Join(reported, "；"), "未能通过所选代理建立连接，请检查代理核心与节点状态；外网保持关闭。", ErrProxyConnectFailed)
	}
	return "", errors.New("通过所选代理查询出口 IP 失败：" + strings.Join(reported, "；") + "。未能确认出口时，外网保持关闭。")
}

// coreDialFailure returns why the managed proxy core could not reach a node
// since the probe started: the failure it logged most often, the earliest one
// among equals, and its hop when every record of it names the same one. It
// names a domain server only when every record of it does.
// onlyTimeouts requires every classified failure in that window to be a timeout.
func coreDialFailure(since time.Time) (failure *managedproxy.DialFailure, onlyTimeouts bool) {
	store := diagnostics.Default()
	if store == nil {
		return nil, false
	}
	events, err := store.EventsSince(since, "proxy")
	if err != nil {
		return nil, false
	}
	type kind struct{ stage, cause string }
	counts, hops, ips := map[kind]int{}, map[kind]map[string]bool{}, map[kind]bool{}
	var most kind
	onlyTimeouts = true
	for _, event := range events {
		failure, ok := managedproxy.ParseDialFailure(event.Message)
		if !ok {
			continue
		}
		k := kind{failure.Stage, failure.Cause}
		if failure.Cause != "timeout" {
			onlyTimeouts = false
		}
		if hops[k] == nil {
			hops[k] = map[string]bool{}
		}
		counts[k]++
		hops[k][failure.Hop] = true
		ips[k] = ips[k] || !failure.DomainServer
		if counts[k] > counts[most] {
			most = k
		}
	}
	// A refused fallback address cannot explain a confirmed identity failure
	// on the address where SSH already reached the server.
	hostKey := kind{managedproxy.DialStageHandshake, "host-key"}
	if most.stage == managedproxy.DialStageConnect && counts[hostKey] > 0 {
		most = hostKey
	}
	if counts[most] == 0 {
		return nil, false
	}
	var hop string
	if len(hops[most]) == 1 {
		for value := range hops[most] {
			hop = value
		}
	}
	// A redirect is more specific than a timeout only when both failures
	// belong to the same confirmed hop in the current route.
	redirect := kind{managedproxy.DialStageHandshake, "http-302"}
	if most.cause == "timeout" && hop != "" && len(hops[redirect]) == 1 && hops[redirect][hop] {
		most = redirect
	}
	return &managedproxy.DialFailure{Stage: most.stage, Cause: most.cause, DomainServer: !ips[most], Hop: hop}, onlyTimeouts
}

// dialFailureError says at which step the core was stopped, in the words of
// that step: what to check differs for each, and none of them is helped by
// what a failed handshake with the target site would suggest. closed ends the
// message with what the failure means for the check that met it.
func dialFailureError(failure *managedproxy.DialFailure, reported []string, closed string, probeTimedOut bool) error {
	node := "代理节点"
	switch failure.Hop {
	case managedproxy.RouteHopSingle:
		node = "所选代理节点"
	case managedproxy.RouteHopRelay:
		node = "代理链中的中转节点"
	case managedproxy.RouteHopExit:
		node = "代理链中的最终出口节点"
	}
	const notTheTarget = "这不是目标网站的 TLS 问题，开启“TLS ClientHello 分段传输兼容模式”不会有帮助。"
	action, reason, next, cause := "", "", "", error(nil)
	switch failure.Stage {
	case managedproxy.DialStageBind:
		action, cause = "经本机网卡连接代理节点", ErrProxyBindFailed
		notTheNode := "这不是节点、TLS 或加密 DNS 的问题，更换节点或 DNS 端点不会有帮助；"
		switch failure.Cause {
		case "interface-missing":
			reason = "代理核心绑定的本机网卡已不存在，连接没有离开本机"
			next = "常见于网卡被禁用或拔出、拨号或热点断开。Cage 发现网卡变化后会自动重新绑定，请确认本机网络已连接后重新检测。" + notTheNode + closed
		case "address-unavailable":
			reason = "系统拒绝从代理核心绑定的本机网卡发出连接（地址不可用），连接没有离开本机"
			next = "常见于该网卡没有可用的 IPv4 地址，或本机的其他代理软件、虚拟网卡、网络过滤驱动接管了它。请确认该网卡能正常上网，暂时关闭其他代理软件的 TUN 模式后重新检测。" + notTheNode + closed
		default:
			reason = "系统拒绝代理核心经本机网卡发出连接，连接没有离开本机"
			next = "请检查安全软件或防火墙是否拦截了 Cage 的代理核心，然后重新检测。" + notTheNode + closed
		}
	case managedproxy.DialStageResolve:
		action, cause = "解析代理节点地址", ErrProxyResolveFailed
		if failure.Cause == "not-found" {
			reason = node + "的域名没有解析到地址"
			next = "请核对该节点的服务器域名是否仍然有效，订阅可能已更换地址，可先更新订阅；若该域名只能由服务商指定的 DNS 解析，请为该订阅填写节点 DNS。" + closed
		} else {
			reason = "代理核心解析" + node + "域名时未收到 DNS 应答"
			next = "请检查网络连接和节点 DNS 地址。若本机能访问这些 DNS，请检查 VPN 或内容过滤器是否拦截了绑定物理网卡的连接。Cage 不会改用系统 DNS。" + closed
		}
	case managedproxy.DialStageConnect:
		action, cause = "连接代理节点", ErrProxyConnectFailed
		switch failure.Cause {
		case "refused":
			reason = node + "拒绝了连接，它的端口没有开放"
			next = "请核对该节点的服务器地址和端口；节点可能已下线或更换端口，可更新订阅或切换节点。" + closed
		case "unreachable":
			reason = "本机网络没有到" + node + "的路由"
			next = "请确认本机网络已连接；若该节点位于内网或 Tailscale 等虚拟网络中，请确认对应网络已接通。" + closed
		case "reset":
			reason = "到" + node + "的连接被重置"
			next = "连接被对方或途中的网络设备中断，请稍后重试或切换节点。" + closed
			if failure.DomainServer && failure.Hop == managedproxy.RouteHopSingle {
				reason = "节点域名已解析成功，随后" + reason
				next = "若其他客户端可用，请核对节点 DNS 返回的地址是否一致，或向服务商确认可用的节点地址。" + next
			}
		default:
			reason = "连接" + node + "超时，它的端口没有应答"
			next = "本机到该节点的网络不通，或节点已下线；请检查本机网络以及该节点的地址和端口，或切换节点。" + closed
		}
		if failure.DomainServer && (failure.Cause == "unreachable" || failure.Cause == "timeout") {
			// The core dials an address only after the name resolved, so
			// the address it was given is the one that cannot be reached.
			reason += "；节点域名已解析成功，但解析到的地址经本机网卡不可达"
			next = "节点 DNS 可能返回了本机无法连通的地址，常见于服务商的网关域名需由指定 DNS 解析；可在“设置 → 网络与代理 → 加密 DNS → 节点域名解析”中改用能返回可达地址的 DoH（订阅自带节点 DNS 时以订阅为准），或向服务商确认网关地址。" + next
		}
	default:
		action, cause = "与代理节点握手", ErrProxyHandshakeFailed
		switch failure.Cause {
		case "http-302":
			reason = "与" + node + "握手时收到 HTTP 302 重定向，隧道未建立"
			next = "请核对节点协议和端口。使用代理链时，请向服务商确认是否允许从中转节点连接最终出口。" + closed
		case "host-key":
			reason = node + "的 SSH 主机密钥校验失败或算法不匹配，隧道未建立"
			next = "请通过可信渠道核对服务器公钥和算法，再检查节点的 host-key 和 host-key-algorithms 设置。请勿直接信任报错中返回的密钥。" + closed
		case "reality":
			action, cause = "代理节点 REALITY 认证", errors.Join(ErrProxyHandshakeFailed, ErrRealityAuthFailed)
			reason = "代理核心与" + node + "握手时 REALITY 认证未通过（核心日志：REALITY authentication failed），隧道未建立，检测请求没有到达目标网站"
			sniHint := ""
			if failure.Hop == managedproxy.RouteHopExit {
				sniHint = "若前置代理开启了服务端 SNI 嗅探，REALITY 伪装域名可能被转发到真实网站，也可改用指向自身域名的 TLS 协议（如 VLESS+WS+TLS / Trojan）作最终出口，或更换不嗅探 SNI 的前置代理；"
			}
			next = "请核对" + node + "的 public-key、short-id 和 servername，并按服务端要求检查 support-x25519mlkem768 设置及代理核心版本。" + sniHint + notTheTarget + "确认后重新导入并应用，或切换代理节点。" + closed
		case "ech":
			reason = node + "的 ECH（加密 Client Hello）配置不可用或被服务端拒绝，TLS 握手未完成，隧道未建立"
			next = "常见于节点 ech-opts.config 中没有有效配置（例如 public_name 为空）或配置已过期；" + notTheTarget + "请向服务商获取有效的 ECH 配置后重新导入并应用，或在节点 YAML 中关闭 ech-opts，也可切换节点；" + closed
		case "certificate":
			reason = node + "的证书没有通过验证，隧道未建立"
			next = "常见于该节点的 servername 与证书不符、使用自签证书但未设置 skip-cert-verify，或 REALITY 节点的 public-key 与服务端不一致；" + notTheTarget + "请核对节点配置后重新导入并应用，或切换节点；" + closed
		case "not-tls":
			reason = node + "的端口没有按 TLS 应答，隧道未建立"
			next = "该节点的端口、协议或 tls 设置与服务端不一致；" + notTheTarget + "请核对节点配置后重新导入并应用，或切换节点；" + closed
		case "rejected":
			reason = node + "拒绝了认证，隧道未建立"
			next = "该节点的密码、UUID 或用户名与服务端不一致，或订阅已到期；请更新订阅或核对后重新导入并应用，或切换节点；" + closed
		case "timeout":
			reason = "已向" + node + "发出握手，但没有等到应答，隧道未建立"
			next = "Hysteria2、TUIC 等基于 UDP 的节点，请确认本机网络和该节点端口放行 UDP；未设置 client-fingerprint 的 TLS 或 gRPC 节点，可在节点 YAML 中添加 client-fingerprint: safari 或 firefox 后重新导入并应用；也可切换节点。" + closed
		case "session-closed":
			reason = "创建代理会话时连接已关闭，隧道未建立"
			next = "请检查节点是否可用。使用代理链时，请分别测试中转节点和最终出口，并确认中转节点能连接下一跳的地址和端口。" + closed
		case "closed":
			reason = node + "在握手完成前关闭了连接，隧道未建立"
			next = "常见于该节点的协议、传输方式（如 ws 或 gRPC 的路径）、密码或 UUID 与服务端不一致，或经中转节点到不了它；请核对节点配置后重新导入并应用，或切换节点；" + closed
		default:
			reason = "与" + node + "的 TLS 握手失败，隧道未建立"
			next = "请核对该节点的 servername、alpn、client-fingerprint 等 TLS 设置；" + notTheTarget + "也可切换节点；" + closed
		}
	}
	if len(reported) > 0 {
		reason += "；" + strings.Join(reported, "；")
	}
	if probeTimedOut {
		// ExitProbeTransient: the live monitor may retry within its existing
		// lease. Keep the diagnostic code and message specific to the node.
		cause = errors.Join(cause, errNodeProbeTimeout, context.DeadlineExceeded)
	}
	return usererror.Coded("node."+failure.Stage+"."+failure.Cause, action, reason, next, cause)
}

func connectionInterrupted(err error) bool {
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || usererror.ConnectionReset(err)
}

// coreInterfaceDialRefused reports whether the managed proxy core logged a
// Windows WSAEADDRNOTAVAIL refusal for its own connection since the given time.
func coreInterfaceDialRefused(since time.Time) bool {
	store := diagnostics.Default()
	if store == nil {
		return false
	}
	events, err := store.EventsSince(since, "proxy")
	if err != nil {
		return false
	}
	for _, event := range events {
		if managedproxy.InterfaceDialRefused(event.Message) {
			return true
		}
	}
	return false
}

func interfaceDialRefusedError(reported []string) error {
	reason := "代理核心经本机网卡连接代理节点时被 Windows 拒绝（核心日志：connectex: The requested address is not valid in its context，Winsock 错误 10049）；本次检测的 TLS 连接也在收到响应前中断"
	if len(reported) > 0 {
		reason += "；" + strings.Join(reported, "；")
	}
	next := "常见原因是代理核心绑定的本机网卡在当前网络下无法发起连接，也可能是节点域名被解析为无效地址（如 0.0.0.0）。如果拨号失败来自所选节点，更换加密 DNS 端点、开启“TLS ClientHello 分段传输兼容模式”或修改 client-fingerprint 都不会有帮助。可在“诊断”中重启 Cage 核心，或重新连接当前网络、改用有线网络后重试；仍失败时请导出诊断包反馈；外网保持关闭。"
	return usererror.Coded("node."+managedproxy.DialStageBind+".address-unavailable", "本机网卡连接代理节点", reason, next, ErrInterfaceDialRefused)
}

// proxyReaches reports whether one GET to endpoint returned HTTP 204 through
// the client, and otherwise whether the request timed out.
func proxyReaches(ctx context.Context, client *http.Client, endpoint string) (reached, timedOut bool) {
	started := time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return false, false
	}
	resp, err := client.Do(req)
	if ctx.Err() != nil {
		// The caller's deadline says nothing about the node.
		if err == nil {
			_ = resp.Body.Close()
		}
		return false, false
	}
	if err != nil {
		var netErr net.Error
		timedOut = errors.Is(err, context.DeadlineExceeded) || errors.As(err, &netErr) && netErr.Timeout()
		diagnostics.Log("warn", "exit-probe", fmt.Sprintf("service=reachability duration_ms=%d timeout=%t error=%v", time.Since(started).Milliseconds(), timedOut, usererror.Reason(err)))
		return false, timedOut
	}
	_ = resp.Body.Close()
	diagnostics.Log("info", "exit-probe", fmt.Sprintf("service=reachability duration_ms=%d status=%d", time.Since(started).Milliseconds(), resp.StatusCode))
	return resp.StatusCode == http.StatusNoContent, false
}

func queryExitIP(ctx context.Context, client *http.Client, endpoint string) (string, error) {
	ip, _, err := queryExitIPServiceTimed(ctx, client, exitProbeService{endpoint: endpoint})
	return ip, err
}

func queryExitIPService(ctx context.Context, client *http.Client, service exitProbeService) (string, error) {
	ip, _, err := queryExitIPServiceTimed(ctx, client, service)
	return ip, err
}

func queryExitIPServiceTimed(ctx context.Context, client *http.Client, service exitProbeService) (string, exitProbeStageTiming, error) {
	// The transport may still be dialing in the background after Do returns
	// (a canceled or timed-out request leaves its dial running), and the trace
	// callbacks then run on that goroutine. Every field the callbacks touch is
	// guarded, and the result is read as a snapshot under the same lock.
	var (
		mu                                                               sync.Mutex
		timing                                                           exitProbeStageTiming
		connectStart, tlsStart, wroteRequest                             time.Time
		connected, tlsStarted, tlsDone, gotFirstByte, connectFailedEarly bool
	)
	timing.stage = "proxy_connect"
	snapshot := func() exitProbeStageTiming {
		mu.Lock()
		defer mu.Unlock()
		return timing
	}
	trace := &httptrace.ClientTrace{
		ConnectStart: func(_, _ string) {
			mu.Lock()
			defer mu.Unlock()
			connectStart = time.Now()
		},
		ConnectDone: func(_, _ string, err error) {
			mu.Lock()
			defer mu.Unlock()
			if !connectStart.IsZero() {
				timing.dialMS = time.Since(connectStart).Milliseconds()
			}
			if err != nil {
				connectFailedEarly = true
				return
			}
			connected = true
			timing.stage = "response"
		},
		TLSHandshakeStart: func() {
			mu.Lock()
			defer mu.Unlock()
			tlsStart = time.Now()
			tlsStarted = true
			timing.stage = "tls"
		},
		TLSHandshakeDone: func(_ tls.ConnectionState, err error) {
			mu.Lock()
			defer mu.Unlock()
			if !tlsStart.IsZero() {
				timing.tlsMS = time.Since(tlsStart).Milliseconds()
			}
			if err == nil {
				tlsDone = true
				timing.stage = "response"
			}
		},
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			mu.Lock()
			defer mu.Unlock()
			wroteRequest = time.Now()
			if info.Err == nil && (!tlsStarted || tlsDone) {
				timing.stage = "response"
			}
		},
		GotFirstResponseByte: func() {
			mu.Lock()
			defer mu.Unlock()
			gotFirstByte = true
			if !wroteRequest.IsZero() {
				timing.ttfbMS = time.Since(wroteRequest).Milliseconds()
			} else if !connectStart.IsZero() {
				timing.ttfbMS = time.Since(connectStart).Milliseconds()
			}
			timing.stage = "response"
		},
	}
	req, _ := http.NewRequestWithContext(httptrace.WithClientTrace(ctx, trace), "GET", service.endpoint, nil)
	resp, err := client.Do(req)
	if err != nil {
		var requestError *url.Error
		if errors.As(err, &requestError) {
			err = requestError.Err
		}
		var netErr net.Error
		timedOut := errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout())
		mu.Lock()
		result := timing
		if !connected || connectFailedEarly {
			result.stage = "proxy_connect"
			if !timedOut {
				result.proxyError = true
			}
		} else if tlsStarted && !tlsDone && !gotFirstByte {
			result.stage = "tls"
			result.tlsError = true
		} else {
			result.stage = "response"
		}
		mu.Unlock()
		return "", result, usererror.Display("通过所选代理查询出口 IP", err, "请检查网络与代理，再重新检测。")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", snapshot(), fmt.Errorf("查询出口 IP 失败：检测服务返回 HTTP %d。请检查所选代理，稍后重新检测；外网保持关闭。", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4097))
	if err != nil {
		return "", snapshot(), usererror.Wrap("读取出口检测响应", err, "请稍后重新检测。")
	}
	if len(body) > 4096 {
		return "", snapshot(), errors.New("查询出口 IP 失败：检测服务没有返回有效的 IP 记录。请更换可用节点或稍后重新检测；外网保持关闭。")
	}
	text := strings.TrimSpace(string(body))
	if service.trace {
		text = traceIP(string(body))
	}
	ip, err := netip.ParseAddr(text)
	if err != nil || !ip.Is4() || !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return "", snapshot(), errors.New("出口检测结果不是有效公网 IPv4 地址")
	}
	return ip.String(), snapshot(), nil
}

// traceIP returns the value of the single "ip=" line, or "" when the line is
// missing or repeated. Other trace fields are ignored and never reported.
func traceIP(body string) string {
	var ip string
	found := 0
	for _, line := range strings.Split(body, "\n") {
		if value, ok := strings.CutPrefix(strings.TrimRight(line, "\r"), "ip="); ok {
			ip, found = strings.TrimSpace(value), found+1
		}
	}
	if found != 1 {
		return ""
	}
	return ip
}

func probeDNS(ctx context.Context, e *Egress) error {
	q := new(dns.Msg)
	q.SetQuestion("example.com.", dns.TypeA)
	r, err := e.ExchangeDNS(ctx, q)
	if err != nil {
		return err
	}
	if r.Rcode != dns.RcodeSuccess {
		return errors.New("DNS probe did not resolve its fixed target")
	}
	for _, answer := range r.Answer {
		if a, ok := answer.(*dns.A); ok && a.A.IsGlobalUnicast() && !a.A.IsPrivate() {
			return nil
		}
	}
	return errors.New("DNS probe returned no usable answer")
}

func (g *EgressGate) dialDiagnostic(ctx context.Context) (net.Conn, error) {
	_, done, epoch, err := g.operation(ctx, true)
	if err != nil {
		return nil, err
	}
	defer done()
	client, server := net.Pipe()
	tracked, err := g.track(client, epoch)
	if err != nil {
		server.Close()
		return nil, err
	}
	g.mu.Lock()
	if !g.validLocked(epoch) {
		g.mu.Unlock()
		_ = tracked.Close()
		_ = server.Close()
		return nil, ErrGateClosed
	}
	parent, fault := g.epochContext, g.state.Fault
	g.mu.Unlock()
	go g.serveDiagnostic(parent, server, fault)
	return tracked, nil
}

// This synthetic HTTP service terminates guest input locally. It constructs
// fixed upstream probes instead of forwarding a CONNECT target, URL, query,
// body or headers. It is not a proxy to allowlisted shared CDN addresses.
func (g *EgressGate) serveDiagnostic(parent context.Context, conn net.Conn, fault bool) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(diagnosticProbeTimeout + time.Second))
	ctx, cancel := context.WithTimeout(parent, diagnosticProbeTimeout)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	req, err := http.ReadRequest(bufio.NewReader(io.LimitReader(conn, 8192)))
	if err != nil {
		return
	}
	defer req.Body.Close()
	host := strings.TrimSuffix(strings.ToLower(req.Host), ":80")
	if req.Method != "GET" || host != DiagnosticHost || req.URL.IsAbs() || req.URL.RawQuery != "" || req.ContentLength > 0 || len(req.TransferEncoding) != 0 ||
		(req.URL.Path != "/" && req.URL.Path != "/egress" && req.URL.Path != "/dns" && req.URL.Path != "/browser-check") {
		writeDiagnostic(conn, 400, map[string]string{"error": "fixed_probe_only"})
		return
	}
	if req.URL.Path == "/browser-check" {
		writeDiagnosticResponse(conn, 200, "text/html; charset=utf-8", browserCheckPage)
		return
	}
	if req.URL.Path == "/" {
		writeDiagnostic(conn, 200, map[string]string{"service": "cage-diagnostic"})
		return
	}
	g.mu.Lock()
	if g.probeRequests >= 32 {
		g.mu.Unlock()
		writeDiagnostic(conn, 429, map[string]string{"error": "probe_limit"})
		return
	}
	g.probeRequests++
	g.mu.Unlock()
	e := g.diagnostic
	if fault {
		e = g.failedDiagnostic
	}
	if req.URL.Path == "/dns" {
		err = probeDNS(ctx, e)
		g.mu.Lock()
		g.state.Counters.ProbeDNS++
		if fault && err != nil {
			g.state.Counters.FaultDNS++
		}
		g.mu.Unlock()
		if err != nil {
			writeDiagnostic(conn, 503, map[string]string{"error": "dns_unavailable"})
			return
		}
		writeDiagnostic(conn, 200, map[string]bool{"ok": true})
		return
	}
	// The guest diagnostic reports only availability, so it skips the
	// follow-up reachability request that classifies a timeout.
	ip, err := probeExitIP(ctx, e, "")
	g.mu.Lock()
	g.state.Counters.ProbeTCP++
	if fault && err != nil {
		g.state.Counters.FaultTCP++
	}
	g.mu.Unlock()
	if err != nil {
		writeDiagnostic(conn, 503, map[string]any{
			"error":     "proxy_unavailable",
			"reason":    diagnosticProbeReason(err),
			"retryable": ExitProbeTransient(err),
		})
		return
	}
	writeDiagnostic(conn, 200, map[string]string{"ip": ip})
}

// diagnosticProbeReason maps an exit-probe error to a fixed, bounded reason
// token for the internal diagnostic channel. It never includes raw errors, URLs,
// addresses, or credentials.
func diagnosticProbeReason(err error) string {
	switch code := usererror.Code(err); code {
	case "node.connect.timeout", "node.handshake.timeout":
		return code
	}
	switch {
	case errors.Is(err, ErrRealityAuthFailed):
		return "reality_auth"
	case errors.Is(err, ErrProxyBindFailed):
		return "proxy_bind"
	case errors.Is(err, ErrProxyResolveFailed):
		return "proxy_resolve"
	case errors.Is(err, ErrProxyHandshakeFailed):
		return "proxy_handshake"
	case errors.Is(err, ErrInterfaceDialRefused):
		return "interface_dial"
	case errors.Is(err, ErrTLSHandshakeFailed) && errors.Is(err, ErrExitProbeTimeout):
		return "tls_timeout"
	case errors.Is(err, ErrTLSHandshakeFailed):
		return "tls_handshake"
	case errors.Is(err, ErrProxyConnectFailed):
		return "proxy_connect"
	case errors.Is(err, ErrExitProbeTimeout), errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	default:
		return "probe_failed"
	}
}

func writeDiagnostic(conn net.Conn, status int, value any) {
	body, _ := json.Marshal(value)
	writeDiagnosticResponse(conn, status, "application/json", body)
}

func writeDiagnosticResponse(conn net.Conn, status int, contentType string, body []byte) {
	resp := http.Response{StatusCode: status, Status: fmt.Sprintf("%d %s", status, http.StatusText(status)), ProtoMajor: 1, ProtoMinor: 1,
		Header: http.Header{"Content-Type": {contentType}, "X-Content-Type-Options": {"nosniff"}, "Referrer-Policy": {"no-referrer"}, "Cache-Control": {"no-store"}, "Access-Control-Allow-Origin": {"*"}, "Connection": {"close"}},
		Body:   io.NopCloser(bytes.NewReader(body)), ContentLength: int64(len(body)), Close: true}
	_ = resp.Write(conn)
}
