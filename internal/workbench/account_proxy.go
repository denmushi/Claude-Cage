package workbench

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
	"github.com/Lee-xeo/Claude-Cage/internal/host"
	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
	"github.com/Lee-xeo/Claude-Cage/internal/netguard"
	"github.com/miekg/dns"
)

const (
	accountProxyPort            = 18963
	accountProxyTokensFile      = "account-proxy-tokens.json"
	legacyAccountProxyTokenFile = "account-proxy.token"
	accountProxyUserPrefix      = "acct-"
	accountProxyAuthRealm       = `Basic realm="account-proxy"`
	accountProxyMaxConns        = 128
	accountProxyMaxDNSIPs       = 4
	accountProxySecretHexLen    = 48
)

var (
	errAccountProxyUnbound  = errors.New("账号尚未绑定专属代理节点")
	errAccountProxyDisabled = errors.New("账号已停用")
	errAccountProxyInvalid  = errors.New("代理目标无效")
)

// isAllowedConnectIPv4 reuses netguard's public address rules (blocking
// loopback, private, link-local, documentation/benchmarking/reserved ranges,
// and host interface addresses) while restricting targets to plain IPv4.
func isAllowedConnectIPv4(addr netip.Addr, port int) bool {
	if !addr.IsValid() || addr.Is4In6() || !addr.Is4() || port < 1 || port > 65535 {
		return false
	}
	var policy netguard.Policy
	return policy.Allows("tcp", netip.AddrPortFrom(addr, uint16(port)))
}

type accountProxy struct {
	handler *accountProxyHandler
	server  *http.Server
	ln      net.Listener
	cancel  context.CancelFunc
	done    chan struct{}
}

func (p *accountProxy) close() {
	if p.cancel != nil {
		p.cancel()
	}
	if p.ln != nil {
		_ = p.ln.Close()
	}
	if p.server != nil {
		_ = p.server.Close()
	}
	if p.handler != nil {
		p.handler.closeActive()
	}
	if p.done != nil {
		<-p.done
	}
}

type accountProxyTokenStore struct {
	Tokens map[string]string `json:"tokens"`
}

// accountProxyConn tracks one CONNECT session (both pre-tunnel setup context
// and established peer/upstream sockets) so unbind, disable, route switches, or
// credential rotations can terminate it cleanly without racing setup.
type accountProxyConn struct {
	accountID string
	nodeID    string
	secret    string
	cancel    context.CancelFunc
	mu        sync.Mutex
	closed    bool
	conns     []net.Conn
}

func (c *accountProxyConn) attach(conn net.Conn) bool {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		_ = conn.Close()
		return false
	}
	c.conns = append(c.conns, conn)
	c.mu.Unlock()
	return true
}

func (c *accountProxyConn) close() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	cancel := c.cancel
	conns := c.conns
	c.conns = nil
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	for _, conn := range conns {
		_ = conn.Close()
	}
}

type accountProxyHandler struct {
	verifyCred  func(accountID, secret string) bool
	resolveNode func(accountID string) (string, error)
	prepareNode func(ctx context.Context, nodeID string) (string, error)
	slots       chan struct{}
	mu          sync.Mutex
	byAccount   map[string]map[*accountProxyConn]struct{}
}

func newAccountProxyHandler(
	verifyCred func(string, string) bool,
	resolveNode func(string) (string, error),
	prepareNode func(context.Context, string) (string, error),
) *accountProxyHandler {
	return &accountProxyHandler{
		verifyCred:  verifyCred,
		resolveNode: resolveNode,
		prepareNode: prepareNode,
		slots:       make(chan struct{}, accountProxyMaxConns),
		byAccount:   make(map[string]map[*accountProxyConn]struct{}),
	}
}

func (h *accountProxyHandler) registerConn(entry *accountProxyConn) {
	h.mu.Lock()
	set := h.byAccount[entry.accountID]
	if set == nil {
		set = make(map[*accountProxyConn]struct{})
		h.byAccount[entry.accountID] = set
	}
	set[entry] = struct{}{}
	h.mu.Unlock()
}

func (h *accountProxyHandler) unregisterConn(entry *accountProxyConn) {
	h.mu.Lock()
	if set := h.byAccount[entry.accountID]; set != nil {
		delete(set, entry)
		if len(set) == 0 {
			delete(h.byAccount, entry.accountID)
		}
	}
	h.mu.Unlock()
}

func (h *accountProxyHandler) activeAccountSecrets() map[string][]string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.byAccount) == 0 {
		return nil
	}
	out := make(map[string][]string, len(h.byAccount))
	for accountID, set := range h.byAccount {
		secrets := make([]string, 0, len(set))
		for entry := range set {
			if entry.secret != "" {
				secrets = append(secrets, entry.secret)
			}
		}
		out[accountID] = secrets
	}
	return out
}

func closeAccountProxyEntries(entries []*accountProxyConn) {
	for _, entry := range entries {
		entry.close()
	}
}

func (h *accountProxyHandler) closeAccount(accountID string) {
	h.mu.Lock()
	set := h.byAccount[accountID]
	entries := make([]*accountProxyConn, 0, len(set))
	for entry := range set {
		entries = append(entries, entry)
	}
	h.mu.Unlock()
	closeAccountProxyEntries(entries)
}

