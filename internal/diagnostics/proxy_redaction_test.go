package diagnostics

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/usererror"
)

const proxyFailure = `time="2026-11-14T10:20:30+08:00" level=warning msg="[TCP] dial CAGE (match Match/) 192.0.2.8:63839 --> api.github.com:443 error: static.example-provider.io:1337 connect error: dns resolve failed: context deadline exceeded"`

func TestRedactBacktickQuotedLimaSocketPaths(t *testing.T) {
	const prefix = "Error: instance name `base-building` too long: `"
	const suffix = "` must be less than UNIX_PATH_MAX=108 characters, but is 175"
	for _, path := range []string{
		`C:\Users\Test User\Cage\state\lima\base-building\ssh.sock.1234`,
		`C:/Users/Test User/Cage/state/lima/base-building/ssh.sock.1234`,
		`\\example\share\Test User\Cage\state\lima\base-building\ssh.sock.1234`,
		"/Users/alice/Cage Data/state/lima/base-building/ssh.sock.1234",
		"/home/alice/Cage Data/state/lima/base-building/ssh.sock.1234",
		"/data/alice's Cage:work/state/lima/base-building/ssh.sock.1234",
	} {
		got := Redact(prefix + path + suffix)
		if want := prefix + "[home path]" + suffix; got != want || Redact(got) != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
}

const setupHint = "run 'cage agent call network.check --wait 5m' Locale=en_US.UTF-8"

func TestRedactProxyAddresses(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{setupHint, setupHint},
		{"cannot change locale (zh_CN.UTF-8)", "cannot change locale (zh_CN.UTF-8)"},
		{"LANG=C.UTF-8 LC_ALL=C.UTF-8", "LANG=C.UTF-8 LC_ALL=C.UTF-8"},
		{"LANG=C.UTF-8:443 LC_ALL=C.UTF-8.example dial C.UTF-8", "LANG=[host] LC_ALL=[host] dial [host]"},
		{"call settings.probe then proxy.select", "call settings.probe then proxy.select"},
		{"writing lima.yaml and setup.sh", "writing lima.yaml and setup.sh"},
		{"panic at main.go:699", "panic at main.go:699"},
		{"dial setup.sh and main.go:699", "dial [host] and [host]"},
		{"cage agent call network.check.example:80 then proxy.select:443", "cage agent call [host] then [host]"},
		{"worker.network.check en_US.UTF-8:443 en_US.UTF-8.example", "[host] [host] [host]"},
		{"writing setup.sh.example at https://lima.yaml/secret", "writing [host] at [url]"},
		{"static.example-provider.io:1337 api.github.com", "[host] [host]"},
		{"STATIC.EXAMPLE-PROVIDER.IO:1337 xn--bcher-kva.example.", "[host] [host]"},
		{"edge.xn--p1ai:443 _gateway.example:1337", "[host] [host]"},
		{"192.0.2.8:63839", "[ip]"},
		{"[ip]:63839 --> static.example-provider.io:1337", "[ip] --> [host]"},
		{"[2001:db8::1]:443 [fe80::1%en0]:53", "[ip] [ip]"},
		{"2001:db8:1234:5678:90ab:cdef:1234:5678 2001:db8::1 ::1 ::", "[ip] [ip] [ip] [ip]"},
		{"[::ffff:192.0.2.8]:443 ::ffff:192.0.2.8", "[ip] [ip]"},
		{"proxy 0123456789abcdef01234567 uuid=12345678-1234-1234-1234-123456789abc", "proxy [redacted id] uuid=[redacted id]"},
		{"https://sub.example-provider.io/sub?token=private-subscription token=private-token", "[url] token=[redacted]"},
		{"Could not connect to 10.0.2.2:7890 (10.0.2.2). - connect (110: Connection timed out)", "Could not connect to [ip] ([ip]). - connect (110: Connection timed out)"},
		{"Err:1 https://deb.debian.org/debian trixie InRelease", "Err:1 [url] trixie InRelease"},
		{"E: Unable to locate package ripgrep", "E: Unable to locate package ripgrep"},
		{"Login browser open failed (stage=create-target): Browser command timed out: Target/createTarget", "Login browser open failed (stage=create-target): Browser command timed out: Target/createTarget"},
		{"Login browser open failed (stage=navigate): Browser command timed out: Page/navigate at api.example.com", "Login browser open failed (stage=navigate): Browser command timed out: Page/navigate at [host]"},
		{"2026-11-14T10:20:30+08:00 v0.1.7 HTTP 502 dns resolve failed: context deadline exceeded", "2026-11-14T10:20:30+08:00 v0.1.7 HTTP 502 dns resolve failed: context deadline exceeded"},
		{"外网保持关闭。（代码 node.handshake.timeout）", "外网保持关闭。（代码 node.handshake.timeout）"},
		{"node.handshake.timeout", "[host]"},
		{"dial node.handshake.timeout:443", "dial [host]"},
		{"（代码 node.example.com）", "（代码 [host]）"},
		{"（代码 node.connect.com）", "（代码 [host]）"},
		{"（代码 node.handshake.example）", "（代码 [host]）"},
		{"（代码 node.handshake.timeout.example.com）", "（代码 [host]）"},
		{"（代码 node.handshake.timeout:443）", "（代码 [host]）"},
		{"（代码 NODE.HANDSHAKE.TIMEOUT）", "（代码 [host]）"},
		{"（代码 environment.control.attach）", "（代码 [host]）"},
		{"https://node.handshake.timeout/secret", "[url]"},
		{"call settings.probe 外网保持关闭。（代码 node.handshake.timeout） static.example-provider.io:1337", "call settings.probe 外网保持关闭。（代码 node.handshake.timeout） [host]"},
		{"（代码 node.handshake.timeout）api.example.com", "（代码 node.handshake.timeout）[host]"},
	} {
		t.Run(tc.input, func(t *testing.T) {
			got := Redact(tc.input)
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
			if Redact(got) != got {
				t.Fatal("repeated redaction changed the output")
			}
		})
	}
}

