package keepawake

import (
	"context"

	"github.com/Lee-xeo/Claude-Cage/internal/host"
)

func hold(ctx context.Context, ready func()) error {
	return holdProcess(ctx, ready, host.SystemTool("/usr/bin/systemd-inhibit"), "--what=sleep", "--mode=block", "--who=Cage", "--why=Cage remote access", "--no-ask-password", host.SystemTool("/bin/sh"), "-c", waitForHost)
}
