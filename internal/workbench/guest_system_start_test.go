package workbench

import (
	"net/http"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/guestos"
	"github.com/Lee-xeo/Claude-Cage/internal/hostimage"
	"github.com/google/uuid"
)

func TestRecordedDebianInstallationRequiresMatchingLinuxHost(t *testing.T) {
	for _, arch := range []string{"amd64", "arm64"} {
		t.Run(arch, func(t *testing.T) {
			s := testServer(t)
			plan := hostimage.Plan{
				Host:    hostimage.Identity{System: "debian-12", Version: "12", Arch: arch},
				Version: "12", Format: "qcow2", Path: filepath.Join(s.profile, "debian.qcow2"),
			}
			install := guestos.Installation{Version: 1, System: plan.Host.System, ID: uuid.New(), Source: plan}
			if err := guestos.SaveInstallation(s.profile, install); err != nil {
				t.Fatal(err)
			}
			v, err := s.guestInstallView()
			match := runtime.GOOS == "linux" && runtime.GOARCH == arch
			if v.Available != match || (err == nil) != match {
				t.Fatalf("saved %s on %s/%s: available=%t, err=%v", arch, runtime.GOOS, runtime.GOARCH, v.Available, err)
			}
		})
	}
}

func TestUnsupportedGuestSystemCannotStartDebian(t *testing.T) {
	s := testServer(t)
	for _, system := range []string{"macos", "windows-11", "debian-12", "ubuntu-22.04", "ubuntu-24.04", "unknown"} {
		response := request(s, http.MethodPost, "/api/start", s.origin, `{"guest_system":"`+system+`"}`, true)
		if response.Code != http.StatusConflict || s.jobs.snapshot().ID != "" {
			t.Fatalf("%s: got %d, job %v", system, response.Code, s.jobs.snapshot())
		}
	}
}

func TestIncompleteInstallationPreventsImplicitLinuxStart(t *testing.T) {
	s := testServer(t)
	if err := guestos.SaveInstallation(s.profile, guestos.Installation{Version: 1, System: guestos.MacOS, ID: uuid.New()}); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{"{}", `{"guest_system":"debian-13"}`} {
		w := request(s, "POST", "/api/start", s.origin, body, true)
		if w.Code != http.StatusConflict || s.jobs.snapshot().ID != "" {
			t.Fatalf("created a Linux job from pending macOS (%s): %d", body, w.Code)
		}
	}
	if err := s.startEnvironment(false); err == nil || !strings.Contains(err.Error(), "原生客户机") {
		t.Fatalf("indirect Linux start: %v", err)
	}
}
