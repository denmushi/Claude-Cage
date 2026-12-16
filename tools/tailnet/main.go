// Cage's unprivileged Tailscale node. Run only inside the guest: its normal
// packet path enforces the selected proxy, public UDP denial and network pause.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	gliderssh "github.com/gliderlabs/ssh"
	"github.com/pkg/sftp"
	gossh "golang.org/x/crypto/ssh"
	"tailscale.com/client/local"
	"tailscale.com/envknob"
	"tailscale.com/ipn"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/tsnet"
)

const version = "1.104.5"

type settings struct {
	Enabled    bool                    `json:"enabled"`
	Keys       []string                `json:"keys"`
	ControlURL string                  `json:"control_url,omitempty"`
	Names      map[string]deviceRename `json:"device_names,omitempty"`
}

type deviceRename struct {
	// Name is the device name last given to the network; RenamedFrom, until
	// the user has seen it, the one it had before.
	Name        string `json:"name,omitempty"`
	RenamedFrom string `json:"renamed_from,omitempty"`
}
type request struct {
	Action     string  `json:"action"`
	Key        string  `json:"key,omitempty"`
	Host       string  `json:"host,omitempty"`
	Port       int     `json:"port,omitempty"`
	ControlURL *string `json:"control_url,omitempty"`
}
type peer struct {
	ID       string     `json:"id,omitempty"`
	Name     string     `json:"name"`
	Hostname string     `json:"hostname,omitempty"`
	OS       string     `json:"os,omitempty"`
	IP       string     `json:"ip"`
	Online   bool       `json:"online"`
	LastSeen *time.Time `json:"last_seen,omitempty"`
}
type state struct {
	Installed  bool           `json:"installed"`
	Version    string         `json:"version"`
	Enabled    bool           `json:"enabled"`
	Backend    string         `json:"backend"`
	ControlURL string         `json:"control_url,omitempty"`
	URL        string         `json:"auth_url,omitempty"`
	ReturnID   string         `json:"return_id,omitempty"`
	Name       string         `json:"name,omitempty"`
	Hostname   string         `json:"hostname,omitempty"`
	OS         string         `json:"os,omitempty"`
	Tailnet    string         `json:"tailnet,omitempty"`
	Account    string         `json:"account,omitempty"`
	Health     []string       `json:"health,omitempty"`
	IPs        []string       `json:"ips"`
	Peers      []peer         `json:"peers"`
	Keys       []string       `json:"keys"`
	User       string         `json:"user"`
	SSHPort    int            `json:"ssh_port"`
	Error      string         `json:"error,omitempty"`
	ProxyURL   string         `json:"proxy_url,omitempty"`
	Forwards   []forwardState `json:"forwards"`
	// RenamedFrom is the device's former name, once, after it was renamed.
	RenamedFrom string `json:"renamed_from,omitempty"`
}
type node struct {
	mu          sync.Mutex
	dir         string
	config      settings
	server      *tsnet.Server
	client      *local.Client
	ssh         *gliderssh.Server
	listener    net.Listener
	connections map[net.Conn]bool
	forwards    map[string]*tailnetForward
}

func dataPaths(home string) (current, former string) {
	return filepath.Join(home, ".config", "tailnet"), filepath.Join(home, ".config", "cage-tailnet")
}

// dataDir locates the running node's files for dial and browser callbacks.
func dataDir() string {
	home, _ := os.UserHomeDir()
	current, former := dataPaths(home)
	if _, err := os.Stat(current); os.IsNotExist(err) {
		if info, err := os.Stat(former); err == nil && info.IsDir() {
			return former
		}
	}
	return current
}

