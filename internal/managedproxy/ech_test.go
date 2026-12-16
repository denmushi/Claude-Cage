package managedproxy

import (
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"net"
	"strings"
	"testing"
	"time"
)

type echFixture struct {
	version    uint16
	publicName string
	extension  uint16
}

// echConfigList encodes X25519 / HKDF-SHA256 / AES-128-GCM configs that Go's
// TLS can use when their public_name and extensions are valid.
func echConfigList(configs ...echFixture) []byte {
	u16 := func(b []byte, v int) []byte { return binary.BigEndian.AppendUint16(b, uint16(v)) }
	var list []byte
	for _, c := range configs {
		key := make([]byte, 32)
		key[0] = 9
		var body []byte
		body = append(body, 1)
		body = u16(body, 0x0020)
		body = append(u16(body, len(key)), key...)
		body = u16(u16(u16(body, 4), 0x0001), 0x0001)
		body = append(body, 0)
		body = append(append(body, byte(len(c.publicName))), c.publicName...)
		if c.extension == 0 {
			body = u16(body, 0)
		} else {
			body = u16(u16(u16(body, 4), int(c.extension)), 0)
		}
		list = append(u16(u16(list, int(c.version)), len(body)), body...)
	}
	return append(u16(nil, len(list)), list...)
}

// goECHVerdict reports whether Go's TLS client accepts the list, which is
// what the core does at every handshake with the node.
func goECHVerdict(t *testing.T, list []byte) bool {
	t.Helper()
	client, server := net.Pipe()
	defer client.Close()
	go func() {
		_ = server.SetDeadline(time.Now().Add(5 * time.Second))
		buf := make([]byte, 1)
		_, _ = server.Read(buf)
		server.Close()
	}()
	err := tls.Client(client, &tls.Config{ServerName: "node.example.com", MinVersion: tls.VersionTLS13, EncryptedClientHelloConfigList: list}).Handshake()
	return err == nil || !strings.Contains(err.Error(), "no valid configs")
}

func importECHNode(t *testing.T, opts string) (int, string) {
	t.Helper()
	s, _ := Load(t.TempDir())
	data := `proxies:
 - {name: good, type: http, server: 203.0.113.10, port: 8080}
 - {name: ech, type: vless, server: example.com, port: 443, uuid: 00000000-0000-4000-8000-000000000001, tls: true, network: xhttp, xhttp-opts: {path: /, mode: auto}, ` + opts + `}
`
	if err := s.Import("test", "", []byte(data), "test", 0, ""); err != nil {
		t.Fatal(err)
	}
	reason := ""
	if len(s.Sources[0].Skipped) == 1 {
		reason = s.Sources[0].Skipped[0].Reason
	}
	return s.Count(), reason
}

func TestECHConfigListMatchesTheCoreTLSFilter(t *testing.T) {
	for _, tc := range []struct {
		name    string
		configs []echFixture
		usable  bool
	}{
		{"valid", []echFixture{{echConfigVersion, "public.example.com", 0}}, true},
		{"empty public_name", []echFixture{{echConfigVersion, "", 0}}, false},
		{"single label", []echFixture{{echConfigVersion, "localhost", 0}}, false},
		{"invalid character", []echFixture{{echConfigVersion, "public_name.example.com", 0}}, false},
		{"leading hyphen", []echFixture{{echConfigVersion, "-public.example.com", 0}}, false},
		{"unknown version", []echFixture{{0xfe0a, "public.example.com", 0}}, false},
		{"mandatory extension", []echFixture{{echConfigVersion, "public.example.com", 0x8001}}, false},
		{"optional extension", []echFixture{{echConfigVersion, "public.example.com", 0x0001}}, true},
		{"one usable of two", []echFixture{{echConfigVersion, "", 0}, {echConfigVersion, "public.example.com", 0}}, true},
	} {
		list := echConfigList(tc.configs...)
		usable, err := usableECHConfigs(list)
		if err != nil || (usable > 0) != tc.usable {
			t.Errorf("%s: usable=%d err=%v, want %v", tc.name, usable, err, tc.usable)
		}
		if got := goECHVerdict(t, list); got != tc.usable {
			t.Errorf("%s: Go TLS accepts=%v, fixture expects %v", tc.name, got, tc.usable)
		}
	}
}

func TestImportSkipsNodeWithoutUsableExplicitECHConfig(t *testing.T) {
	encode := func(configs ...echFixture) string {
		return base64.StdEncoding.EncodeToString(echConfigList(configs...))
	}
	// Issue 1184: one config whose public_name is empty.
	const reported = "ADP+DQAvBwAgACABAgMEBQYHCAkKCwwNDg8QERITFBUWFxgZGhscHR4fIAAEAAEAAQAAAAA="
	for _, tc := range []struct {
		name, opts, reason string
	}{
		{"reported", `ech-opts: {enable: true, config: '` + reported + `'}`, "public_name"},
		{"aliases", `ECH_OPTS: {Enable: true, CONFIG: '` + reported + `'}`, "public_name"},
		{"not base64", `ech-opts: {enable: true, config: 'not base64!'}`, "Base64"},
		{"truncated", `ech-opts: {enable: true, config: '` + base64.StdEncoding.EncodeToString(echConfigList(echFixture{echConfigVersion, "public.example.com", 0})[:20]) + `'}`, "ECHConfigList"},
		{"not a map", `ech-opts: enabled`, "ech-opts"},
		{"duplicate", `ech-opts: {enable: true}, ech_opts: {enable: true}`, "重复写法"},
	} {
		count, reason := importECHNode(t, tc.opts)
		if count != 1 || !strings.Contains(reason, tc.reason) {
			t.Errorf("%s: count=%d reason=%q", tc.name, count, reason)
		}
		if strings.Contains(reason, reported) {
			t.Errorf("%s: reason leaked the configuration: %q", tc.name, reason)
		}
	}
	for _, tc := range []struct{ name, opts string }{
		{"valid", `ech-opts: {enable: true, config: '` + encode(echFixture{echConfigVersion, "public.example.com", 0}) + `'}`},
		{"disabled", `ech-opts: {enable: false, config: '` + reported + `'}`},
		{"from DNS", `ech-opts: {enable: true}`},
		{"query server name", `ech-opts: {enable: true, query-server-name: public.example.com}`},
	} {
		if count, reason := importECHNode(t, tc.opts); count != 2 {
			t.Errorf("%s: count=%d reason=%q", tc.name, count, reason)
		}
	}
}
