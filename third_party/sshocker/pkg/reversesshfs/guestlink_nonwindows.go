//go:build !windows

package reversesshfs

import "os"

func (h *rootedHandlers) guestStat(_ string, fi os.FileInfo) (os.FileInfo, error) {
	return fi, nil
}

func guestFstat(_ *os.File, fi os.FileInfo) os.FileInfo { return fi }

func rejectGuestLinkFile(*os.File, os.FileInfo) error { return nil }

func presentGuestEntries(*os.File, []os.FileInfo) error { return nil }