func openNodeLock(dir string) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(dir, "node.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := lockState(f); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// Keep the former lock for the node's lifetime so an older helper cannot
// start using the preserved copy of the same identity after migration.
func lockNodeData(home string) (string, func(), error) {
	current, former := dataPaths(home)
	var locks []*os.File
	release := func() {
		for i := len(locks) - 1; i >= 0; i-- {
			locks[i].Close()
		}
	}
	formerInfo, err := os.Stat(former)
	if err != nil && !os.IsNotExist(err) {
		return "", nil, err
	}
	if formerInfo != nil && formerInfo.IsDir() {
		lock, err := openNodeLock(former)
		if err != nil {
			return "", nil, err
		}
		locks = append(locks, lock)
		currentInfo, err := os.Stat(current)
		if os.IsNotExist(err) && copyStateDir(former, current) != nil {
			return former, release, nil
		}
		if currentInfo != nil && os.SameFile(formerInfo, currentInfo) {
			return current, release, nil
		}
	}
	if err := os.MkdirAll(current, 0700); err != nil {
		release()
		return "", nil, err
	}
	lock, err := openNodeLock(current)
	if err != nil {
		release()
		return "", nil, err
	}
	locks = append(locks, lock)
	return current, release, nil
}

// copyStateDir copies the folder from to to, by way of a temporary folder
// beside to that is checked against from before it takes to's name. Another
// process that got there first wins; its copy is used.
func copyStateDir(from, to string) error {
	from, err := filepath.EvalSymlinks(from)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(to), 0700); err != nil {
		return err
	}
	staging, err := os.MkdirTemp(filepath.Dir(to), filepath.Base(to)+".copy-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(staging)
	files := 0
	err = filepath.WalkDir(from, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(from, path)
		if err != nil || relative == "." {
			return err
		}
		if transientNodeFile(relative) {
			return nil
		}
		target := filepath.Join(staging, relative)
		info, err := entry.Info()
		switch {
		case err != nil:
			return err
		case entry.IsDir():
			return os.Mkdir(target, info.Mode().Perm()|0700)
		case !info.Mode().IsRegular():
			return fmt.Errorf("%s is not a regular file", path)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files++
		return writeSyncedFile(target, data, info.Mode().Perm())
	})
	if err != nil {
		return err
	}
	// Every file read back equal before the copy is used.
	checked := 0
	err = filepath.WalkDir(from, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		relative, _ := filepath.Rel(from, path)
		if transientNodeFile(relative) {
			return nil
		}
		original, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		copied, err := os.ReadFile(filepath.Join(staging, relative))
		if err != nil || !bytes.Equal(original, copied) {
			return fmt.Errorf("the copy of %s differs", relative)
		}
		checked++
		return nil
	})
	if err != nil || checked != files {
		return fmt.Errorf("the copy could not be checked: %v", err)
	}
	if err := protectStateDir(staging); err != nil {
		return err
	}
	if err := os.Rename(staging, to); err != nil {
		if _, exists := os.Stat(to); exists == nil {
			return nil
		}
		return err
	}
	return nil
}

func transientNodeFile(relative string) bool {
	return relative == "node.lock" || relative == "control.json"
}

