package workbench

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/guestprofile"
	"github.com/Lee-xeo/Claude-Cage/internal/vm"
	"github.com/lima-vm/lima/v2/pkg/guestidentity"
)

func TestGuestHostnameRecoveryRequiresOriginalIdentity(t *testing.T) {
	s := testServer(t)
	current, err := guestidentity.New()
	if err != nil {
		t.Fatal(err)
	}
	s.deviceReset.currentLima = func(context.Context, string) (vm.IdentityInfo, error) {
		return vm.IdentityInfo{Identity: current}, nil
	}
	s.deviceReset.startEnv = func(bool) error { t.Fatal("started the wrong environment"); return nil }
	s.deviceReset.stopEnv = func() error { t.Fatal("stopped the wrong environment"); return nil }
	change := hostnameChange{
		Instance: cage.InstanceName(s.profile, s.environmentDir()), ProfileHostname: "old",
		IdentityHostname: "old", GuestHostname: "old", Target: "new", GuestWriteStarted: true,
	}
	for _, uuid := range []string{"", "e0fe0f8b-d3e2-478f-b00b-ae27ef8bcbad"} {
		change.IdentityUUID = uuid
		for _, verified := range []bool{false, true} {
			change.Verified = verified
			if err := writePrivate(s.hostnameChangePath(), change); err != nil {
				t.Fatal(err)
			}
			if err := s.recoverHostnameChange(); err == nil || !strings.Contains(err.Error(), "UUID") {
				t.Fatalf("uuid=%q verified=%t: recovery returned %v", uuid, verified, err)
			}
			if _, err := os.Stat(s.hostnameChangePath()); err != nil {
				t.Fatalf("lost original recovery record: %v", err)
			}
		}
	}
	for _, replace := range []func() error{
		func() error { return s.executeQuickDeviceReset(nil, false) },
		func() error { return s.executeRebuildDeviceReset(guestprofile.Options{}, false) },
		func() error { return s.restoreDeviceArchive("12345678") },
	} {
		if err := replace(); err == nil || !strings.Contains(err.Error(), "主机名修改") {
			t.Fatalf("identity replacement with pending journal returned %v", err)
		}
	}
}

func TestGuestHostnameStartAcceptsOfflineGuest(t *testing.T) {
	s := testServer(t)
	startErr := errors.New("VM failed to start")
	s.deviceReset.startEnv = func(bool) error { return startErr }
	if err := s.startHostnameEnvironment(); !errors.Is(err, startErr) {
		t.Fatalf("VM startup error lost: %v", err)
	}
	s.deviceReset.startEnv = func(bool) error { return networkCheckError{errors.New("network gate closed")} }
	if err := s.startHostnameEnvironment(); err != nil {
		t.Fatalf("running guest waiting for egress verification: %v", err)
	}
}

func TestGuestHostnameScriptIsNeutral(t *testing.T) {
	lower := strings.ToLower(guestHostnameScript)
	for _, forbidden := range []string{"claude-cage", "cage", "guest", "vm"} {
		if strings.Contains(lower, forbidden) {
			t.Fatalf("guest_hostname.py must not contain %q", forbidden)
		}
	}
	for _, want := range []string{"/var/lib/misc/hostname-change.json", "/run/lock/hostname-change.lock"} {
		if !strings.Contains(guestHostnameScript, want) {
			t.Fatalf("guest_hostname.py missing neutral path %q", want)
		}
	}
}

func TestCanManageGuestHostnameCrossPlatform(t *testing.T) {
	s := testServer(t)
	localReq := httptest.NewRequest(http.MethodPost, "/api/environment/device-reset/hostname", nil)
	localReq.Header.Set(connectionHeader, "local")
	if !s.canManageGuestHostname(localReq) {
		t.Fatal("expected local Lima VM storage to allow hostname management on all host platforms")
	}

	proxiedReq := httptest.NewRequest(http.MethodPost, "/api/environment/device-reset/hostname", nil)
	if s.canManageGuestHostname(proxiedReq) {
		t.Fatal("expected request without local connection header to be rejected")
	}

	remoteReq := httptest.NewRequest(http.MethodPost, "/api/environment/device-reset/hostname", nil)
	remoteReq.Header.Set(connectionHeader, "remote-1")
	if s.canManageGuestHostname(remoteReq) {
		t.Fatal("expected remote connection to be rejected")
	}

	s.clientOnly = true
	if s.canManageGuestHostname(localReq) {
		t.Fatal("expected client-only server without local VM storage to be rejected")
	}
}

func TestGuestHostnameHandlerValidation(t *testing.T) {
	s := testServer(t)

	// Requests without the local connection header must be forbidden.
	w := desktopRequestForTest(s, http.MethodPost, "/api/environment/device-reset/hostname", []byte(`{"hostname":"my-pc","expected_hostname":"old-pc"}`))
	if w.Code != http.StatusForbidden {
		t.Fatalf("missing local header status=%d want=%d", w.Code, http.StatusForbidden)
	}

	localDesktopPost := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, s.origin+"/api/environment/device-reset/hostname", strings.NewReader(body))
		req.Header.Set("Origin", s.origin)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(connectionHeader, "local")
		req.AddCookie(&http.Cookie{Name: s.cookieName(), Value: s.session})
		req.AddCookie(&http.Cookie{Name: s.cookieName() + "-desktop", Value: trustedViewProof(s.token)})
		rec := httptest.NewRecorder()
		s.handler().ServeHTTP(rec, req)
		return rec
	}

	cases := []struct {
		name string
		body string
		want int
	}{
		{"empty body", `{}`, http.StatusBadRequest},
		{"recover with hostname", `{"recover":true,"hostname":"my-pc","expected_hostname":"old-pc"}`, http.StatusBadRequest},
		{"missing expected", `{"hostname":"my-pc"}`, http.StatusBadRequest},
		{"invalid hostname", `{"hostname":"123-bad","expected_hostname":"old-pc"}`, http.StatusBadRequest},
		{"unknown field", `{"hostname":"my-pc","expected_hostname":"old-pc","extra":1}`, http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := localDesktopPost(tc.body)
			if rec.Code != tc.want {
				t.Fatalf("status=%d want=%d body=%s", rec.Code, tc.want, rec.Body.String())
			}
		})
	}
}
