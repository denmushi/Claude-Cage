package workbench

import (
	"io"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestWindowsTerminalInputResizeAndExit(t *testing.T) {
	runWindowsTerminalSession(t, func(cmd *exec.Cmd) (terminalPTY, error) {
		return startTerminal(cmd, 80, 24)
	}, nil)
}

func runWindowsTerminalSession(t *testing.T, start func(*exec.Cmd) (terminalPTY, error), during func(terminalPTY)) {
	t.Helper()
	cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", "$v=[Console]::ReadLine(); [Console]::WriteLine('received:'+$v)")
	terminal, err := start(cmd)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = terminal.Kill(); _ = terminal.Close() })
	if err = terminal.Resize(120, 40); err != nil {
		t.Fatal(err)
	}
	if during != nil {
		during(terminal)
	}
	output := make(chan string, 1)
	go func() { b, _ := io.ReadAll(terminal); output <- string(b) }()
	if _, err = io.WriteString(terminal, "cage-terminal\r"); err != nil {
		t.Fatal(err)
	}
	select {
	case text := <-output:
		if !strings.Contains(text, "received:cage-terminal") {
			t.Fatalf("ConPTY input did not reach child: %q", text)
		}
		if err := terminal.Wait(); err != nil {
			t.Fatal(err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("ConPTY did not drain and close after child exit")
	}
}