func (h *accountProxyHandler) closeActive() {
	h.mu.Lock()
	var entries []*accountProxyConn
	for _, set := range h.byAccount {
		for entry := range set {
			entries = append(entries, entry)
		}
	}
	h.mu.Unlock()
	closeAccountProxyEntries(entries)
}

// reconcile terminates any tracked session whose account was unbound/disabled
// or switched to another node. When tokens is non-nil, it also terminates any
// session whose credential was rotated or revoked; when tokens is nil (e.g.
// credential storage failed), authorization and node-binding checks still run
// so revoked or reassigned sessions always close immediately.
func (h *accountProxyHandler) reconcile(allowed, tokens map[string]string) {
	h.mu.Lock()
	var stale []*accountProxyConn
	for accountID, set := range h.byAccount {
		wantNode, okNode := allowed[accountID]
		var wantSecret string
		var okSecret bool
		if tokens != nil {
			wantSecret, okSecret = tokens[accountID]
		}
		for entry := range set {
			if !okNode || entry.nodeID != wantNode {
				stale = append(stale, entry)
				continue
			}
			if tokens != nil && (!okSecret || subtle.ConstantTimeCompare([]byte(entry.secret), []byte(wantSecret)) != 1) {
				stale = append(stale, entry)
			}
		}
	}
	h.mu.Unlock()
	closeAccountProxyEntries(stale)
}

func (h *accountProxyHandler) authenticate(r *http.Request) (accountID, secret string, status int) {
	raw := strings.TrimSpace(r.Header.Get("Proxy-Authorization"))
	if !strings.HasPrefix(raw, "Basic ") {
		return "", "", http.StatusProxyAuthRequired
	}
	decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(strings.TrimPrefix(raw, "Basic ")))
	if err != nil {
		return "", "", http.StatusProxyAuthRequired
	}
	user, pass, ok := strings.Cut(string(decoded), ":")
	if !ok {
		return "", "", http.StatusProxyAuthRequired
	}
	id, hasPrefix := strings.CutPrefix(user, accountProxyUserPrefix)
	if !hasPrefix || !validClaudeID(id) {
		return "", "", http.StatusForbidden
	}
	if !h.verifyCred(id, pass) {
		return "", "", http.StatusProxyAuthRequired
	}
	return id, pass, 0
}

func parseConnectTarget(hostPort string) (host string, port int, isLiteral bool, literal netip.Addr, err error) {
	h, pStr, err := net.SplitHostPort(hostPort)
	if err != nil {
		return "", 0, false, netip.Addr{}, errAccountProxyInvalid
	}
	p, err := strconv.Atoi(pStr)
	if err != nil || p < 1 || p > 65535 {
		return "", 0, false, netip.Addr{}, errAccountProxyInvalid
	}
	if addr, err := netip.ParseAddr(h); err == nil {
		if !isAllowedConnectIPv4(addr, p) {
			return "", 0, false, netip.Addr{}, errors.New("仅允许公网 IPv4 出口连接")
		}
		return h, p, true, addr, nil
	}
	clean := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(h)), ".")
	if !isValidMultiLabelFQDN(clean) {
		return "", 0, false, netip.Addr{}, errAccountProxyInvalid
	}
	return clean, p, false, netip.Addr{}, nil
}

func isValidMultiLabelFQDN(host string) bool {
	if len(host) < 3 || len(host) > 253 || !strings.Contains(host, ".") || strings.HasSuffix(host, ".localhost") {
		return false
	}
	labels := strings.Split(host, ".")
	for _, label := range labels {
		if len(label) == 0 || len(label) > 63 {
			return false
		}
		if label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-') {
				return false
			}
		}
	}
	return true
}

func unixNodeHTTPClient(sockPath string) *http.Client {
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	return &http.Client{
		Timeout: 12 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, "unix", sockPath)
			},
			DisableKeepAlives: true,
		},
	}
}

