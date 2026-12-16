//go:build !windows

package usererror

import "syscall"

var (
	resetErrnos       = []syscall.Errno{syscall.ECONNRESET, syscall.ECONNABORTED}
	refusedErrnos     = []syscall.Errno{syscall.ECONNREFUSED}
	unreachableErrnos = []syscall.Errno{syscall.ENETUNREACH, syscall.EHOSTUNREACH}
)
