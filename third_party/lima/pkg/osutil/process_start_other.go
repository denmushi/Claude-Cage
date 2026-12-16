//go:build !windows && !linux && !darwin

// SPDX-FileCopyrightText: 2026 Claude Cage contributors
// SPDX-License-Identifier: MIT

package osutil

// ProcessStartToken identifies the process currently using pid across PID reuse.
func ProcessStartToken(int) string { return "" }