// documentedDialFailureCodes reads the table under “节点连不上时提示里的代码”.
// The redactor has to keep every code that guide tells a user to report.
func documentedDialFailureCodes(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "docs", "guide", "network.md"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	const heading = "### 节点连不上时提示里的代码"
	start := strings.Index(text, heading)
	if start < 0 {
		t.Fatal("network guide is missing the dial-failure code section")
	}
	rest := text[start+len(heading):]
	if next := strings.Index(rest, "\n### "); next >= 0 {
		rest = rest[:next]
	}
	found := regexp.MustCompile("(?m)^\\| `(node\\.[a-z0-9.-]+)` \\|").FindAllStringSubmatch(rest, -1)
	if len(found) != 21 {
		t.Fatalf("docs/guide/network.md lists %d dial-failure codes, want 21", len(found))
	}
	codes := make([]string, len(found))
	for i, match := range found {
		codes[i] = match[1]
	}
	return codes
}

func TestDialFailureCodesRemainAfterRedaction(t *testing.T) {
	for _, code := range documentedDialFailureCodes(t) {
		t.Run(code, func(t *testing.T) {
			err := usererror.Coded(code, "与代理节点握手", "已向 api.example.com 发出握手，但没有等到应答", "外网保持关闭。", errors.New("dial tcp api.example.com:443: i/o timeout"))
			line := fmt.Sprintf("%v; cause=%v", err, errors.Unwrap(err))
			got := Redact(line)
			want := "与代理节点握手失败：已向 [host] 发出握手，但没有等到应答。外网保持关闭。（代码 " + code + "）; cause=dial tcp [host]: i/o timeout"
			if got != want {
				t.Fatalf("got %q, want %q", got, want)
			}
			if Redact(got) != got {
				t.Fatal("repeated redaction changed the output")
			}
		})
	}
	mixed := RedactWithPublicNames("请调用 proxy.edit-node。（代码 node.connect.refused） dial secret.example", map[string]bool{"proxy.edit-node": true})
	if mixed != "请调用 proxy.edit-node。（代码 node.connect.refused） dial [host]" {
		t.Fatalf("got %q", mixed)
	}
}

