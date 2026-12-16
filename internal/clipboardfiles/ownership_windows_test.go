package clipboardfiles

import (
	"os"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestPublishWaitsForTheReceiptToBecomeReplaceable(t *testing.T) {
	store, selection := cacheFixture(t)
	path, err := store.recordPath(selection.ID)
	if err != nil {
		t.Fatal(err)
	}
	// An ordinary Windows file reader shares reads and writes, but not deletes.
	reader, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	done := make(chan error, 1)
	go func() { done <- store.Publish(selection.ID) }()
	select {
	case err := <-done:
		t.Fatalf("publication returned while the receipt was open: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	listed, err := store.List()
	if err != nil || len(listed) != 1 || listed[0].ID != selection.ID {
		t.Fatalf("published receipt unavailable: %v %v", listed, err)
	}
}

func TestCacheReleaseRetriesAfterExternalWindowsReaderCloses(t *testing.T) {
	store, selection := cacheFixture(t)
	name, err := windows.UTF16PtrFromString(selection.Paths[0])
	if err != nil {
		t.Fatal(err)
	}
	reader, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if reader != 0 {
			windows.CloseHandle(reader)
		}
	}()
	if err := store.Release(selection.ID); err == nil {
		t.Fatal("a file opened without delete sharing was removed")
	}
	buffer := make([]byte, 64)
	var count uint32
	if err := windows.ReadFile(reader, buffer, &count, nil); err != nil || string(buffer[:count]) != "complete copied bytes" {
		t.Fatal("the external reader lost its file", err)
	}
	if err := windows.CloseHandle(reader); err != nil {
		t.Fatal(err)
	}
	reader = 0
	if err := store.Release(selection.ID); err != nil {
		t.Fatal("release could not retry", err)
	}
	if _, err := os.Stat(selection.Paths[0]); !os.IsNotExist(err) {
		t.Fatal("released cache remained")
	}
}
