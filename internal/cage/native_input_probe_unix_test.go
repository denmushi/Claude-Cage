//go:build !windows

package cage

import (
	"bufio"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The workbench reports native input for a Desktop instance or plugin app
// from NativeInputProbe. It must see the socket where the installed bridge
// actually serves; otherwise the viewer turns off composition and the pinyin
// being typed stays invisible (#1582).
func TestNativeInputProbeFindsTheBridgeSocket(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 runs the bridge client")
	}
	// Unix socket paths are limited to about 100 bytes; t.TempDir is too long on macOS.
	home, err := os.MkdirTemp("", "h")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	probe := func() string {
		t.Helper()
		out, err := exec.Command("sh", "-c", NativeInputProbe(home)).Output()
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	if got := probe(); got != "0" {
		t.Fatalf("no bridge: probe printed %q", got)
	}

	// Serve where the bridge listens and let its own client find it.
	bridge := filepath.Join(home, nativeInputSocket)
	if err := os.MkdirAll(filepath.Dir(bridge), 0o700); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", bridge)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		if _, err := bufio.NewReader(conn).ReadString('\n'); err == nil {
			conn.Write([]byte(`{"available":true}` + "\n"))
		}
	}()
	client := exec.Command("python3", "-I", "native-ime.py", "--request")
	client.Env = append(os.Environ(), "HOME="+home)
	client.Stdin = strings.NewReader(`{"mode":"status"}` + "\n")
	reply, err := client.Output()
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(reply)) != `{"available":true}` {
		t.Fatalf("bridge client did not reach %s: %s", bridge, reply)
	}
	if got := probe(); got != "1" {
		t.Fatalf("bridge listening: probe printed %q", got)
	}

	listener.Close()
	os.Remove(bridge)
	if err := os.WriteFile(bridge, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := probe(); got != "0" {
		t.Fatalf("regular file: probe printed %q", got)
	}
}
