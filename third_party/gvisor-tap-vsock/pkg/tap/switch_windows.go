//go:build windows

package tap

import (
	"errors"
	"syscall"
)

// WSAENOBUFS (10055) is the Windows Winsock equivalent of Unix ENOBUFS.
const wsaENOBUFS = syscall.Errno(10055)

func isSocketBufferFull(err error) bool {
	return errors.Is(err, wsaENOBUFS)
}
