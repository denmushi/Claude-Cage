package cage

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"strings"
	"sync/atomic"
	"time"

	"github.com/miekg/dns"
)

// DefaultDNSCheckTarget is the Debian package host resolved during initial
// installation; probing it checks the exact DNS path APT relies on.
const DefaultDNSCheckTarget = "deb.debian.org"

const (
	DNSCheckOK         = "ok"
	DNSCheckConnection = "connection"
	DNSCheckResponse   = "response"
	DNSCheckNoAddress  = "no_address"
)

const (
	dnsCheckEndpointTimeout = 6 * time.Second
	dnsCheckMaxAddresses    = 4
)

// DNSEndpointCheck describes one configured DoH endpoint tested through the
// selected proxy. Only the endpoint hostname (never its URL path or query) is
// included so personal resolver IDs stay private.
type DNSEndpointCheck struct {
	Host       string   `json:"host"`
	Role       string   `json:"role"`
	Status     string   `json:"status"`
	Addresses  []string `json:"addresses,omitempty"`
	Detail     string   `json:"detail,omitempty"`
	DurationMS int64    `json:"duration_ms"`
}

// DNSCheckResult reports the per-endpoint encrypted DNS test results.
type DNSCheckResult struct {
	Target    string             `json:"target"`
	OK        bool               `json:"ok"`
	Endpoints []DNSEndpointCheck `json:"endpoints"`
	// Set when no endpoint answered and the proxy core logged that it could
	// not reach the node: the endpoints then failed for that reason, whatever
	// each of them appears to say.
	NodeFailure string `json:"node_failure,omitempty"`
}

// CheckSetupDNSTransport uses the installer's normal failover and retry
// policy. A DNS reply about the official mirror (even a negative one) does
// not rule out other mirrors. Only an unavailable transport blocks setup.
func CheckSetupDNSTransport(ctx context.Context, cfg Config) error {
	e, err := NewEgress(cfg)
	if err != nil {
		return err
	}
	defer e.client.CloseIdleConnections()
	q := new(dns.Msg).SetQuestion(dns.Fqdn(DefaultDNSCheckTarget), dns.TypeA)
	_, err = e.ExchangeDNS(ctx, q)
	return err
}

// CheckDNS tests every configured encrypted DNS endpoint in cfg through cfg's
// proxy-only transport against DefaultDNSCheckTarget. It never uses the host
// resolver and never modifies saved settings or gate state.
func CheckDNS(ctx context.Context, cfg Config) (DNSCheckResult, error) {
	e, err := NewEgress(cfg)
	if err != nil {
		return DNSCheckResult{}, err
	}
	return e.CheckDNSEndpoints(ctx, cfg, DefaultDNSCheckTarget)
}

// CheckDNSEndpoints queries target (type A) against each configured DoH
// endpoint in order through e's proxy-only transport, classifying connection/TLS
// errors, HTTP/DNS error responses, empty answers, and valid public IPv4 A
// records separately.
func (e *Egress) CheckDNSEndpoints(ctx context.Context, cfg Config, target string) (DNSCheckResult, error) {
	target = strings.TrimSpace(strings.TrimSuffix(target, "."))
	if target == "" {
		target = DefaultDNSCheckTarget
	}
	q := new(dns.Msg)
	q.SetQuestion(dns.Fqdn(target), dns.TypeA)
	q.Id = 0
	wire, err := q.Pack()
	if err != nil {
		return DNSCheckResult{}, errors.New("invalid DNS check target")
	}

	// Clone the egress transport with DisableKeepAlives so every endpoint probe
	// exercises a real TLS handshake through the selected proxy and leaves no
	// idle sockets behind.
	baseTransport, _ := e.client.Transport.(*http.Transport)
	var transport *http.Transport
	if baseTransport != nil {
		transport = baseTransport.Clone()
		transport.Proxy = nil
		transport.DisableKeepAlives = true
	} else {
		transport = &http.Transport{Proxy: nil, DialContext: e.DialContext, ForceAttemptHTTP2: true, DisableKeepAlives: true}
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Transport:     transport,
		Timeout:       dnsCheckEndpointTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("DNS redirect refused") },
	}

	started := time.Now()
	endpoints := cfg.DNSEndpoints()
	explicit := cleanList(append([]string{cfg.DNSURL}, cfg.DNS.FallbackURLs()...))
	results := make([]DNSEndpointCheck, 0, len(endpoints))
	anyOK, unanswered := false, len(endpoints) > 0
	for i, endpoint := range endpoints {
		role := "fallback"
		if i == 0 {
			role = "primary"
		} else if cfg.DNS.PublicFallback && i == len(endpoints)-1 && endpoint == PublicDNSFallback && len(endpoints) > len(explicit) {
			role = "public_fallback"
		}
		item, silent := e.checkOneDNSEndpoint(ctx, client, endpoint, role, wire)
		if item.Status == DNSCheckOK {
			anyOK = true
		}
		unanswered = unanswered && silent
		results = append(results, item)
	}
	result := DNSCheckResult{Target: target, OK: anyOK, Endpoints: results}
	if unanswered {
		// The core log is shared with other traffic: it explains endpoints
		// that all went silent in the handshake, never one that answered or
		// failed in a way of its own.
		if failure, _ := coreDialFailure(started); failure != nil {
			// The hop is known for the applied route only; this check may run
			// on settings that are not applied yet.
			failure.Hop = ""
			result.NodeFailure = dialFailureError(failure, nil, "加密 DNS 端点因此都无法连通，与端点本身无关。", false).Error()
		}
	}
	return result, nil
}

