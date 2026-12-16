//go:build !darwin

package keepawake

import (
	"context"
	"errors"
)

// Agent activity protection is a macOS local-VM setting.
func LowBattery(context.Context) (bool, error) {
	return false, errors.New("Mac battery status unavailable on this platform")
}
