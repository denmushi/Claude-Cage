package workbench

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/sys/unix"
)

// A child with the same pipes as ssh must be able to keep reading while
// stdout is full. Older OpenSSH leaves the inherited write mode unchanged.
func TestProjectTransportDuplex(t *testing.T) {
	const helper = "TEST_TRANSPORT_DIR"
	payload := bytes.Repeat([]byte("project data\n"), 32768)
	if dir := os.Getenv(helper); dir != "" {
		if err := exchangeProjectFiles(dir, payload); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "src"), payload, 0600); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^TestProjectTransportDuplex$")
	cmd.Env = append(os.Environ(), helper+"="+dir)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	share, err := startProjectTransport(cmd, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer share.close()
	select {
	case <-share.done:
	case <-time.After(15 * time.Second):
		t.Fatal("project transport stalled or did not see EOF")
	}
	got, err := os.ReadFile(filepath.Join(dir, "dst"))
	if err != nil || !bytes.Equal(got, payload) || stderr.Len() != 0 {
		t.Fatalf("concurrent SFTP transfer failed: %v, bytes=%d, child=%s", err, len(got), stderr.String())
	}
}

func exchangeProjectFiles(root string, payload []byte) error {
	flags, err := unix.FcntlInt(uintptr(unix.Stdout), unix.F_GETFL, 0)
	if err != nil || flags&unix.O_NONBLOCK == 0 {
		return fmt.Errorf("blocking child stdout: flags=%x err=%v", flags, err)
	}
	client, err := sftp.NewClientPipe(os.Stdin, os.Stdout)
	if err != nil {
		return err
	}
	defer client.Close()
	in, err := client.Open(filepath.Join(root, "src"))
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := client.Create(filepath.Join(root, "dst"))
	if err != nil {
		return err
	}
	defer out.Close()
	written := make(chan error, 1)
	go func() {
		_, err := out.Write(payload)
		written <- err
	}()
	got, err := io.ReadAll(in)
	if err != nil || !bytes.Equal(got, payload) {
		return fmt.Errorf("SFTP read: bytes=%d err=%v", len(got), err)
	}
	return <-written
}