func writeSyncedFile(path string, data []byte, mode os.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// deviceName is the name the device has on the network: this system's
// name, without the parts that only said how it was set up.
func deviceName() string {
	hostname, _ := os.Hostname()
	return deviceNameFrom(hostname)
}

func deviceNameFrom(hostname string) string {
	var parts []string
	for _, part := range strings.Split(strings.ToLower(hostname), "-") {
		if part != "" && part != "cage" && part != "lima" {
			parts = append(parts, part)
		}
	}
	if len(parts) == 0 {
		return "debian"
	}
	return strings.Join(parts, "-")
}

// formerDeviceName is the name earlier versions gave the device.
func formerDeviceName() string {
	hostname, _ := os.Hostname()
	return "cage-" + strings.TrimPrefix(hostname, "cage-")
}
func newNode(dir string) (*node, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	if err := protectStateDir(dir); err != nil {
		return nil, err
	}
	n := &node{dir: dir, connections: map[net.Conn]bool{}}
	b, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	disk := struct {
		*settings
		// Earlier helpers recorded the selected server's name here.
		deviceRename
	}{settings: &n.config}
	if err == nil {
		err = json.Unmarshal(b, &disk)
	}
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	// Fail closed on a corrupt or non-HTTPS control_url; never fall back to
	// the official service silently.
	controlURL, err := normalizeControlURL(n.config.ControlURL)
	if err != nil {
		return nil, err
	}
	n.config.ControlURL = controlURL
	if disk.deviceRename != (deviceRename{}) {
		if _, exists := n.config.Names[controlURL]; !exists {
			if n.config.Names == nil {
				n.config.Names = make(map[string]deviceRename)
			}
			n.config.Names[controlURL] = disk.deviceRename
		}
	}
	return n, nil
}
func (n *node) save() error {
	b, _ := json.Marshal(n.config)
	p := filepath.Join(n.dir, "settings.json.tmp")
	if err := os.WriteFile(p, b, 0600); err != nil {
		return err
	}
	return os.Rename(p, filepath.Join(n.dir, "settings.json"))
}

func (n *node) saveDeviceRename(rename deviceRename) error {
	names := n.config.Names
	if names == nil {
		names = make(map[string]deviceRename)
		n.config.Names = names
	}
	controlURL := n.config.ControlURL
	previous, present := names[controlURL]
	names[controlURL] = rename
	if err := n.save(); err != nil {
		if present {
			names[controlURL] = previous
		} else {
			delete(names, controlURL)
		}
		return err
	}
	return nil
}
func (n *node) start() error {
	if n.server != nil {
		return nil
	}
	dir, err := n.stateDir()
	if err != nil {
		return err
	}
	name, err := n.resolveDeviceName(dir)
	if err != nil {
		return err
	}
	configureLogUpload(n.config.ControlURL)
	s := &tsnet.Server{Dir: dir, Hostname: name, ControlURL: n.config.ControlURL, UserLogf: func(string, ...any) {}}
	return n.startServer(s)
}

// plainHostnameMarker marks a node identity created without the legacy cage- prefix.
const plainHostnameMarker = "hostname-plain"

func (n *node) resolveDeviceName(stateDir string) (string, error) {
	name := deviceName()
	rename := n.config.Names[n.config.ControlURL]
	if name != rename.Name {
		// A device that has been on the network under an earlier name is
		// renamed; the user is told once.
		previous := rename.Name
		if previous == "" {
			if _, err := os.Stat(filepath.Join(stateDir, "tailscaled.state")); err == nil {
				if _, err := os.Stat(filepath.Join(stateDir, plainHostnameMarker)); err == nil {
					host, _ := os.Hostname()
					previous = strings.TrimPrefix(strings.TrimSpace(host), "cage-")
					if previous == "" {
						previous = "linux"
					}
				} else {
					previous = formerDeviceName()
				}
			}
		}
		if previous != "" && previous != name {
			rename.RenamedFrom = previous
		}
		rename.Name = name
		if err := n.saveDeviceRename(rename); err != nil {
			return "", err
		}
	}
	return name, nil
}

// userNoLogs keeps a TS_NO_LOGS_NO_SUPPORT value set for this process by the
// user, restored when the official service is selected again.
var userNoLogs = os.Getenv("TS_NO_LOGS_NO_SUPPORT")

// configureLogUpload keeps a node on a self-hosted control server from
// uploading its logs to Tailscale's log service (log.tailscale.com): tsnet
// would otherwise start uploading before the control server's own settings
// arrive. It must run before the tsnet server starts.
func configureLogUpload(controlURL string) {
	if controlURL != "" {
		envknob.SetNoLogsNoSupport()
		return
	}
	envknob.Setenv("TS_NO_LOGS_NO_SUPPORT", userNoLogs)
}

func (n *node) startServer(s *tsnet.Server) error {
	if err := s.Start(); err != nil {
		return err
	}
	client, err := s.LocalClient()
	if err != nil {
		s.Close()
		return err
	}
	// Tailscale does not replace guest DNS, accept subnet routes or provide a public exit node.
	_, err = client.EditPrefs(context.Background(), &ipn.MaskedPrefs{Prefs: ipn.Prefs{WantRunning: true, CorpDNS: false, RouteAll: false}, WantRunningSet: true, CorpDNSSet: true, RouteAllSet: true})
	if err != nil {
		s.Close()
		return err
	}
	n.server, n.client = s, client
	listener, err := s.Listen("tcp", ":22")
	if err != nil {
		s.Close()
		n.server, n.client = nil, nil
		return err
	}
	n.listener = listener
	sshServer, err := n.sshServer()
	if err != nil {
		n.stop()
		return err
	}
	n.ssh = sshServer
	go func() { _ = sshServer.Serve(listener) }()
	return nil
}
func (n *node) stop() {
	n.closeForwards()
	if n.ssh != nil {
		_ = n.ssh.Close()
		n.ssh = nil
	}
	if n.listener != nil {
		_ = n.listener.Close()
		n.listener = nil
	}
	for c := range n.connections {
		_ = c.Close()
	}
	clear(n.connections)
	if n.server != nil {
		_ = n.server.Close()
		n.server, n.client = nil, nil
	}
}
func (n *node) snapshot(ctx context.Context) (state, error) {
	username := currentUser()
	out := state{Installed: true, Version: version, Enabled: n.config.Enabled, Backend: "Stopped", ControlURL: n.config.ControlURL, IPs: []string{}, Peers: []peer{}, Keys: n.config.Keys, User: username, SSHPort: 22,
		RenamedFrom: n.config.Names[n.config.ControlURL].RenamedFrom}
	if out.Keys == nil {
		out.Keys = []string{}
	}
	if n.client == nil {
		return out, nil
	}
	status, err := n.client.Status(ctx)
	if err != nil {
		return out, err
	}
	applyStatus(&out, status)
	if marker, err := os.ReadFile(filepath.Join(n.dir, "browser-return")); err == nil {
		out.ReturnID = string(marker)
	}
	out.Forwards = n.forwardsSnapshot()
	if out.Backend == "Running" {
		out.ProxyURL = n.proxyURL()
	}
	if err := n.writeSSHConfig(out.Peers); err != nil {
		out.Health = append(out.Health, "SSH 自动配置未完成，私网仍可使用："+err.Error())
	}
	return out, nil
}

func applyStatus(out *state, status *ipnstate.Status) {
	out.Backend, out.URL, out.Health = status.BackendState, status.AuthURL, append([]string(nil), status.Health...)
	if status.CurrentTailnet != nil {
		out.Tailnet = status.CurrentTailnet.Name
	}
	for _, ip := range status.TailscaleIPs {
		out.IPs = append(out.IPs, ip.String())
	}
	if status.Self != nil {
		out.Name = strings.TrimSuffix(status.Self.DNSName, ".")
		out.Hostname, out.OS = status.Self.HostName, status.Self.OS
		if user, ok := status.User[status.Self.UserID]; ok {
			out.Account = user.LoginName
		}
	}
	for _, p := range status.Peer {
		for _, ip := range p.TailscaleIPs {
			if ip.Is4() {
				name := strings.TrimSuffix(p.DNSName, ".")
				if name == "" {
					name = p.HostName
				}
				entry := peer{ID: string(p.ID), Name: name, Hostname: p.HostName, OS: p.OS, IP: ip.String(), Online: p.Online}
				if !p.LastSeen.IsZero() {
					seen := p.LastSeen
					entry.LastSeen = &seen
				}
				out.Peers = append(out.Peers, entry)
				break
			}
		}
	}
	slices.SortFunc(out.Peers, func(a, b peer) int {
		if a.Online != b.Online {
			if a.Online {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Name, b.Name)
	})
}
func currentUser() string {
	u, err := user.Current()
	if err != nil {
		return "cage"
	}
	return filepath.Base(strings.ReplaceAll(u.Username, `\`, "/"))
}
func (n *node) run(ctx context.Context, r request) (state, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	switch r.Action {
	case "status":
	case "open-service":
		if _, err := n.openForward(ctx, r.Host, r.Port); err != nil {
			return state{}, err
		}
	case "set-control-url":
		raw := ""
		if r.ControlURL != nil {
			raw = *r.ControlURL
		}
		normalized, err := normalizeControlURL(raw)
		if err != nil {
			return state{}, err
		}
		if normalized != n.config.ControlURL {
			n.stop()
			_ = n.writeSSHConfig(nil)
			n.config.ControlURL = normalized
			n.config.Enabled = false
			if err := n.save(); err != nil {
				return state{}, err
			}
		}
	case "connect", "login":
		if r.ControlURL != nil {
			normalized, err := normalizeControlURL(*r.ControlURL)
			if err != nil {
				return state{}, err
			}
			if normalized != n.config.ControlURL {
				n.stop()
				_ = n.writeSSHConfig(nil)
				n.config.ControlURL = normalized
				if err := n.save(); err != nil {
					return state{}, err
				}
			}
		}
		if err := n.start(); err != nil {
			return state{}, err
		}
		n.config.Enabled = true
		if err := n.save(); err != nil {
			n.stop()
			return state{}, err
		}
		status, err := n.client.Status(ctx)
		if err != nil {
			return state{}, err
		}
		if r.Action == "login" || !status.HaveNodeKey || status.BackendState == "NeedsLogin" {
			return n.interactiveLogin(ctx)
		}
	case "disconnect":
		n.config.Enabled = false
		if err := n.save(); err != nil {
			return state{}, err
		}
		n.stop()
		_ = n.writeSSHConfig(nil)
	case "logout":
		if n.client == nil {
			if err := n.start(); err != nil {
				return state{}, err
			}
		}
		if n.client != nil {
			if err := n.client.Logout(ctx); err != nil {
				return state{}, err
			}
		}
		n.config.Enabled = false
		if err := n.save(); err != nil {
			return state{}, err
		}
		n.stop()
		_ = n.writeSSHConfig(nil)
	case "add-key":
		key, comment, options, rest, err := gossh.ParseAuthorizedKey([]byte(strings.TrimSpace(r.Key)))
		if err != nil || len(options) != 0 || len(strings.TrimSpace(string(rest))) != 0 {
			return state{}, errors.New("请粘贴一条有效的 SSH 公钥，不支持私钥或 authorized_keys 限制选项")
		}
		canonical := strings.TrimSpace(string(gossh.MarshalAuthorizedKey(key)))
		if comment != "" {
			canonical += " " + strings.ReplaceAll(comment, "\n", "")
		}
		if len(n.config.Keys) >= 32 {
			return state{}, errors.New("最多保存 32 条 SSH 公钥")
		}
		for _, entry := range n.config.Keys {
			existing, _, _, _, _ := gossh.ParseAuthorizedKey([]byte(entry))
			if existing != nil && string(existing.Marshal()) == string(key.Marshal()) {
				return n.snapshot(ctx)
			}
		}
		n.config.Keys = append(n.config.Keys, canonical)
		if err := n.save(); err != nil {
			return state{}, err
		}
	case "remove-key":
		n.config.Keys = slices.DeleteFunc(n.config.Keys, func(k string) bool { return k == r.Key })
		if err := n.save(); err != nil {
			return state{}, err
		}
	case "acknowledge-rename":
		rename := n.config.Names[n.config.ControlURL]
		if rename.RenamedFrom != "" {
			rename.RenamedFrom = ""
			if err := n.saveDeviceRename(rename); err != nil {
				return state{}, err
			}
		}
	default:
		return state{}, errors.New("Tailscale 操作无效")
	}
	return n.snapshot(ctx)
}

// Subscribe before requesting login so an immediately reissued URL is received.
func (n *node) interactiveLogin(ctx context.Context) (state, error) {
	wait, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	watcher, err := n.client.WatchIPNBus(wait, 0)
	if err != nil {
		return state{}, err
	}
	defer watcher.Close()
	if err := n.client.StartLoginInteractive(ctx); err != nil {
		return state{}, err
	}
	var address string
	for {
		event, err := watcher.Next()
		if err != nil {
			if wait.Err() == context.DeadlineExceeded {
				break
			} // Slow control plane: status polling continues.
			return state{}, err
		}
		if event.BrowseToURL != nil && *event.BrowseToURL != "" {
			address = *event.BrowseToURL
			break
		}
		if event.State != nil && (*event.State == ipn.Running || *event.State == ipn.NeedsMachineAuth) {
			break
		}
	}
	value, err := n.snapshot(ctx)
	if address != "" && value.Backend != "Running" && value.Backend != "NeedsMachineAuth" {
		value.URL = address
	}
	return value, err
}
func (n *node) sshServer() (*gliderssh.Server, error) {
	forwarding := &gliderssh.ForwardedTCPHandler{}
	srv := &gliderssh.Server{
		PublicKeyHandler: func(ctx gliderssh.Context, key gliderssh.PublicKey) bool {
			if ctx.User() != currentUser() {
				return false
			}
			n.mu.Lock()
			defer n.mu.Unlock()
			for _, line := range n.config.Keys {
				allowed, _, _, _, err := gossh.ParseAuthorizedKey([]byte(line))
				if err == nil && gliderssh.KeysEqual(key, allowed) {
					return true
				}
			}
			return false
		},
		Handler: func(s gliderssh.Session) { runSession(s) },
		SubsystemHandlers: map[string]gliderssh.SubsystemHandler{"sftp": func(s gliderssh.Session) {
			server, err := sftp.NewServer(s)
			if err != nil {
				_ = s.Exit(1)
				return
			}
			defer server.Close()
			_ = server.Serve()
		}},
		LocalPortForwardingCallback:   func(gliderssh.Context, string, uint32) bool { return true },
		ReversePortForwardingCallback: func(gliderssh.Context, string, uint32) bool { return false },
		ChannelHandlers:               map[string]gliderssh.ChannelHandler{"session": gliderssh.DefaultSessionHandler, "direct-tcpip": gliderssh.DirectTCPIPHandler},
		RequestHandlers:               map[string]gliderssh.RequestHandler{"tcpip-forward": forwarding.HandleSSHRequest, "cancel-tcpip-forward": forwarding.HandleSSHRequest},
		IdleTimeout:                   30 * time.Minute, MaxTimeout: 24 * time.Hour,
	}
	path := filepath.Join(n.dir, "ssh_host_ed25519_key")
	if _, err := os.Stat(path); os.IsNotExist(err) {
		key, err := generateHostKey()
		if err == nil {
			err = os.WriteFile(path, key, 0600)
		}
		if err != nil {
			return nil, err
		}
	}
	if err := srv.SetOption(gliderssh.HostKeyFile(path)); err != nil {
		return nil, err
	}
	return srv, nil
}
func command(ctx context.Context, command string) *exec.Cmd {
	if runtime.GOOS == "windows" {
		shell := filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
		if command == "" {
			return exec.CommandContext(ctx, shell, "-NoLogo")
		}
		return exec.CommandContext(ctx, shell, "-NoLogo", "-NonInteractive", "-Command", command)
	}
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/bash"
	}
	if command == "" {
		return exec.CommandContext(ctx, shell, "-l")
	}
	return exec.CommandContext(ctx, shell, "-lc", command)
}
func runSession(s gliderssh.Session) {
	cmd := command(s.Context(), s.RawCommand())
	home, _ := os.UserHomeDir()
	cmd.Dir = home
	cmd.Env = append(os.Environ(), "TERM=xterm-256color")
	code := runTerminal(s, cmd)
	_ = s.Exit(code)
}
func (n *node) writeSSHConfig(peers []peer) error {
	var b strings.Builder
	if len(peers) > 0 {
		b.WriteString("# Managed by the Tailscale helper. Only known tailnet devices use this transport.\nHost")
		for _, p := range peers {
			b.WriteString(" " + p.IP)
			if safeHost(p.Name) {
				b.WriteString(" " + p.Name)
				short, _, _ := strings.Cut(p.Name, ".")
				if safeHost(short) {
					b.WriteString(" " + short)
				}
			}
		}
		exe, _ := os.Executable()
		exe = filepath.ToSlash(exe)
		b.WriteString("\n  ProxyCommand \"" + strings.ReplaceAll(exe, `"`, `\"`) + "\" dial %h %p\nHost *\n")
	}
	previous, _ := os.ReadFile(filepath.Join(n.dir, "ssh_config"))
	if string(previous) != b.String() {
		if err := os.WriteFile(filepath.Join(n.dir, "ssh_config"), []byte(b.String()), 0600); err != nil {
			return err
		}
	}
	home, _ := os.UserHomeDir()
	sshDir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(sshDir, 0700); err != nil {
		return err
	}
	path := filepath.Join(sshDir, "config")
	includeLine := func(dir string) string {
		return "Include \"" + filepath.ToSlash(filepath.Join(dir, "ssh_config")) + "\""
	}
	_, former := dataPaths(home)
	include, formerInclude := includeLine(n.dir), includeLine(former)
	existing, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	// An include of the folder's former name goes; the folder itself stays.
	var kept []string
	hasInclude := false
	for _, line := range strings.SplitAfter(string(existing), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == formerInclude && formerInclude != include {
			continue
		}
		hasInclude = hasInclude || trimmed == include
		kept = append(kept, line)
	}
	rest := strings.Join(kept, "")
	if !hasInclude {
		rest = include + "\n" + rest
	}
	if rest != string(existing) {
		return os.WriteFile(path, []byte(rest), 0600)
	}
	return nil
}
func safeHost(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '-') {
			return false
		}
	}
	return true
}

