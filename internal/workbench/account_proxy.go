package workbench

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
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

	"github.com/miekg/dns"
	"github.com/sylvinus/agent-vm/internal/cage"
	"github.com/sylvinus/agent-vm/internal/diagnostics"
	"github.com/sylvinus/agent-vm/internal/host"
)

const (
	accountProxyPort       = 18963
	accountProxyTokenFile  = "account-proxy.token"
	accountProxyUserPrefix = "acct-"
	accountProxyMaxConns   = 128
	accountProxyMaxDNSIPs  = 4
)

var (
	errAccountProxyUnbound = errors.New("账号尚未绑定专属代理节点")
	errAccountProxyInvalid = errors.New("代理目标无效")
)

type accountProxy struct {
	token   string
	handler *accountProxyHandler
	server  *http.Server
	ln      net.Listener
	cancel  context.CancelFunc
	done    chan struct{}
}

func (p *accountProxy) close() {
	p.cancel()
	_ = p.ln.Close()
	_ = p.server.Close()
	p.handler.closeActive()
	<-p.done
}

type accountProxyHandler struct {
	resolveNode func(accountID string) (string, error)
	prepareNode func(ctx context.Context, nodeID string) (string, error)
	token       string
	slots       chan struct{}
	mu          sync.Mutex
	conns       map[net.Conn]struct{}
}

func newAccountProxyHandler(token string, resolveNode func(string) (string, error), prepareNode func(context.Context, string) (string, error)) *accountProxyHandler {
	return &accountProxyHandler{
		resolveNode: resolveNode,
		prepareNode: prepareNode,
		token:       token,
		slots:       make(chan struct{}, accountProxyMaxConns),
		conns:       make(map[net.Conn]struct{}),
	}
}

func (h *accountProxyHandler) track(c net.Conn) {
	h.mu.Lock()
	h.conns[c] = struct{}{}
	h.mu.Unlock()
}

func (h *accountProxyHandler) untrack(c net.Conn) {
	h.mu.Lock()
	delete(h.conns, c)
	h.mu.Unlock()
}

func (h *accountProxyHandler) closeActive() {
	h.mu.Lock()
	active := make([]net.Conn, 0, len(h.conns))
	for c := range h.conns {
		active = append(active, c)
	}
	h.mu.Unlock()
	for _, c := range active {
		_ = c.Close()
	}
}

