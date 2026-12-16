//go:build !windows

package workbench

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"al.essio.dev/pkg/shellescape"
	"github.com/Lee-xeo/Claude-Cage/internal/cage"
)

func TestAttachRetriesTransientSSHWithCurrentManifest(t *testing.T) {
	s := transferMountServer(t, true, "current")
	manifest, err := json.Marshal(cage.RequiredGuestManifest())
	if err != nil {
		t.Fatal(err)
	}
	snapshot := "{\"token\":\"guest-token\"}\nvnc-secret\n" + string(manifest)
	var attempts atomic.Int32
	home := t.TempDir()
	mobileTestSSHRewrite(t, s, home, []string{"HOME=" + home, "PATH=/usr/bin:/bin"}, func(command string) string {
		if !strings.Contains(command, "/etc/workbench/components.updating") {
			return ":"
		}
		if attempts.Add(1) == 1 {
			return "exit 255"
		}
		return "printf '%s\\n' " + shellescape.Quote(snapshot)
	})
	installMockBrowserTransport(s, func(*http.Request) (*http.Response, error) { return okHealthResponse(), nil })
	if err := s.attach(); err != nil {
		t.Fatal(err)
	}
	if attempts.Load() != 2 || !s.ready || s.guestUpdateRequired {
		t.Fatalf("after SSH retry: attempts=%d ready=%t update=%t", attempts.Load(), s.ready, s.guestUpdateRequired)
	}
}
