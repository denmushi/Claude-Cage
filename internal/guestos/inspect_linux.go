package guestos

import (
	"context"
	"runtime"

	"github.com/Lee-xeo/Claude-Cage/internal/host"
	"github.com/Lee-xeo/Claude-Cage/internal/vm"
)

func Inspect(_ context.Context) Inspection {
	return linuxInspection(runtime.GOARCH, host.LinuxPrereqs, vm.UEFIFirmware)
}
