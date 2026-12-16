package workbench

import (
	"os"

	"golang.org/x/sys/unix"
)

// Older OpenSSH clients can block both directions of the SSHFS session
// when stdout fills. Set O_NONBLOCK before wrapping the descriptors so
// os/exec preserves it on the writer inherited by ssh.
func projectOutputPipe() (*os.File, *os.File, error) {
	var fds [2]int
	if err := unix.Pipe2(fds[:], unix.O_CLOEXEC|unix.O_NONBLOCK); err != nil {
		return nil, nil, os.NewSyscallError("pipe2", err)
	}
	return os.NewFile(uintptr(fds[0]), "|0"), os.NewFile(uintptr(fds[1]), "|1"), nil
}
