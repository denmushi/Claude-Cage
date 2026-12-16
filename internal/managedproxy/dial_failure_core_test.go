package managedproxy

import (
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
	"github.com/miekg/dns"
	"go.yaml.in/yaml/v3"
)

// The steps are read from the words of the core's log, which a core upgrade
// can change. Nodes that fail in known ways are dialed through the bundled
// core here, and its own output must still be classified as each step.
//
// A missing or unusable network interface is not covered: the core does not
// bind connections to this machine's own addresses, so that failure needs a
// node elsewhere.
func TestCoreLogNamesTheStepADialStoppedAt(t *testing.T) {
	if os.Getenv("CAGE_PROXY_INTEGRATION") != "1" {
		t.Skip("requires a test binary beside the bundled Mihomo")
	}
	core, err := CorePath()
	if err != nil {
		t.Fatal(err)
	}
	web := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(web.Close)
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusFound)
	}))
	t.Cleanup(redirect.Close)
	secure := httptest.NewUnstartedServer(http.NotFoundHandler())
	secure.Config.ErrorLog = log.New(io.Discard, "", 0) // every handshake here is refused by the core
	secure.StartTLS()
	t.Cleanup(secure.Close)
	silent, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = silent.Close() })
	go func() {
		for {
			conn, err := silent.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { _ = conn.Close() })
		}
	}()
	nameless, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	resolver := &dns.Server{PacketConn: nameless, Handler: dns.HandlerFunc(func(w dns.ResponseWriter, q *dns.Msg) {
		_ = w.WriteMsg(new(dns.Msg).SetRcode(q, dns.RcodeNameError))
	})}
	resolving := make(chan struct{})
	resolver.NotifyStartedFunc = func() { close(resolving) }
	go func() { _ = resolver.ActivateAndServe() }()
	<-resolving
	t.Cleanup(func() { _ = resolver.Shutdown() })

	hysteria, release := reserveTestMixedPort(t)
	startProtocolServer(t, core, []map[string]any{
		{"name": "hysteria2", "type": "hysteria2", "listen": "127.0.0.1", "port": hysteria, "users": map[string]string{"u": protocolPassword}, "certificate": "./cert.pem", "private-key": "./key.pem"},
	}, release)

	port := func(listener net.Addr) int { return listener.(*net.TCPAddr).Port }
	const missing, unanswered = "missing.example.test", "unanswered.example.test"
	cases := []struct {
		name, node   string
		stage, cause string
	}{
		{"refused", fmt.Sprintf("{type: trojan, server: %s, port: %d, password: x, skip-cert-verify: true}", protocolHost, freeLocalPort(t, false)), DialStageConnect, "refused"},
		{"certificate", fmt.Sprintf("{type: trojan, server: %s, port: %d, password: x, sni: %s}", protocolHost, port(secure.Listener.Addr()), protocolHost), DialStageHandshake, "certificate"},
		{"not-tls", fmt.Sprintf("{type: trojan, server: %s, port: %d, password: x, skip-cert-verify: true}", protocolHost, port(web.Listener.Addr())), DialStageHandshake, "not-tls"},
		{"redirect", fmt.Sprintf("{type: http, server: %s, port: %d}", protocolHost, port(redirect.Listener.Addr())), DialStageHandshake, "http-302"},
		{"silent", fmt.Sprintf("{type: trojan, server: %s, port: %d, password: x, skip-cert-verify: true}", protocolHost, port(silent.Addr())), DialStageHandshake, "timeout"},
		{"rejected", fmt.Sprintf("{type: hysteria2, server: %s, port: %d, password: wrong, sni: %s, skip-cert-verify: true}", protocolHost, hysteria, protocolHost), DialStageHandshake, "rejected"},
		{"not-found", fmt.Sprintf("{type: trojan, server: %s, port: 443, password: x}", missing), DialStageResolve, "not-found"},
		{"unanswered", fmt.Sprintf("{type: trojan, server: %s, port: 443, password: x}", unanswered), DialStageResolve, "unavailable"},
	}

	profile := t.TempDir()
	s, err := Load(profile)
	if err != nil {
		t.Fatal(err)
	}
	nodes := make([]string, len(cases))
	for i, c := range cases {
		if err := s.Import(c.name, "", []byte("proxies: [{name: "+c.name+", "+c.node[1:]+"]"), c.name, 0, ""); err != nil {
			t.Fatal(c.name, err)
		}
		nodes[i] = s.Sources[i].Nodes[0].ID
	}
	// The controller can report the proxy group before the first request can
	// traverse the core. A working node on the same loopback server provides
	// a positive readiness check before we measure the deliberately bad nodes.
	readyName := "ready"
	readyNode := fmt.Sprintf("proxies: [{name: ready, type: hysteria2, server: %s, port: %d, password: %s, sni: %s, skip-cert-verify: true}]", protocolHost, hysteria, protocolPassword, protocolHost)
	if err := s.Import(readyName, "", []byte(readyNode), readyName, 0, ""); err != nil {
		t.Fatal(err)
	}
	readyID := s.Sources[len(cases)].Nodes[0].ID
	mixedPort, releasePort := reserveTestMixedPort(t)
	s.Selected, s.Port = nodes[0], mixedPort
	prepareCoreSocket(t, profile)
	raw, err := s.Runtime(profile)
	if err != nil {
		t.Fatal(err)
	}
	// As in the protocol test, only this test's generated configuration points
	// the imported names at local servers and resolvers.
	var config map[string]any
	if err := yaml.Unmarshal(raw, &config); err != nil {
		t.Fatal(err)
	}
	for _, item := range config["proxies"].([]any) {
		if proxy := item.(map[string]any); proxy["server"] == protocolHost {
			proxy["server"] = "127.0.0.1"
		}
	}
	names := "udp://" + nameless.LocalAddr().String()
	resolvers := config["dns"].(map[string]any)
	resolvers["default-nameserver"], resolvers["proxy-server-nameserver"], resolvers["nameserver"] = []string{names}, []string{names}, []string{names}
	resolvers["proxy-server-nameserver-policy"] = map[string]any{unanswered: []string{fmt.Sprintf("udp://127.0.0.1:%d", freeLocalPort(t, true))}}
	if raw, err = yaml.Marshal(config); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(Dir(profile), "config.yaml")
	if err := Write(path, raw); err != nil {
		t.Fatal(err)
	}
	// The core's output goes where it goes when Cage runs it.
	store := diagnostics.New(profile)
	output := CoreLogStream(store, profile, "warn")
	cmd := exec.Command(core, "-d", Dir(profile), "-f", path)
	cmd.Env, cmd.Stdout, cmd.Stderr = coreEnvironment(Dir(profile)), output, output
	releasePort()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait(); _ = output.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	waitForProtocol(t, "the generated configuration", func() bool {
		return API(ctx, profile, "GET", "/proxies/"+Group, nil, nil) == nil
	})

	clientFor := func(node string) *http.Client {
		through := &url.URL{Scheme: "http", Host: fmt.Sprintf("127.0.0.1:%d", s.Port), User: url.UserPassword(nodeUser(node), s.nodePassword(node))}
		return &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(through), DisableKeepAlives: true}, Timeout: 20 * time.Second}
	}
	readyClient := clientFor(readyID)
	waitForProtocol(t, "a request through the working loopback node", func() bool {
		response, err := readyClient.Get(web.URL)
		if err != nil {
			return false
		}
		response.Body.Close()
		return response.StatusCode == http.StatusNotFound
	})

	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			started := time.Now()
			client := clientFor(nodes[i])
			if response, err := client.Get(web.URL); err == nil {
				_ = response.Body.Close()
			}
			var failures []DialFailure
			deadline := time.Now().Add(5 * time.Second)
			for len(failures) == 0 && time.Now().Before(deadline) {
				events, err := store.EventsSince(started, "proxy")
				if err != nil {
					t.Fatal(err)
				}
				for _, event := range events {
					if failure, ok := ParseDialFailure(event.Message); ok {
						failures = append(failures, failure)
					}
				}
				time.Sleep(20 * time.Millisecond)
			}
			hop := ""
			if nodes[i] == s.Selected {
				hop = RouteHopSingle
			}
			want := DialFailure{Stage: c.stage, Cause: c.cause, Hop: hop, DomainServer: c.stage == DialStageResolve}
			if len(failures) == 0 {
				t.Fatalf("the core logged nothing that reads as %+v", want)
			}
			for _, failure := range failures {
				if failure != want {
					t.Fatalf("the core's log reads as %+v, want %+v", failure, want)
				}
			}
		})
	}
}
