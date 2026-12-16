package usererror

import "syscall"

// Windows sockets report Winsock codes; Go's syscall.ECONNRESET and its
// siblings are invented values there and never match a socket error.
var (
	resetErrnos       = []syscall.Errno{syscall.ECONNRESET, syscall.ECONNABORTED, syscall.WSAECONNRESET, 10053}
	refusedErrnos     = []syscall.Errno{syscall.ECONNREFUSED, 10061}
	unreachableErrnos = []syscall.Errno{syscall.ENETUNREACH, syscall.EHOSTUNREACH, 10051, 10065}
)