func (h *accountProxyHandler) authenticate(r *http.Request) (accountID string, status int) {
	raw := strings.TrimSpace(r.Header.Get("Proxy-Authorization"))
	if !strings.HasPrefix(raw, "Basic ") {
		return "", http.StatusProxyAuthRequired
	}
	decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(strings.TrimPrefix(raw, "Basic ")))
	if err != nil {
		return "", http.StatusProxyAuthRequired
	}
	user, pass, ok := strings.Cut(string(decoded), ":")
	if !ok || subtle.ConstantTimeCompare([]byte(pass), []byte(h.token)) != 1 {
		return "", http.StatusProxyAuthRequired
	}
	id, hasPrefix := strings.CutPrefix(user, accountProxyUserPrefix)
	if !hasPrefix || !validClaudeID(id) {
		return "", http.StatusForbidden
	}
	return id, 0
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
		if addr.Is4In6() || !addr.Is4() {
			return "", 0, false, netip.Addr{}, errors.New("仅允许 IPv4 出口连接")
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

func resolveHostViaNode(ctx context.Context, sockPath, hostname string) ([]netip.Addr, int, error) {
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
		if ip, ok := netip.AddrFromSlice(a.A.To4()); ok && ip.Is4() {
			addrs = append(addrs, ip)
			if len(addrs) >= accountProxyMaxDNSIPs {
				break
			}
		}
	}
	if len(addrs) == 0 {
		return nil, http.StatusBadGateway, errors.New("未解析到可用 IPv4 地址")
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
	accountID, authCode := h.authenticate(r)
	if authCode != 0 {
		if authCode == http.StatusProxyAuthRequired {
			w.Header().Set("Proxy-Authenticate", `Basic realm="cage-account-proxy"`)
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
	sockPath, err := h.prepareNode(r.Context(), nodeID)
	if err != nil || sockPath == "" {
		if errors.Is(err, cage.ErrGateClosed) {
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
		addrs, dnsStatus, err = resolveHostViaNode(r.Context(), sockPath, hostname)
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
		conn, reader, status, dialErr := dialNodeConnect(r.Context(), sockPath, dest)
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
	h.track(peer)
	h.track(upstream)
	defer h.untrack(peer)
	defer h.untrack(upstream)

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

func (s *Server) generateAccountProxyToken() (string, error) {
	var raw [24]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	token := hex.EncodeToString(raw[:])
	path := filepath.Join(s.profile, accountProxyTokenFile)
	tmp, err := os.CreateTemp(s.profile, ".account-proxy-token-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	if err := host.ProtectFile(tmp.Name()); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if _, err := io.WriteString(tmp, token+"\n"); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return "", err
	}
	return token, nil
}

func (s *Server) accountProxyToken() (string, error) {
	path := filepath.Join(s.profile, accountProxyTokenFile)
	if data, err := os.ReadFile(path); err == nil {
		if token := strings.TrimSpace(string(data)); len(token) == 48 {
			if _, hexErr := hex.DecodeString(token); hexErr == nil {
				return token, nil
			}
		}
	} else if !os.IsNotExist(err) {
		return "", err
	}
	return s.generateAccountProxyToken()
}

func (s *Server) resolveAccountProxyNode(accountID string) (string, error) {
	a, err := s.accountForRoute(accountID)
	if err != nil {
		return "", err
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
	gate, err := cage.OpenGateClient(s.instanceDir())
	if err != nil {
		return "", err
	}
	return gate.PrepareAccountNode(ctx, nodeID)
}

func (s *Server) prepareAccountProxyForward(ctx context.Context) error {
	release, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := s.sshCommand(release, "-T", s.sshTarget(), "--", "exec /bin/sh")
	cmd.Stdin = strings.NewReader(fmt.Sprintf(hostToolsReleaseScript, accountProxyPort))
	return cmd.Run()
}

func (s *Server) ensureAccountProxy() {
	if s.clientOnly || !s.accountDesktopsSupported() {
		return
	}
	s.mu.Lock()
	enabled, closing, ready, current := s.preferences.AccountProxy, s.closing, s.ready, s.accountProxy
	s.mu.Unlock()
	if closing || !enabled || !ready {
		s.closeAccountProxy()
		return
	}
	if current != nil {
		select {
		case <-current.done:
			s.closeAccountProxy()
		default:
			return
		}
	}
	if err := s.startAccountProxy(); err != nil {
		diagnostics.Log("warn", "account-proxy", fmt.Sprintf("start error=%v", err))
	}
}

func (s *Server) startAccountProxy() error {
	token, err := s.accountProxyToken()
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	handler := newAccountProxyHandler(token, s.resolveAccountProxyNode, s.prepareAccountProxyNode)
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
		token:   token,
		handler: handler,
		server:  srv,
		ln:      ln,
		cancel:  cancel,
		done:    done,
	}
	s.mu.Lock()
	s.accountProxy = proxy
	s.mu.Unlock()
	diagnostics.Log("info", "account-proxy", fmt.Sprintf("started port=%d", accountProxyPort))
	return nil
}

func (s *Server) closeAccountProxy() {
	s.mu.Lock()
	current := s.accountProxy
	s.accountProxy = nil
	s.mu.Unlock()
	if current != nil {
		current.close()
	}
}

type accountProxyAccountView struct {
	ID          string `json:"id"`
	Number      uint32 `json:"number"`
	Name        string `json:"name"`
	Email       string `json:"email,omitempty"`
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
		Supported: !s.clientOnly && s.accountDesktopsSupported(),
		Port:      accountProxyPort,
		Accounts:  []accountProxyAccountView{},
	}
	var token string
	if enabled && includeURL {
		var err error
		token, err = s.accountProxyToken()
		if err != nil {
			return view, err
		}
	}
	list, err := s.loadClaudeAccounts()
	if err != nil {
		return view, err
	}
	for _, a := range list.Accounts {
		item := accountProxyAccountView{
			ID:          a.ID,
			Number:      a.Number,
			Name:        a.Name,
			Email:       a.Email,
			ProxyNodeID: a.ProxyNodeID,
		}
		if enabled && includeURL && token != "" && a.ProxyNodeID != "" {
			item.ProxyURL = fmt.Sprintf("http://%s%s:%s@127.0.0.1:%d", accountProxyUserPrefix, a.ID, token, accountProxyPort)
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
		Enabled     *bool `json:"enabled"`
		RotateToken bool  `json:"rotate_token"`
	}
	if !readJSON(w, r, &body) {
		return
	}
	if !s.hasPluginControlView(r) {
		http.Error(w, "请在受信任的 Cage 窗口更改账号代理设置", http.StatusForbidden)
		return
	}
	if s.clientOnly || !s.accountDesktopsSupported() {
		http.Error(w, "此环境不支持按账号代理", http.StatusConflict)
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
	}
	if body.RotateToken {
		if _, err := s.generateAccountProxyToken(); err != nil {
			requestError(w, err)
			return
		}
		s.closeAccountProxy()
	}
	if ready || !s.preferences.AccountProxy {
		s.ensureAccountProxy()
	}
	view, err := s.buildAccountProxyView(true)
	if err != nil {
		requestError(w, err)
		return
	}
	jsonReply(w, view)
}