// checkOneDNSEndpoint also reports whether the endpoint went silent: its TLS
// handshake was cut off or timed out before anything came back.
func (e *Egress) checkOneDNSEndpoint(ctx context.Context, client *http.Client, endpoint, role string, wire []byte) (item DNSEndpointCheck, silent bool) {
	started := time.Now()
	item = DNSEndpointCheck{
		Host: DNSHost(endpoint),
		Role: role,
	}
	attemptCtx, cancel := context.WithTimeout(ctx, dnsCheckEndpointTimeout)
	defer cancel()

	var tlsStarted, tlsDone atomic.Bool
	traceCtx := httptrace.WithClientTrace(attemptCtx, &httptrace.ClientTrace{
		TLSHandshakeStart: func() {
			tlsStarted.Store(true)
		},
		TLSHandshakeDone: func(_ tls.ConnectionState, err error) {
			if err == nil {
				tlsDone.Store(true)
			}
		},
	})

	req, err := http.NewRequestWithContext(traceCtx, http.MethodPost, endpoint, bytes.NewReader(wire))
	if err != nil {
		item.Status = DNSCheckConnection
		item.Detail = "connection"
		item.DurationMS = time.Since(started).Milliseconds()
		return item, false
	}
	req.Header.Set("Content-Type", "application/dns-message")
	req.Header.Set("Accept", "application/dns-message")

	resp, err := client.Do(req)
	if err != nil {
		item.Status = DNSCheckConnection
		handshake := tlsStarted.Load() && !tlsDone.Load()
		item.Detail = classifyDNSCheckConnectionError(attemptCtx, err, handshake)
		if handshake && connectionInterrupted(err) && coreInterfaceDialRefused(started) {
			item.Detail = "interface"
		}
		item.DurationMS = time.Since(started).Milliseconds()
		return item, handshake && (connectionInterrupted(err) || item.Detail == "timeout")
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		item.Status = DNSCheckResponse
		item.Detail = fmt.Sprintf("HTTP %d", resp.StatusCode)
		item.DurationMS = time.Since(started).Milliseconds()
		return item, false
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 65536))
	if err != nil {
		item.Status = DNSCheckConnection
		item.Detail = classifyDNSCheckConnectionError(attemptCtx, err, false)
		item.DurationMS = time.Since(started).Milliseconds()
		return item, false
	}

	reply := new(dns.Msg)
	if err := reply.Unpack(body); err != nil || !reply.Response || reply.Id != 0 {
		item.Status = DNSCheckResponse
		item.Detail = "invalid_response"
		item.DurationMS = time.Since(started).Milliseconds()
		return item, false
	}
	if reply.Rcode != dns.RcodeSuccess {
		code := dns.RcodeToString[reply.Rcode]
		if code == "" {
			code = fmt.Sprintf("RCODE %d", reply.Rcode)
		}
		item.Status = DNSCheckResponse
		item.Detail = code
		item.DurationMS = time.Since(started).Milliseconds()
		return item, false
	}

	seen := map[string]bool{}
	for _, rr := range reply.Answer {
		a, ok := rr.(*dns.A)
		if !ok {
			continue
		}
		ip, ok := netip.AddrFromSlice(a.A)
		if !ok {
			continue
		}
		ip = ip.Unmap()
		if !e.Allows("tcp", netip.AddrPortFrom(ip, 443)) {
			continue
		}
		text := ip.String()
		if !seen[text] {
			seen[text] = true
			item.Addresses = append(item.Addresses, text)
			if len(item.Addresses) >= dnsCheckMaxAddresses {
				break
			}
		}
	}
	if len(item.Addresses) == 0 {
		item.Status = DNSCheckNoAddress
		item.DurationMS = time.Since(started).Milliseconds()
		return item, false
	}
	item.Status = DNSCheckOK
	item.DurationMS = time.Since(started).Milliseconds()
	return item, false
}

func classifyDNSCheckConnectionError(ctx context.Context, err error, tlsHandshake bool) string {
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
		return "timeout"
	}
	if tlsHandshake {
		return "tls"
	}
	var recordErr tls.RecordHeaderError
	var alertErr tls.AlertError
	lower := strings.ToLower(err.Error())
	if errors.As(err, &recordErr) || errors.As(err, &alertErr) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		strings.Contains(lower, "tls") || strings.Contains(lower, "x509") || strings.Contains(lower, "handshake") {
		return "tls"
	}
	return "connection"
}
