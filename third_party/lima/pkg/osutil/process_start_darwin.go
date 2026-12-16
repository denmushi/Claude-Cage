// SPDX-FileCopyrightText: 2026 Claude Cage contributors
// SPDX-License-Identifier: MIT

package osutil

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// ProcessStartToken identifies the process currently using pid across PID reuse.
func ProcessStartToken(pid int) string {
	if pid <= 0 {
		return ""
	}
	p, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || p.Proc.P_pid != int32(pid) {
		return ""
	}
	t := p.Proc.P_starttime
	if t.Sec == 0 && t.Usec == 0 {
		return ""
	}
	return fmt.Sprintf("%d.%06d", t.Sec, t.Usec)
}