// Protocol handlers signal navigation only. The control plane owns authentication.
func recordBrowserReturn(dir string) error {
	marker, err := os.CreateTemp(dir, "browser-return-*")
	if err != nil {
		return err
	}
	defer os.Remove(marker.Name())
	_, err = marker.WriteString(filepath.Base(marker.Name()))
	closeErr := marker.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(marker.Name(), filepath.Join(dir, "browser-return"))
}

func main() {
	if len(os.Args) == 2 && os.Args[1] == "--browser-return" {
		if err := recordBrowserReturn(dataDir()); err != nil {
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "dial" {
		if len(os.Args) != 4 {
			os.Exit(2)
		}
		if err := dial(os.Args[2], os.Args[3]); err != nil {
			if errors.Is(err, errNodeNotRunning) {
				fmt.Fprintln(os.Stderr, "Tailscale 尚未启动，请启动后重试")
			} else {
				fmt.Fprintln(os.Stderr, "Tailscale 连接失败，请检查私网连接与目标 SSH 服务")
			}
			os.Exit(1)
		}
		return
	}
	asMCP := len(os.Args) == 2 && os.Args[1] == "mcp"
	home, _ := os.UserHomeDir()
	var dir string
	var release func()
	// A reloaded MCP server may start while the previous node is stopping.
	for attempt := 0; ; attempt++ {
		var err error
		dir, release, err = lockNodeData(home)
		if err == nil {
			break
		}
		if !asMCP || attempt >= 40 {
			os.Exit(1)
		}
		time.Sleep(500 * time.Millisecond)
	}
	defer release()
	n, err := newNode(dir)
	if err != nil {
		os.Exit(1)
	}
	// Never inherit a host or environment auth key or control server override.
	for _, key := range []string{"TS_AUTHKEY", "TS_AUTH_KEY", "TS_CLIENT_SECRET", "TS_CLIENT_ID", "TSNET_FORCE_LOGIN", "TS_CONTROL_URL"} {
		_ = os.Unsetenv(key)
	}
	if n.config.Enabled {
		_ = n.start()
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		os.Exit(1)
	}
	if err = n.serveDial(listener); err != nil {
		os.Exit(1)
	}
	defer listener.Close()
	defer os.Remove(filepath.Join(n.dir, "control.json"))
	defer func() { n.mu.Lock(); n.stop(); n.mu.Unlock() }()
	done := make(chan struct{})
	defer close(done)
	go func() {
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				_, _ = n.run(ctx, request{Action: "status"})
				cancel()
			}
		}
	}()
	// As an MCP server, for a page of its own; otherwise the line protocol
	// the workbench has always spoken.
	if asMCP {
		serveMCP(n, os.Stdin, os.Stdout)
		return
	}
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 4096), 16384)
	for scanner.Scan() {
		var r request
		var result state
		if err = json.Unmarshal(scanner.Bytes(), &r); err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			result, err = n.run(ctx, r)
			cancel()
		}
		if err != nil {
			result.Error = err.Error()
		}
		b, _ := json.Marshal(result)
		fmt.Println(string(b))
	}
}
