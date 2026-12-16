package workbench

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/lima-vm/sshocker/pkg/reversesshfs"
)

func TestProjectShareOptionsCacheNamesAndAttributes(t *testing.T) {
	off, on := projectShareOptions(nil, false), projectShareOptions(nil, true)
	// sshfs's own cache stays off in both: nothing can drop it on request.
	if !strings.Contains(off, "cache=no") || strings.Contains(off, "timeout") {
		t.Fatalf("uncached share: %q", off)
	}
	if on != off+",entry_timeout=20,attr_timeout=20,negative_timeout=20" {
		t.Fatalf("cached share: %q", on)
	}
}

// 挂载呈现的属主与 SFTP 服务视为不变的属主是同一组客机 ID。
func TestProjectShareOwnerFromPrepareOutput(t *testing.T) {
	owner := parseGuestOwner([]byte("ignored\n501\n20\n"))
	if owner == nil || *owner != (reversesshfs.Owner{UID: 501, GID: 20}) {
		t.Fatalf("owner: %+v", owner)
	}
	if got := projectShareOptions(owner, false); !strings.HasSuffix(got, ",uid=501,gid=20") || strings.Contains(got, "$(") {
		t.Fatalf("options: %q", got)
	}
	for _, out := range []string{"", "1000\n", "x\n1000\n", "1000\n-1\n", "4294967296\n1\n"} {
		if owner := parseGuestOwner([]byte(out)); owner != nil {
			t.Fatalf("%q: %+v", out, owner)
		}
	}
	if got := projectShareOptions(nil, false); !strings.Contains(got, `uid="$(id -u)",gid="$(id -g)"`) {
		t.Fatalf("fallback options: %q", got)
	}
}

func TestProjectFileCacheChoiceSurvivesOlderClients(t *testing.T) {
	s := testServer(t)
	cfg, err := cage.Load(s.configPath)
	if err != nil {
		t.Fatal(err)
	}
	s.preferences.ProjectFileCache = true
	var payload map[string]any
	settings := request(s, "GET", "/api/settings", "", "", true)
	if err = json.Unmarshal(settings.Body.Bytes(), &payload); err != nil || payload["project_file_cache"] != true {
		t.Fatalf("setting unavailable: %v", payload["project_file_cache"])
	}
	p := s.preferences
	p.ProjectFileCache = false
	if err = s.apply(savedProfile{cfg, p}, true); err != nil {
		t.Fatal(err)
	}
	// A client that omits the preference must preserve the user's choice.
	delete(payload, "project_file_cache")
	body, _ := json.Marshal(payload)
	r := httptest.NewRequest("POST", "/api/settings", strings.NewReader(string(body)))
	r.Header.Set("Content-Type", "application/json")
	next, ok := s.proposed(httptest.NewRecorder(), r)
	if !ok || next.Preferences.ProjectFileCache {
		t.Fatal("a settings save without the preference turned the cache back on")
	}
}

func TestRefreshProjectFilesNeedsARunningLinuxGuest(t *testing.T) {
	s := testServer(t)
	if w := request(s, "POST", "/api/projects/refresh", s.origin, "{}", true); w.Code != 409 {
		t.Fatalf("stopped environment: %d %s", w.Code, w.Body)
	}
}
