//go:build !windows

package workbench

// controlRecordBusy is false here: a record being replaced or removed stays
// readable or reads as missing.
func controlRecordBusy(error) bool { return false }

// An open reader does not block unlink on Unix.
func controlRecordShared(error) bool { return false }
