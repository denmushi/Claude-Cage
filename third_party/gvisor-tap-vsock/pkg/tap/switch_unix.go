//go:build !windows

package tap

import (
	"errors"
	"syscall"
)

func isSocketBufferFull(err error) bool {
	return errors.Is(err, syscall.ENOBUFS)
}
