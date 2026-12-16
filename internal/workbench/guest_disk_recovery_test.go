package workbench

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDiskRecoveryWithGateClosedRequiresFreshPreview(t *testing.T) {
	s := testServer(t)
	if err := writePrivate(filepath.Join(s.instanceDir(), "cage-running.json"), map[string]int{"pid": os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	s.ready = false
	mux := newDiscoverableMux()
	cleaned := 0
	s.registerGuestDiskRecovery(mux, func(_ context.Context, cmd string) ([]byte, error) {
		switch cmd {
		case inspectGuestSpace:
			return []byte(`{"total":1048576,"available":0,"packages":1024}`), nil
		case cleanGuestPackages:
			cleaned++
			return nil, nil
		default:
			t.Fatalf("unexpected command %q", cmd)
			return nil, nil
		}
	})
	call := func(body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/api/environment/disk-space", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	inspect := call(`{"action":"inspect"}`)
	var preview struct {
		Plan string `json:"plan_id"`
	}
	if inspect.Code != http.StatusOK || json.Unmarshal(inspect.Body.Bytes(), &preview) != nil || preview.Plan == "" {
		t.Fatalf("preview: %d %s", inspect.Code, inspect.Body.String())
	}
	if call(`{"action":"clean-packages","plan_id":"stale"}`).Code != 409 || cleaned != 0 {
		t.Fatal("unconfirmed cleanup")
	}
	confirm := `{"action":"clean-packages","plan_id":"` + preview.Plan + `"}`
	if call(confirm).Code != 200 || call(confirm).Code != 409 || cleaned != 1 || s.ready {
		t.Fatal("unexpected cleanup, replay or readiness change")
	}
}
