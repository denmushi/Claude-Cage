package managedproxy

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
)

// A protocol the bundled core must keep carrying. To cover another one, add a
// case: the server's listener and the node a user would import for it.
type protocolCase struct {
	name string
	// The server's Mihomo listener, without its name, address and port.
	listener string
	// The node as a user imports it: a share link or a YAML proxy. PORT stands
	// for the listener's port.
	node string
}

const (
	protocolHost     = "node.example.test"
	protocolUUID     = "9d0cb9d0-964f-4ef6-897d-6c6b3ccf9e68"
	protocolPassword = "regression-password"
	// A REALITY key pair made by the core's own generator for this test alone.
	protocolRealityPrivate = "WOWXb0VZpHkXLg4TklE43GiG6QJ3b9L8PrjsMpJK-WA"
	protocolRealityPublic  = "qUy4qjwmBeTJeDYRi04F1ctOGb_syDpeVxB644FNw38"
	protocolRealityShortID = "0123456789abcdef"
)

var protocolCases = []protocolCase{
	{
		name: "vless-reality-vision",
		listener: `type: vless
users: [{username: u, uuid: ` + protocolUUID + `, flow: xtls-rprx-vision}]
reality-config: {dest: REALITY_DEST, private-key: ` + protocolRealityPrivate + `, short-id: ["` + protocolRealityShortID + `"], server-names: [` + protocolHost + `]}`,
		node: "vless://" + protocolUUID + "@" + protocolHost + ":PORT?type=tcp&security=reality&flow=xtls-rprx-vision&fp=chrome&sni=" + protocolHost + "&pbk=" + protocolRealityPublic + "&sid=" + protocolRealityShortID + "#vless-reality-vision",
	},
	{
		// No client-fingerprint, as Shadowrocket and Surge export it: #1260.
		name: "vless-reality-no-fingerprint",
		listener: `type: vless
users: [{username: u, uuid: ` + protocolUUID + `, flow: xtls-rprx-vision}]
reality-config: {dest: REALITY_DEST, private-key: ` + protocolRealityPrivate + `, short-id: ["` + protocolRealityShortID + `"], server-names: [` + protocolHost + `]}`,
		node: `proxies:
  - {name: vless-reality-no-fingerprint, type: vless, server: ` + protocolHost + `, port: PORT, uuid: ` + protocolUUID + `, tls: true, servername: ` + protocolHost + `, network: tcp, flow: xtls-rprx-vision, reality-opts: {public-key: ` + protocolRealityPublic + `, short-id: "` + protocolRealityShortID + `"}}`,
	},
	{
		name: "vless-ws-tls",
		listener: `type: vless
users: [{username: u, uuid: ` + protocolUUID + `}]
ws-path: /tunnel
certificate: ./cert.pem
private-key: ./key.pem`,
		node: "vless://" + protocolUUID + "@" + protocolHost + ":PORT?type=ws&path=%2Ftunnel&security=tls&allowInsecure=1&sni=" + protocolHost + "#vless-ws-tls",
	},
	{
		// No client-fingerprint: the shape of issue 770.
		name: "vmess-grpc-tls",
		listener: `type: vmess
users: [{username: u, uuid: ` + protocolUUID + `, alterId: 0}]
grpc-service-name: GunService
certificate: ./cert.pem
private-key: ./key.pem`,
		node: `proxies:
  - {name: vmess-grpc-tls, type: vmess, server: ` + protocolHost + `, port: PORT, uuid: ` + protocolUUID + `, alterId: 0, cipher: auto, network: grpc, tls: true, servername: ` + protocolHost + `, skip-cert-verify: true, grpc-opts: {grpc-service-name: GunService}}`,
	},
	{
		name: "vmess-ws",
		listener: `type: vmess
users: [{username: u, uuid: ` + protocolUUID + `, alterId: 0}]
ws-path: /tunnel`,
		node: `proxies:
  - {name: vmess-ws, type: vmess, server: ` + protocolHost + `, port: PORT, uuid: ` + protocolUUID + `, alterId: 0, cipher: auto, network: ws, ws-opts: {path: /tunnel}}`,
	},
	{
		name: "trojan",
		listener: `type: trojan
users: [{username: u, password: ` + protocolPassword + `}]
certificate: ./cert.pem
private-key: ./key.pem`,
		node: "trojan://" + protocolPassword + "@" + protocolHost + ":PORT?allowInsecure=1&sni=" + protocolHost + "#trojan",
	},
	{
		name: "hysteria2",
		listener: `type: hysteria2
users: {u: ` + protocolPassword + `}
certificate: ./cert.pem
private-key: ./key.pem`,
		node: "hysteria2://" + protocolPassword + "@" + protocolHost + ":PORT?insecure=1&sni=" + protocolHost + "#hysteria2",
	},
	{
		name: "tuic",
		listener: `type: tuic
users: {` + protocolUUID + `: ` + protocolPassword + `}
certificate: ./cert.pem
private-key: ./key.pem
congestion-controller: bbr
alpn: [h3]`,
		node: "tuic://" + protocolUUID + ":" + protocolPassword + "@" + protocolHost + ":PORT?congestion_control=bbr&alpn=h3&allow_insecure=1&sni=" + protocolHost + "#tuic",
	},
	{
		name: "shadowsocks",
		listener: `type: shadowsocks
cipher: aes-256-gcm
password: ` + protocolPassword,
		node: `proxies:
  - {name: shadowsocks, type: ss, server: ` + protocolHost + `, port: PORT, cipher: aes-256-gcm, password: ` + protocolPassword + `}`,
	},
}