func resolveHostViaNode(ctx context.Context, sockPath, hostname string, port int) ([]netip.Addr, int, error) {
	q := new(dns.Msg)
	q.SetQuestion(dns.Fqdn(hostname), dns.TypeA)
	wire, err := q.Pack()
	if err != nil {
		return nil, http.StatusBadRequest, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://cage/dns", bytes.NewReader(wire))
	if err != nil {
		return nil, http.StatusBadGateway, err
	}
	req.Header.Set("Content-Type", "application/dns-message")
	client := unixNodeHTTPClient(sockPath)
	if tr, ok := client.Transport.(*http.Transport); ok {
		defer tr.CloseIdleConnections()
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, http.StatusBadGateway, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusForbidden {
		return nil, http.StatusForbidden, cage.ErrGateClosed
	}
	if resp.StatusCode != http.StatusOK {
		return nil, http.StatusBadGateway, fmt.Errorf("dns status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 65536))
	if err != nil {
		return nil, http.StatusBadGateway, err
	}
	ans := new(dns.Msg)
	if err := ans.Unpack(body); err != nil {
		return nil, http.StatusBadGateway, err
	}
	var addrs []netip.Addr
	for _, rr := range ans.Answer {
		a, ok := rr.(*dns.A)
		if !ok {
			continue
		}
		if ip, ok := netip.AddrFromSlice(a.A.To4()); ok && isAllowedConnectIPv4(ip, port) {
			addrs = append(addrs, ip)
			if len(addrs) >= accountProxyMaxDNSIPs {
				break
			}
		}
	}
	if len(addrs) == 0 {
		return nil, http.StatusBadGateway, errors.New("未解析到可用公网 IPv4 地址")
	}
	return addrs, http.StatusOK, nil
}

func dialNodeConnect(ctx context.Context, sockPath, dest string) (net.Conn, *bufio.Reader, int, error) {
	var d net.Dialer
	d.Timeout = 5 * time.Second
	conn, err := d.DialContext(ctx, "unix", sockPath)
	if err != nil {
		return nil, nil, http.StatusBadGateway, err
	}
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	stop := context.AfterFunc(ctx, func() {
		_ = conn.Close()
	})
	keepConn := false
	defer func() {
		if !keepConn {
			stop()
			_ = conn.Close()
		}
	}()
	req := "CONNECT " + dest + " HTTP/1.1\r\nHost: " + dest + "\r\n\r\n"
	if _, err := io.WriteString(conn, req); err != nil {
		return nil, nil, http.StatusBadGateway, err
	}
	reader := bufio.NewReaderSize(conn, 8192)
	statusLine, err := reader.ReadString('\n')
	if err != nil {
		return nil, nil, http.StatusBadGateway, err
	}
	parts := strings.SplitN(strings.TrimSpace(statusLine), " ", 3)
	if len(parts) < 2 || !strings.HasPrefix(parts[0], "HTTP/") {
		return nil, nil, http.StatusBadGateway, errors.New("节点代理响应无效")
	}
	code, err := strconv.Atoi(parts[1])
	if err != nil {
		return nil, nil, http.StatusBadGateway, errors.New("节点代理状态码无效")
	}
	headerBytes := len(statusLine)
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return nil, nil, http.StatusBadGateway, err
		}
		headerBytes += len(line)
		if headerBytes > 8192 {
			return nil, nil, http.StatusBadGateway, errors.New("节点代理响应头过长")
		}
		if line == "\r\n" || line == "\n" {
			break
		}
	}
	if code == http.StatusForbidden {
		return nil, nil, http.StatusForbidden, cage.ErrGateClosed
	}
	if code != http.StatusOK {
		return nil, nil, http.StatusBadGateway, fmt.Errorf("节点连接失败: %d", code)
	}
	if !stop() {
		if err := ctx.Err(); err != nil {
			return nil, nil, http.StatusBadGateway, err
		}
		return nil, nil, http.StatusBadGateway, errors.New("节点连接已取消")
	}
	_ = conn.SetDeadline(time.Time{})
	keepConn = true
	return conn, reader, http.StatusOK, nil
}

func (h *accountProxyHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodConnect {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	accountID, secret, authCode := h.authenticate(r)
	if authCode != 0 {
		if authCode == http.StatusProxyAuthRequired {
			w.Header().Set("Proxy-Authenticate", accountProxyAuthRealm)
			http.Error(w, "Proxy Authentication Required", http.StatusProxyAuthRequired)
			return
		}
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	hostname, port, isLiteral, literalAddr, err := parseConnectTarget(r.Host)
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	select {
	case h.slots <- struct{}{}:
		defer func() { <-h.slots }()
	default:
		http.Error(w, "too many connections", http.StatusServiceUnavailable)
		return
	}
	nodeID, err := h.resolveNode(accountID)
	if err != nil || nodeID == "" {
		http.Error(w, "account has no bound proxy node", http.StatusForbidden)
		return
	}
	connCtx, connCancel := context.WithCancel(r.Context())
	entry := &accountProxyConn{
		accountID: accountID,
		nodeID:    nodeID,
		secret:    secret,
		cancel:    connCancel,
	}
	h.registerConn(entry)
	defer func() {
		h.unregisterConn(entry)
		entry.close()
	}()
	// Re-check credentials and node binding after registering so concurrent
	// revocation cannot race past in-flight connection setup.
	if !h.verifyCred(accountID, secret) {
		w.Header().Set("Proxy-Authenticate", accountProxyAuthRealm)
		http.Error(w, "Proxy Authentication Required", http.StatusProxyAuthRequired)
		return
	}
	if curNode, curErr := h.resolveNode(accountID); curErr != nil || curNode != nodeID {
		http.Error(w, "account route changed", http.StatusForbidden)
		return
	}
	if connCtx.Err() != nil {
		http.Error(w, "closed", http.StatusForbidden)
		return
	}
	sockPath, err := h.prepareNode(connCtx, nodeID)
	if err != nil || sockPath == "" {
		if errors.Is(err, cage.ErrGateClosed) || connCtx.Err() != nil {
			http.Error(w, "closed", http.StatusForbidden)
			return
		}
		http.Error(w, "node unavailable", http.StatusBadGateway)
		return
	}
	var addrs []netip.Addr
	if isLiteral {
		addrs = []netip.Addr{literalAddr}
	} else {
		var dnsStatus int
		addrs, dnsStatus, err = resolveHostViaNode(connCtx, sockPath, hostname, port)
		if err != nil {
			http.Error(w, "DNS failed", dnsStatus)
			return
		}
	}
	var upstream net.Conn
	var upstreamReader *bufio.Reader
	lastStatus := http.StatusBadGateway
	for _, addr := range addrs {
		dest := net.JoinHostPort(addr.String(), strconv.Itoa(port))
		conn, reader, status, dialErr := dialNodeConnect(connCtx, sockPath, dest)
		if dialErr == nil {
			upstream = conn
			upstreamReader = reader
			break
		}
		lastStatus = status
		if status == http.StatusForbidden {
			http.Error(w, "closed", http.StatusForbidden)
			return
		}
	}
	if upstream == nil {
		http.Error(w, "unavailable", lastStatus)
		return
	}
	defer upstream.Close()
	if !entry.attach(upstream) || connCtx.Err() != nil || !h.verifyCred(accountID, secret) {
		http.Error(w, "closed", http.StatusForbidden)
		return
	}
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "hijack unsupported", http.StatusInternalServerError)
		return
	}
	peer, peerBuf, err := hijacker.Hijack()
	if err != nil {
		return
	}
	defer peer.Close()
	if !entry.attach(peer) || connCtx.Err() != nil {
		return
	}

	_ = peer.SetDeadline(time.Time{})
	if _, err := io.WriteString(peerBuf, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil || peerBuf.Flush() != nil {
		return
	}
	if n := upstreamReader.Buffered(); n > 0 {
		buf := make([]byte, n)
		if _, err := io.ReadFull(upstreamReader, buf); err != nil {
			return
		}
		if _, err := peer.Write(buf); err != nil {
			return
		}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, copyErr := io.Copy(upstream, peerBuf.Reader)
		if cw, ok := upstream.(interface{ CloseWrite() error }); copyErr == nil && ok {
			if cw.CloseWrite() == nil {
				return
			}
		}
		_ = upstream.Close()
	}()
	_, _ = io.Copy(peer, upstream)
	_ = peer.Close()
	_ = upstream.Close()
	<-done
}

func validAccountProxySecret(secret string) bool {
	if len(secret) != accountProxySecretHexLen || strings.ToLower(secret) != secret {
		return false
	}
	_, err := hex.DecodeString(secret)
	return err == nil
}

func generateAccountProxySecret() (string, error) {
	var raw [accountProxySecretHexLen / 2]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

func (s *Server) accountProxyTokensPath() string {
	return filepath.Join(s.profile, accountProxyTokensFile)
}

func (s *Server) blacklistAccountProxySecretLocked(accountID, secret string) {
	if !validClaudeID(accountID) || !validAccountProxySecret(secret) {
		return
	}
	if s.accountProxyRevokedSecrets == nil {
		s.accountProxyRevokedSecrets = make(map[string]map[string]struct{})
	}
	if s.accountProxyRevokedSecrets[accountID] == nil {
		s.accountProxyRevokedSecrets[accountID] = make(map[string]struct{})
	}
	s.accountProxyRevokedSecrets[accountID][secret] = struct{}{}
}

func (s *Server) isAccountProxySecretBlacklistedLocked(accountID, secret string) bool {
	if s.accountProxyRevokedSecrets == nil {
		return false
	}
	_, revoked := s.accountProxyRevokedSecrets[accountID][secret]
	return revoked
}

func (s *Server) recordAccountProxyRevocationLocked(ids []string, activeSecrets map[string][]string, rotateAll bool) {
	if s.accountProxyPendingRevoke == nil {
		s.accountProxyPendingRevoke = make(map[string]struct{})
	}
	if rotateAll {
		s.accountProxyPendingRotateAll = true
		for id, secret := range s.accountProxyLastTokens {
			s.accountProxyPendingRevoke[id] = struct{}{}
			s.blacklistAccountProxySecretLocked(id, secret)
		}
		for id, secrets := range activeSecrets {
			s.accountProxyPendingRevoke[id] = struct{}{}
			for _, secret := range secrets {
				s.blacklistAccountProxySecretLocked(id, secret)
			}
		}
		for id := range s.accountProxyKnownIDs {
			s.accountProxyPendingRevoke[id] = struct{}{}
		}
	}
	for _, id := range ids {
		if !validClaudeID(id) {
			continue
		}
		s.accountProxyPendingRevoke[id] = struct{}{}
		if secret := s.accountProxyLastTokens[id]; secret != "" {
			s.blacklistAccountProxySecretLocked(id, secret)
		}
		for _, secret := range activeSecrets[id] {
			s.blacklistAccountProxySecretLocked(id, secret)
		}
	}
}

func (s *Server) generateFreshAccountProxySecretLocked(accountID, avoid string) (string, error) {
	for i := 0; i < 8; i++ {
		tok, err := generateAccountProxySecret()
		if err != nil {
			return "", err
		}
		if tok == avoid || s.isAccountProxySecretBlacklistedLocked(accountID, tok) {
			continue
		}
		return tok, nil
	}
	return "", errors.New("无法生成新的账号代理凭据")
}

func (s *Server) readAccountProxyTokensLocked() (map[string]string, bool, error) {
	path := s.accountProxyTokensPath()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return map[string]string{}, false, nil
	}
	if err != nil {
		return nil, true, err
	}
	var store accountProxyTokenStore
	if err := json.Unmarshal(data, &store); err != nil {
		return nil, true, err
	}
	clean := make(map[string]string, len(store.Tokens))
	if s.accountProxyKnownIDs == nil {
		s.accountProxyKnownIDs = make(map[string]struct{})
	}
	if s.accountProxyLastTokens == nil {
		s.accountProxyLastTokens = make(map[string]string)
	}
	for id, secret := range store.Tokens {
		if validClaudeID(id) && validAccountProxySecret(secret) {
			clean[id] = secret
			s.accountProxyKnownIDs[id] = struct{}{}
			if !s.isAccountProxySecretBlacklistedLocked(id, secret) {
				s.accountProxyLastTokens[id] = secret
			}
		}
	}
	return clean, true, nil
}

func (s *Server) writeAccountProxyTokensLocked(tokens map[string]string) error {
	if tokens == nil {
		tokens = map[string]string{}
	}
	payload, err := json.MarshalIndent(accountProxyTokenStore{Tokens: tokens}, "", "  ")
	if err != nil {
		return err
	}
	payload = append(payload, '\n')
	tmp, err := os.CreateTemp(s.profile, ".account-proxy-tokens-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := host.ProtectFile(tmp.Name()); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(payload); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), s.accountProxyTokensPath()); err != nil {
		return err
	}
	_ = os.Remove(filepath.Join(s.profile, legacyAccountProxyTokenFile))
	return nil
}

func (s *Server) eligibleAccountProxyNodes(list claudeAccountList) (map[string]string, error) {
	allowed := make(map[string]string)
	if !s.accountNetworksSupported() {
		return allowed, nil
	}
	store, err := managedproxy.Load(s.profile)
	if err != nil {
		return nil, err
	}
	for _, a := range list.Accounts {
		if (a.Source != "managed" && a.Source != "default") || !validClaudeID(a.ID) || !a.Enabled || a.ProxyNodeID == "" {
			continue
		}
		if _, err := store.NodeEndpoint(a.ProxyNodeID); err != nil {
			continue
		}
		allowed[a.ID] = a.ProxyNodeID
	}
	return allowed, nil
}

func (s *Server) syncAccountProxyTokens(allowed map[string]string, rotateAccountID string) (map[string]string, error) {
	s.accountProxyTokensMu.Lock()
	defer s.accountProxyTokensMu.Unlock()
	existing, exists, err := s.readAccountProxyTokensLocked()
	if err != nil {
		return nil, err
	}
	if s.accountProxyKnownIDs == nil {
		s.accountProxyKnownIDs = make(map[string]struct{})
	}
	rotateAll := rotateAccountID == "*" || s.accountProxyPendingRotateAll
	next := make(map[string]string, len(allowed))
	changed := !exists || rotateAll
	for id, tok := range existing {
		if _, ok := allowed[id]; !ok {
			s.blacklistAccountProxySecretLocked(id, tok)
			changed = true
		}
	}
	for id := range allowed {
		s.accountProxyKnownIDs[id] = struct{}{}
		tok, ok := existing[id]
		_, pending := s.accountProxyPendingRevoke[id]
		revoked := ok && s.isAccountProxySecretBlacklistedLocked(id, tok)
		rotateThis := rotateAll || rotateAccountID == id || pending || !ok || revoked
		if !rotateThis {
			next[id] = tok
			continue
		}
		if ok {
			s.blacklistAccountProxySecretLocked(id, tok)
		}
		newTok, genErr := s.generateFreshAccountProxySecretLocked(id, tok)
		if genErr != nil {
			return nil, genErr
		}
		next[id] = newTok
		changed = true
	}
	if !changed && len(existing) != len(next) {
		changed = true
	}
	if !changed {
		if _, statErr := os.Stat(filepath.Join(s.profile, legacyAccountProxyTokenFile)); statErr == nil {
			changed = true
		}
	}
	if changed {
		if err := s.writeAccountProxyTokensLocked(next); err != nil {
			return nil, err
		}
	}
	s.accountProxyLastTokens = maps.Clone(next)
	if rotateAll {
		if s.accountProxyPendingRevoke == nil {
			s.accountProxyPendingRevoke = make(map[string]struct{})
		}
		for id := range s.accountProxyKnownIDs {
			if _, ok := allowed[id]; !ok {
				s.accountProxyPendingRevoke[id] = struct{}{}
			}
		}
	}
	for id := range allowed {
		delete(s.accountProxyPendingRevoke, id)
	}
	s.accountProxyPendingRotateAll = false
	return maps.Clone(next), nil
}

func (s *Server) ensureAccountProxyTokens(allowed map[string]string) (map[string]string, error) {
	return s.syncAccountProxyTokens(allowed, "")
}

func (s *Server) rotateAccountProxyTokens(allowed map[string]string, targetAccountID string) (map[string]string, error) {
	scope := targetAccountID
	if scope == "" {
		scope = "*"
	}
	return s.syncAccountProxyTokens(allowed, scope)
}

func (s *Server) verifyAccountProxyCredential(accountID, secret string) bool {
	if !validClaudeID(accountID) || !validAccountProxySecret(secret) {
		return false
	}
	s.accountProxyTokensMu.Lock()
	if s.accountProxyPendingRotateAll || s.isAccountProxySecretBlacklistedLocked(accountID, secret) {
		s.accountProxyTokensMu.Unlock()
		return false
	}
	if _, pending := s.accountProxyPendingRevoke[accountID]; pending {
		s.accountProxyTokensMu.Unlock()
		return false
	}
	tokens, exists, err := s.readAccountProxyTokensLocked()
	s.accountProxyTokensMu.Unlock()
	if err != nil || !exists {
		return false
	}
	expected, ok := tokens[accountID]
	if !ok {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(secret), []byte(expected)) == 1
}

func (s *Server) resolveAccountProxyNode(accountID string) (string, error) {
	if !s.accountNetworksSupported() {
		return "", errUnsupportedAccountNetwork
	}
	a, err := s.accountForRoute(accountID)
	if err != nil {
		return "", err
	}
	if a.Source != "managed" && a.Source != "default" {
		return "", errAccountProxyDisabled
	}
	if !a.Enabled {
		return "", errAccountProxyDisabled
	}
	if a.ProxyNodeID == "" {
		return "", errAccountProxyUnbound
	}
	if err := s.validateAccountNode(a.ProxyNodeID); err != nil {
		return "", err
	}
	return a.ProxyNodeID, nil
}

func (s *Server) prepareAccountProxyNode(ctx context.Context, nodeID string) (string, error) {
	if s.accountProxyPrepareNode != nil {
		return s.accountProxyPrepareNode(ctx, nodeID)
	}
	gate, err := cage.OpenGateClient(s.instanceDir())
	if err != nil {
		return "", err
	}
	return gate.PrepareAccountNode(ctx, nodeID)
}

func (s *Server) currentRunningAccountProxy() *accountProxy {
	s.mu.Lock()
	current := s.accountProxy
	s.mu.Unlock()
	if current == nil {
		return nil
	}
	select {
	case <-current.done:
		return nil
	default:
		return current
	}
}

func (s *Server) closeAccountProxyActive() {
	if current := s.currentRunningAccountProxy(); current != nil {
		current.handler.closeActive()
	}
}

// reconcileAccountProxy keeps per-account credentials and active tunnels aligned
// with the saved registry snapshot (must not lock s.claudeAccounts.mu).
// Even when reading or writing account-proxy-tokens.json fails, revoked or
// reassigned connections are still terminated immediately and revoked accounts
// are marked pending so restored backups cannot revive old credentials.
func (s *Server) reconcileAccountProxy(list claudeAccountList) {
	current := s.currentRunningAccountProxy()
	var activeSecrets map[string][]string
	if current != nil {
		activeSecrets = current.handler.activeAccountSecrets()
	}
	allowed, err := s.eligibleAccountProxyNodes(list)
	if err != nil {
		diagnostics.Log("warn", "account-proxy", fmt.Sprintf("load proxy store failed, closing active connections: %v", err))
		if current != nil {
			current.handler.closeActive()
		}
		return
	}

	s.accountProxyTokensMu.Lock()
	_, statErr := os.Lstat(s.accountProxyTokensPath())
	pathPresent := statErr == nil || !os.IsNotExist(statErr)
	hasTrackedState := current != nil || pathPresent || s.accountProxyPendingRotateAll || len(s.accountProxyPendingRevoke) > 0 || len(s.accountProxyKnownIDs) > 0
	if !hasTrackedState {
		s.accountProxyTokensMu.Unlock()
		return
	}
	if s.accountProxyKnownIDs == nil {
		s.accountProxyKnownIDs = make(map[string]struct{})
	}
	revokedSet := make(map[string]struct{})
	for _, a := range list.Accounts {
		if !validClaudeID(a.ID) {
			continue
		}
		s.accountProxyKnownIDs[a.ID] = struct{}{}
		if _, ok := allowed[a.ID]; !ok {
			revokedSet[a.ID] = struct{}{}
		}
	}
	for id := range activeSecrets {
		if _, ok := allowed[id]; !ok {
			revokedSet[id] = struct{}{}
		}
	}
	for id := range s.accountProxyKnownIDs {
		if _, ok := allowed[id]; !ok {
			revokedSet[id] = struct{}{}
		}
	}
	if len(revokedSet) > 0 {
		revokedIDs := make([]string, 0, len(revokedSet))
		for id := range revokedSet {
			revokedIDs = append(revokedIDs, id)
		}
		s.recordAccountProxyRevocationLocked(revokedIDs, activeSecrets, false)
	}
	s.accountProxyTokensMu.Unlock()

	tokens, tokenErr := s.ensureAccountProxyTokens(allowed)
	if tokenErr != nil {
		diagnostics.Log("warn", "account-proxy", fmt.Sprintf("reconcile error=%v", tokenErr))
		if current != nil {
			current.handler.reconcile(allowed, nil)
		}
		return
	}
	if current != nil {
		current.handler.reconcile(allowed, tokens)
	}
}

func (s *Server) reconcileAccountProxyFromDisk() {
	s.claudeAccounts.mu.Lock()
	list, err := s.loadClaudeAccounts()
	s.claudeAccounts.mu.Unlock()
	if err != nil {
		return
	}
	s.reconcileAccountProxy(list)
}

func (s *Server) prepareAccountProxyForward(ctx context.Context) error {
	release, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := s.sshCommand(release, "-T", s.sshTarget(), "--", "exec /bin/sh")
	cmd.Stdin = strings.NewReader(fmt.Sprintf(hostToolsReleaseScript, accountProxyPort))
	return cmd.Run()
}

func (s *Server) ensureAccountProxy() {
	if !s.accountNetworksSupported() {
		return
	}
	s.accountProxyMu.Lock()
	defer s.accountProxyMu.Unlock()
	s.mu.Lock()
	enabled, closing, ready, current := s.preferences.AccountProxy, s.closing, s.ready, s.accountProxy
	s.mu.Unlock()
	if closing || !enabled || !ready {
		s.closeAccountProxyLocked()
		return
	}
	if current != nil {
		select {
		case <-current.done:
			s.closeAccountProxyLocked()
		default:
			return
		}
	}
	if err := s.startAccountProxyLocked(); err != nil {
		diagnostics.Log("warn", "account-proxy", fmt.Sprintf("start error=%v", err))
	}
}

func (s *Server) startAccountProxyLocked() error {
	s.claudeAccounts.mu.Lock()
	list, err := s.loadClaudeAccounts()
	s.claudeAccounts.mu.Unlock()
	if err != nil {
		return err
	}
	allowed, err := s.eligibleAccountProxyNodes(list)
	if err != nil {
		return err
	}
	if _, err := s.ensureAccountProxyTokens(allowed); err != nil {
		return err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	handler := newAccountProxyHandler(s.verifyAccountProxyCredential, s.resolveAccountProxyNode, s.prepareAccountProxyNode)
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		MaxHeaderBytes:    8192,
	}
	ctx, cancel := context.WithCancel(s.lifetimeContext())
	if err := s.prepareAccountProxyForward(ctx); err != nil {
		cancel()
		_ = ln.Close()
		return fmt.Errorf("prepare account proxy forward: %w", err)
	}
	forward := fmt.Sprintf("127.0.0.1:%d:%s", accountProxyPort, ln.Addr().String())
	cmd := s.sshCommandWithForwarding(ctx, "-o", "ExitOnForwardFailure=yes", "-N", "-T", "-R", forward, s.sshTarget())
	cmd.Cancel = func() error {
		if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
			return cmd.Process.Kill()
		}
		return nil
	}
	cmd.WaitDelay = 3 * time.Second
	if err := cmd.Start(); err != nil {
		cancel()
		_ = ln.Close()
		return err
	}
	done := make(chan struct{})
	go func() { _ = srv.Serve(ln) }()
	go func() {
		defer close(done)
		err := cmd.Wait()
		_ = ln.Close()
		_ = srv.Close()
		handler.closeActive()
		diagnostics.Log("info", "account-proxy", fmt.Sprintf("forward ended stopped=%t error=%v", ctx.Err() != nil, err))
	}()
	proxy := &accountProxy{
		handler: handler,
		server:  srv,
		ln:      ln,
		cancel:  cancel,
		done:    done,
	}
	s.mu.Lock()
	shouldKeep := s.preferences.AccountProxy && s.ready && !s.closing && s.accountProxy == nil
	if shouldKeep {
		s.accountProxy = proxy
	}
	s.mu.Unlock()
	if !shouldKeep {
		proxy.close()
		return nil
	}
	diagnostics.Log("info", "account-proxy", fmt.Sprintf("started port=%d", accountProxyPort))
	return nil
}

func (s *Server) closeAccountProxyLocked() {
	s.mu.Lock()
	current := s.accountProxy
	s.accountProxy = nil
	s.mu.Unlock()
	if current != nil {
		current.close()
	}
}

func (s *Server) closeAccountProxy() {
	s.accountProxyMu.Lock()
	defer s.accountProxyMu.Unlock()
	s.closeAccountProxyLocked()
}

type accountProxyAccountView struct {
	ID          string `json:"id"`
	Number      uint32 `json:"number"`
	Name        string `json:"name"`
	Email       string `json:"email,omitempty"`
	Enabled     bool   `json:"enabled"`
	ProxyNodeID string `json:"proxy_node_id,omitempty"`
	ProxyURL    string `json:"proxy_url,omitempty"`
}

type accountProxyView struct {
	Enabled   bool                      `json:"enabled"`
	Running   bool                      `json:"running"`
	Supported bool                      `json:"supported"`
	Port      int                       `json:"port"`
	Accounts  []accountProxyAccountView `json:"accounts"`
}

func (s *Server) buildAccountProxyView(includeURL bool) (accountProxyView, error) {
	s.mu.Lock()
	enabled := s.preferences.AccountProxy
	running := s.accountProxy != nil
	if running {
		select {
		case <-s.accountProxy.done:
			running = false
		default:
		}
	}
	s.mu.Unlock()
	view := accountProxyView{
		Enabled:   enabled,
		Running:   running,
		Supported: s.accountNetworksSupported(),
		Port:      accountProxyPort,
		Accounts:  []accountProxyAccountView{},
	}
	s.claudeAccounts.mu.Lock()
	list, err := s.loadClaudeAccounts()
	s.claudeAccounts.mu.Unlock()
	if err != nil {
		return view, err
	}
	allowed, err := s.eligibleAccountProxyNodes(list)
	if err != nil {
		return view, err
	}
	var tokens map[string]string
	if enabled && includeURL {
		tokens, err = s.ensureAccountProxyTokens(allowed)
		if err != nil {
			return view, err
		}
	}
	for _, a := range list.Accounts {
		item := accountProxyAccountView{
			ID:          a.ID,
			Number:      a.Number,
			Name:        a.Name,
			Email:       a.Email,
			Enabled:     a.Enabled,
			ProxyNodeID: a.ProxyNodeID,
		}
		if enabled && includeURL {
			if _, ok := allowed[a.ID]; ok {
				if tok := tokens[a.ID]; tok != "" {
					item.ProxyURL = fmt.Sprintf("http://%s%s:%s@127.0.0.1:%d", accountProxyUserPrefix, a.ID, tok, accountProxyPort)
				}
			}
		}
		view.Accounts = append(view.Accounts, item)
	}
	return view, nil
}

func (s *Server) getAccountProxy(w http.ResponseWriter, r *http.Request) {
	view, err := s.buildAccountProxyView(s.hasPluginControlView(r))
	if err != nil {
		requestError(w, err)
		return
	}
	jsonReply(w, view)
}

func (s *Server) setAccountProxy(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enabled     *bool  `json:"enabled"`
		RotateToken bool   `json:"rotate_token"`
		AccountID   string `json:"account_id"`
	}
	if !readJSON(w, r, &body) {
		return
	}
	if !s.hasPluginControlView(r) {
		http.Error(w, "请在受信任的 Cage 窗口更改账号代理设置", http.StatusForbidden)
		return
	}
	if !s.accountNetworksSupported() {
		http.Error(w, "此环境不支持按账号代理", http.StatusConflict)
		return
	}
	targetAccountID := strings.TrimSpace(body.AccountID)
	if targetAccountID != "" && !validClaudeID(targetAccountID) {
		http.Error(w, "无效的 Claude 账号 ID", http.StatusBadRequest)
		return
	}
	if !s.op.TryLock() {
		http.Error(w, "环境正在执行其他操作，请稍后再试", http.StatusConflict)
		return
	}
	defer s.op.Unlock()

	s.mu.Lock()
	previous, ready, closing := s.preferences, s.ready, s.closing
	s.mu.Unlock()
	if closing {
		http.Error(w, "服务正在关闭", http.StatusServiceUnavailable)
		return
	}

	enabled := previous.AccountProxy
	if body.Enabled != nil && *body.Enabled != previous.AccountProxy {
		next := previous
		next.AccountProxy = *body.Enabled
		if err := writePrivate(filepath.Join(s.profile, "workbench.json"), next); err != nil {
			requestError(w, err)
			return
		}
		s.mu.Lock()
		s.preferences.AccountProxy = next.AccountProxy
		s.mu.Unlock()
		enabled = next.AccountProxy
	}
	// Capture active secrets before closing the proxy when rotating so
	// disabled+rotate failures also blacklist any just-closed session secrets.
	var preCloseActiveSecrets map[string][]string
	if body.RotateToken {
		if pre := s.currentRunningAccountProxy(); pre != nil {
			preCloseActiveSecrets = pre.handler.activeAccountSecrets()
		}
	}
	// Stop listener and close existing connections immediately once disabled,
	// before attempting token rotation, so rotation failures cannot leave
	// the proxy running.
	if !enabled {
		s.closeAccountProxy()
	}
	if body.RotateToken {
		current := s.currentRunningAccountProxy()
		activeSecrets := preCloseActiveSecrets
		if current != nil {
			activeSecrets = current.handler.activeAccountSecrets()
		}
		s.accountProxyTokensMu.Lock()
		if targetAccountID == "" {
			s.recordAccountProxyRevocationLocked(nil, activeSecrets, true)
		} else {
			s.recordAccountProxyRevocationLocked([]string{targetAccountID}, activeSecrets, false)
		}
		s.accountProxyTokensMu.Unlock()

		terminateTarget := func() {
			if current == nil {
				return
			}
			if targetAccountID == "" {
				current.handler.closeActive()
			} else {
				current.handler.closeAccount(targetAccountID)
			}
		}

		s.claudeAccounts.mu.Lock()
		list, err := s.loadClaudeAccounts()
		s.claudeAccounts.mu.Unlock()
		if err != nil {
			terminateTarget()
			requestError(w, err)
			return
		}
		allowed, err := s.eligibleAccountProxyNodes(list)
		if err != nil {
			terminateTarget()
			requestError(w, err)
			return
		}
		tokens, err := s.rotateAccountProxyTokens(allowed, targetAccountID)
		if err != nil {
			terminateTarget()
			requestError(w, err)
			return
		}
		if current != nil {
			current.handler.reconcile(allowed, tokens)
		}
	}
	if ready && enabled {
		s.ensureAccountProxy()
	}
	view, err := s.buildAccountProxyView(true)
	if err != nil {
		requestError(w, err)
		return
	}
	jsonReply(w, view)
}
