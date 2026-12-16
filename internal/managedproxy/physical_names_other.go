//go:build !windows && !linux

package managedproxy

import (
	"context"
	"net"
	"runtime"
	"time"
)

func physicalNames(ctx context.Context, _ []net.Interface) (map[string]bool, error) {
	if runtime.GOOS != "darwin" {
		return nil, errHostNICUnreadable
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	hardware, err := runDarwinNetworksetup(ctx)
	if err != nil {
		return nil, errHostNICUnreadable
	}
	return darwinHardwareNames(string(hardware)), nil
}
