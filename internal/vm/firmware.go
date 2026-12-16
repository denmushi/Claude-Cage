package vm

import (
	"errors"
	"fmt"

	"github.com/lima-vm/lima/v2/pkg/driver/qemu"
	"github.com/lima-vm/lima/v2/pkg/limatype"
)

// ErrQEMUNotFound: Lima cannot find the QEMU it would run, so no firmware
// was looked for.
var ErrQEMUNotFound = errors.New("QEMU not found")

// UEFIFirmware is the UEFI code image the bundled Lima gives a new QEMU VM
// that sets neither firmware.images nor firmware.legacyBIOS, as Cage's Debian
// template does. It finds QEMU as Lima does, honoring QEMU_SYSTEM_<ARCH>, so a
// custom QEMU's own firmware, $HOME/.local/share/qemu and distribution
// packages (OVMF) all count, and only a file that can be read is accepted.
func UEFIFirmware(arch limatype.Arch) (string, error) {
	exe, _, err := qemu.Exe(arch)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrQEMUNotFound, err)
	}
	return qemu.SystemFirmware(exe, arch)
}
