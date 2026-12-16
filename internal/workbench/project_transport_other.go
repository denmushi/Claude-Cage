//go:build !linux

package workbench

import "os"

// macOS and Windows keep the standard subprocess pipe.
func projectOutputPipe() (*os.File, *os.File, error) { return os.Pipe() }