func assertProxyFailureRedacted(t *testing.T, text string) {
	t.Helper()
	for _, secret := range []string{"192.0.2.8", "63839", "api.github.com", "static.example-provider.io", "1337"} {
		if strings.Contains(text, secret) {
			t.Errorf("leaked %q: %s", secret, text)
		}
	}
	for _, evidence := range []string{"2026-11-14T10:20:30+08:00", "warning", "[TCP]", "dns resolve failed: context deadline exceeded"} {
		if !strings.Contains(text, evidence) {
			t.Errorf("lost diagnostic evidence %q: %s", evidence, text)
		}
	}
}

func TestProxyStreamsRedactBeforeStorageAndSink(t *testing.T) {
	for _, source := range []string{"proxy", "proxy-validation"} {
		t.Run(source, func(t *testing.T) {
			store := New(t.TempDir())
			var sink strings.Builder
			stream := NewStream(store, source, "error", func(line string) { sink.WriteString(line) })
			// Producers can split hostnames and credentials between writes.
			for _, b := range []byte(proxyFailure + "\n") {
				if _, err := stream.Write([]byte{b}); err != nil {
					t.Fatal(err)
				}
			}
			if err := stream.Close(); err != nil {
				t.Fatal(err)
			}
			assertProxyFailureRedacted(t, sink.String())
			events := readEvents(t, store)
			if len(events) != 1 || events[0].Source != source || events[0].Level != "warn" {
				t.Fatalf("unexpected records: %+v", events)
			}
			assertProxyFailureRedacted(t, events[0].Message)
		})
	}
}

func TestStreamConsumerKeepsStoredRecordsRedacted(t *testing.T) {
	store := New(t.TempDir())
	var sink, consumed strings.Builder
	stream := NewStreamWithConsumer(store, "task/setup", "info", func(line string) { sink.WriteString(line) }, func(line string) bool {
		consumed.WriteString(line)
		return true
	})
	if _, err := stream.Write([]byte(proxyFailure + "\n")); err != nil {
		t.Fatal(err)
	}
	if err := stream.Close(); err != nil {
		t.Fatal(err)
	}
	if consumed.String() != proxyFailure || sink.Len() != 0 {
		t.Fatal("internal consumer did not receive the original complete line or failed to suppress display")
	}
	events := readEvents(t, store)
	if len(events) != 1 {
		t.Fatalf("consumed line was lost from diagnostic storage: %+v", events)
	}
	assertProxyFailureRedacted(t, events[0].Message)
}

func TestWindowsPathsOnOneLine(t *testing.T) {
	for _, input := range []string{
		`open C:\Users\First Name\one,logfile=D:\Users\Second Name\two: access is denied`,
		`open C:\\Users\\First\\one -drive file=D:\\Users\\Second\\two E:/Private/Third/report: access is denied`,
		`open [home path]:\Users\Second Name\two: access is denied`,
		`open \Users\Second Name\two: access is denied`,
		`open \\Users\\Second Name\\two: access is denied`,
		`open C:\Users\O'Connor Name\disk: access is denied`,
		`open [home path]'Connor Name\disk: access is denied`,
		`open C:\Users\First Name\one: access is denied`,
	} {
		got := Redact(input)
		if got != "open [home path]: access is denied" || Redact(got) != got {
			t.Errorf("unexpected redaction: %q", got)
		}
	}
}

func TestQuotedHomePathsRetainErrors(t *testing.T) {
	for _, path := range []string{`C:\Users\D'Angelo\disk`, `/Users/D'Angelo/disk`, `/home/a'b'c/disk`} {
		got := Redact("open '" + path + "' failed: permission denied")
		if got != "open '[home path]' failed: permission denied" || Redact(got) != got {
			t.Errorf("unexpected redaction: %q", got)
		}
	}
}

