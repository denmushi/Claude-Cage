package workbench

import (
	"errors"

	"golang.org/x/sys/windows"
)

// controlRecordBusy reports that control.json could not be opened because a
// controller is replacing or removing it. Windows refuses to open a file that
// is pending deletion or held without sharing; the record is then about to
// change, so the controller counts as not ready yet rather than as broken.
func controlRecordBusy(err error) bool {
	return errors.Is(err, windows.ERROR_ACCESS_DENIED) || controlRecordShared(err)
}

// Only a sharing violation proves that another handle blocks deletion.
func controlRecordShared(err error) bool { return errors.Is(err, windows.ERROR_SHARING_VIOLATION) }