// Every protocol goes through Cage's importer and generated configuration,
// then through the bundled core to a server run by that same core. A core
// upgrade that stops carrying one of them fails here before it ships. This
// does not show what another server implementation, or a network between the
// two ends, makes of the same handshake.
func TestCoreCarriesEveryProtocol(t *testing.T) {
	if os.Getenv("CAGE_PROXY_INTEGRATION") != "1" {
		t.Skip("requires a test binary beside the bundled Mihomo")
	}
	core, err := CorePath()
	if err != nil {
		t.Fatal(err)
	}
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	t.Cleanup(target.Close)
	// REALITY borrows the handshake of a real TLS 1.3 site.
	borrowed := httptest.NewUnstartedServer(http.NotFoundHandler())
	borrowed.EnableHTTP2 = true
	borrowed.Config.ErrorLog = log.New(io.Discard, "", 0) // the borrowing itself ends in a handshake error
	borrowed.StartTLS()
	t.Cleanup(borrowed.Close)

	ports := map[string]int{}
	var reservations []func()
	listeners := []map[string]any{}
	for _, c := range protocolCases {
		port, release := reserveTestMixedPort(t)
		reservations = append(reservations, release)
		ports[c.name] = port
		listener := map[string]any{}
		if err := yaml.Unmarshal([]byte(strings.ReplaceAll(c.listener, "REALITY_DEST", borrowed.Listener.Addr().String())), &listener); err != nil {
			t.Fatal(c.name, err)
		}
		listener["name"], listener["listen"], listener["port"] = c.name, "127.0.0.1", ports[c.name]
		listeners = append(listeners, listener)
	}
	serverLog := startProtocolServer(t, core, listeners, reservations...)

	profile := t.TempDir()
	s, err := Load(profile)
	if err != nil {
		t.Fatal(err)
	}
	nodes := map[string]string{}
	for i, c := range protocolCases {
		node := strings.ReplaceAll(c.node, "PORT", fmt.Sprint(ports[c.name]))
		if err := s.Import(c.name, "", []byte(node), c.name, 0, ""); err != nil {
			t.Fatal(c.name, err)
		}
		nodes[c.name] = s.Sources[i].Nodes[0].ID
	}
	s.Selected, s.Port = nodes[protocolCases[0].name], 0
	prepareCoreSocket(t, profile)
	raw := localProtocolRuntime(t, s, profile)
	clientLog := startProtocolCore(t, core, Dir(profile), raw)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	waitForProtocol(t, "the generated configuration", func() bool {
		return API(ctx, profile, "GET", "/proxies/"+Group, nil, nil) == nil
	})

	for _, c := range protocolCases {
		t.Run(c.name, func(t *testing.T) {
			var result struct {
				Delay int `json:"delay"`
			}
			err := API(ctx, profile, "GET", "/proxies/"+nodes[c.name]+"/delay?timeout=5000&url="+url.QueryEscape(target.URL), nil, &result)
			if err != nil || result.Delay <= 0 {
				t.Errorf("the bundled core did not carry a request: %v\nclient:\n%s\nserver:\n%s", err, protocolLogTail(clientLog), protocolLogTail(serverLog))
			}
		})
	}
}

func localProtocolRuntime(t *testing.T, s Store, profile string) []byte {
	t.Helper()
	raw, err := s.Runtime(profile)
	if err != nil {
		t.Fatal(err)
	}
	// The importer refuses nodes on this machine, so only the generated
	// configuration of this test points the imported name at the local server.
	var config map[string]any
	if err := yaml.Unmarshal(raw, &config); err != nil {
		t.Fatal(err)
	}
	for _, proxy := range config["proxies"].([]any) {
		proxy.(map[string]any)["server"] = "127.0.0.1"
	}
	if raw, err = yaml.Marshal(config); err != nil {
		t.Fatal(err)
	}
	return raw
}