func TestExportRedactsLegacyProxyMessages(t *testing.T) {
	store := New(t.TempDir())
	// A fixed clock keeps the legacy timestamp within the retention window and
	// prevents the whole-file leak check from matching digits of the current
	// clock, such as "1337" in a nanosecond fraction.
	const legacyTime = "2026-11-14T02:20:30Z"
	fixedNow, err := time.Parse(time.RFC3339, legacyTime)
	if err != nil {
		t.Fatal(err)
	}
	store.now = func() time.Time { return fixedNow.Add(time.Hour) }
	if err := store.Clean(); err != nil {
		t.Fatal(err)
	}
	var legacy bytes.Buffer
	for _, source := range []string{"proxy", "proxy-validation"} {
		message := strings.Replace(proxyFailure, "192.0.2.8", "[ip]", 1) + ` [home path]:\Users\PreviousUser\tmp`
		message += "\n" + `old [home path]'PreviousUser\tmp`
		if err := json.NewEncoder(&legacy).Encode(Event{Time: legacyTime, Level: "warn", Source: source, Message: message}); err != nil {
			t.Fatal(err)
		}
	}
	// Simulate a log retained from a version with incomplete redaction.
	writeRecord(t, filepath.Join(store.dir, "events.jsonl"), legacy.Bytes())
	var bundle bytes.Buffer
	if err := store.Export(&bundle, "test", []byte(proxyFailure+"\n"+`file=\\Users\\PreviousUser\\disk`), "collected"); err != nil {
		t.Fatal(err)
	}
	archive, err := zip.NewReader(bytes.NewReader(bundle.Bytes()), int64(bundle.Len()))
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, file := range archive.File {
		if file.Name != "logs/events.jsonl" && file.Name != "guest/services.log" {
			continue
		}
		r, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(r)
		r.Close()
		if err != nil {
			t.Fatal(err)
		}
		assertProxyFailureRedacted(t, string(data))
		if bytes.Contains(data, []byte("PreviousUser")) {
			t.Fatal("export included a partially masked legacy user path")
		}
		checked++
	}
	if checked != 2 {
		t.Fatal("export omitted diagnostic logs")
	}
}

func TestGuestRunnerRedactsProxyAddresses(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("guest runner executes on Linux; POSIX shell fixture")
	}
	if _, err := exec.LookPath("uv"); err != nil {
		t.Skip("uv unavailable")
	}
	t.Setenv("UV_CACHE_DIR", t.TempDir())
	script := filepath.Join(t.TempDir(), "runner.py")
	if err := os.WriteFile(script, []byte(GuestRunner()), 0600); err != nil {
		t.Fatal(err)
	}
	input := `file=C:\Users\First\disk,logfile=D:\Users\Second\log` + "\n" + setupHint + "\nLANG=C.UTF-8 LC_ALL=C.UTF-8.example\n" + proxyFailure + "\n[::ffff:192.0.2.8]:443 fe80::1%en0 0123456789abcdef01234567 token=private-token" +
		"\nError: socket path `/Users/alice/deep folder/state/ssh.sock.1234` is too long: >= UNIX_PATH_MAX=104" +
		"\n外网保持关闭。（代码 node.handshake.timeout） api.example.com\n（代码 node.example.com）"
	input += "\n" + `file=\Users\O'Connor\disk` + "\n" + `old [home path]'Connor\disk`
	cmd := exec.Command("uv", "run", "--no-project", "python", script, "/bin/sh", "-c", `printf '%s\n' "$1"`, "sh", input)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("guest runner failed: %s: %v", stderr.String(), err)
	}
	assertProxyFailureRedacted(t, string(out))
	if bytes.Contains(out, []byte("Connor")) {
		t.Fatal("guest runner leaked a home path")
	}
	if want := Redact(input) + "\n"; string(out) != want {
		t.Fatalf("host and guest redaction differ: got %q, want %q", out, want)
	}
}