// Mihomo starts listening before it finishes loading providers. Until then it
// can accept a handshake and drop the request. A separate loopback tunnel
// checks forwarding without retrying any protocol under test or recording a
// visit to the destination used to verify the AnyTLS chain.
func startProtocolServer(t *testing.T, core string, listeners []map[string]any, reservations ...func()) string {
	t.Helper()
	dir := t.TempDir()
	writeProtocolCertificate(t, dir)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(target.Close)
	port, releaseProbe := reserveTestMixedPort(t)
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	config, err := yaml.Marshal(map[string]any{
		"mode": "rule", "ipv6": false, "log-level": "debug",
		"listeners": listeners, "rules": []string{"MATCH,DIRECT"},
		"tunnels": []string{"tcp," + addr + "," + target.Listener.Addr().String()},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, release := range reservations {
		release()
	}
	releaseProbe()
	path := startProtocolCore(t, core, dir, config)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("protocol server log:\n%s", protocolLogTail(path))
		}
	})
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: time.Second}
	waitForProtocol(t, "the server to forward a loopback request", func() bool {
		resp, err := client.Get("http://" + addr)
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == http.StatusNoContent
	})
	return path
}

// startProtocolCore runs the core on a configuration until the test ends and
// returns the path of its log.
func startProtocolCore(t *testing.T, core, dir string, config []byte) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "config.yaml")
	if err := Write(path, config); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(dir, "core.log")
	output, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(core, "-d", dir, "-f", path)
	cmd.Env, cmd.Stdout, cmd.Stderr = coreEnvironment(dir), output, output
	if err := cmd.Start(); err != nil {
		_ = output.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait(); _ = output.Close() })
	return logPath
}

func waitForProtocol(t *testing.T, what string, ready func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !ready() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for " + what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func protocolLogTail(path string) string {
	data, _ := os.ReadFile(path)
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	return strings.Join(lines[max(0, len(lines)-12):], "\n")
}

// freeLocalPort returns a port nothing listens on now. Another process may
// take it before the test uses the port to exercise a failed connection.
func freeLocalPort(t *testing.T, udp bool) int {
	t.Helper()
	if udp {
		conn, err := net.ListenPacket("udp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		return conn.LocalAddr().(*net.UDPAddr).Port
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port
}

func writeProtocolCertificate(t *testing.T, dir string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: protocolHost},
		DNSNames:     []string{protocolHost},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	certificate, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	private, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	for name, block := range map[string]*pem.Block{
		"cert.pem": {Type: "CERTIFICATE", Bytes: certificate},
		"key.pem":  {Type: "PRIVATE KEY", Bytes: private},
	} {
		if err := os.WriteFile(filepath.Join(dir, name), pem.EncodeToMemory(block), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

// #1695: a successful single node does not exercise dialer-proxy. Observe
// the destination at each server so bypassing the relay cannot pass.
func TestCoreCarriesAnyTLSChain(t *testing.T) {
	if os.Getenv("CAGE_PROXY_INTEGRATION") != "1" {
		t.Skip("requires a test binary beside the bundled Mihomo")
	}
	core, err := CorePath()
	if err != nil {
		t.Fatal(err)
	}
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer target.Close()
	startNode := func() (int, string) {
		port, release := reserveTestMixedPort(t)
		path := startProtocolServer(t, core, []map[string]any{
			{"name": "node", "type": "anytls", "users": map[string]string{"u": protocolPassword}, "certificate": "./cert.pem", "private-key": "./key.pem", "listen": "127.0.0.1", "port": port},
		}, release)
		return port, path
	}
	relay, relayLog := startNode()
	exit, exitLog := startNode()
	profile := t.TempDir()
	s, err := Load(profile)
	if err != nil {
		t.Fatal(err)
	}
	for i, port := range []int{relay, exit} {
		name := fmt.Sprintf("node%d", i)
		link := fmt.Sprintf("anytls://%s@%s:%d?sni=%s&insecure=1#%s", protocolPassword, protocolHost, port, protocolHost, name)
		if err := s.Import(name, "", []byte(link), name, 0, ""); err != nil {
			t.Fatal(err)
		}
		s.Chain = append(s.Chain, s.Sources[i].Nodes[0].ID)
	}
	s.Selected, s.Port = s.Chain[1], 0
	prepareCoreSocket(t, profile)
	raw := localProtocolRuntime(t, s, profile)
	client := startProtocolCore(t, core, Dir(profile), raw)
	waitForProtocol(t, "AnyTLS route", func() bool { return API(t.Context(), profile, "GET", "/proxies/"+Group, nil, nil) == nil })
	if _, err := ProbeDelay(t.Context(), profile, Group, target.URL); err != nil {
		t.Fatalf("%v\n%s", err, protocolLogTail(client))
	}
	for _, hop := range []struct{ log, destination string }{
		{relayLog, fmt.Sprintf("127.0.0.1:%d", exit)},
		{exitLog, target.Listener.Addr().String()},
	} {
		if out := protocolLogTail(hop.log); !strings.Contains(out, " --> "+hop.destination+" ") {
			t.Errorf("missing hop to %s: %s", hop.destination, out)
		}
	}
}
