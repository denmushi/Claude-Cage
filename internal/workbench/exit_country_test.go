package workbench

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
)

func TestLocationObservationRevokesUnsafeExitAndIgnoresPreviousRoute(t *testing.T) {
	for _, condition := range []string{"mainland", "listed IP", "unknown", "previous route"} {
		t.Run(condition, func(t *testing.T) {
			s, gate := grantedToolUpdateServer(t)
			cfg, _ := loadConfig(s.configPath)
			loc := Location{IP: "8.8.8.8", CountryCode: "CN", CheckedAt: time.Now()}
			s.locations = map[string]Location{"8.8.8.8": {IP: "8.8.8.8", CountryCode: "US", CheckedAt: time.Now()}}
			var probeErr error
			switch condition {
			case "listed IP":
				loc.IP, loc.CountryCode = "223.5.5.5", "US"
			case "unknown":
				loc.CountryCode, probeErr = "", errors.New("location unavailable")
			case "previous route":
				cfg.ProxyRevision = "previous-route"
			}
			before := gate.Status()
			if err := s.finishLocationProbe(t.Context(), &before, cfg, loc, probeErr); err != nil {
				t.Fatal(err)
			}
			want := cage.GateClosed
			if condition == "previous route" {
				want = cage.GateOpen
			}
			if gate.Status().Mode != want {
				t.Fatalf("gate mode=%s want=%s", gate.Status().Mode, want)
			}
			if condition == "unknown" || condition == "mainland" {
				if _, exists := s.locations["8.8.8.8"]; exists {
					t.Fatal("stale country evidence survived a new rejection")
				}
			}
		})
	}
}

func TestExitCountryCannotBeSkippedByStaticOrUnrestrictedMode(t *testing.T) {
	for _, policy := range []cage.ExitPolicy{{Mode: "static", IP: "8.8.8.8"}, {Mode: "dynamic", Scope: "any"}} {
		t.Run(policy.Mode, func(t *testing.T) {
			s := testServer(t)
			var calls atomic.Int32
			proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.WriteHeader(http.StatusServiceUnavailable)
			}))
			defer proxy.Close()
			cfg := cage.DefaultConfig()
			cfg.ProxyURL, cfg.ExitPolicy = proxy.URL, policy
			if state, _ := s.checkExitPolicy(context.Background(), cfg, "8.8.8.8"); state != cage.CheckUnknown || calls.Load() == 0 {
				t.Fatal("unavailable country lookup did not block or bypassed proxy")
			}
			s.locations = map[string]Location{"8.8.8.8": {IP: "8.8.8.8", CountryCode: "CN", CheckedAt: time.Now()}}
			if state, _ := s.checkExitPolicy(context.Background(), cfg, "8.8.8.8"); state != cage.CheckFailed {
				t.Fatal("mainland geolocation accepted")
			}
			s.locations["8.8.8.8"] = Location{IP: "8.8.8.8", CountryCode: "US", CheckedAt: time.Now()}
			if state, _ := s.checkExitPolicy(context.Background(), cfg, "8.8.8.8"); state != cage.CheckPassed {
				t.Fatal("verified non-mainland exit rejected")
			}
		})
	}
}

func TestSettingsExitTimeoutKeepsGrantedNetwork(t *testing.T) {
	s, gate := grantedToolUpdateServer(t)
	s.setJobForTest(Job{})
	cfg, _ := loadConfig(s.configPath)
	before := gate.Status()
	err := errors.Join(cage.ErrExitProbeTimeout, context.DeadlineExceeded)
	if e := s.finishLocationProbe(t.Context(), &before, cfg, Location{}, err); e != nil {
		t.Fatal(e)
	}
	after := gate.Status()
	if after.Mode != cage.GateOpen || !after.Until.Equal(before.Until) || before.Epoch != after.Epoch {
		t.Fatal("sampling timeout revoked or renewed an existing grant")
	}
}

func TestLateSettingsProbeCannotRevokeNextGrant(t *testing.T) {
	s, g := grantedToolUpdateServer(t)
	cfg, _ := loadConfig(s.configPath)
	before, err := s.locationProbeGate(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err = g.BeginCheck(); err != nil {
		t.Fatal(err)
	}
	grantTestGate(t, g)
	newer := g.Status()
	if err = s.finishLocationProbe(t.Context(), before, cfg, Location{IP: "8.8.8.8", CountryCode: "CN"}, nil); err != nil {
		t.Fatal(err)
	}
	if got := g.Status(); got.Mode != cage.GateOpen || got.Epoch != newer.Epoch || !got.Until.Equal(newer.Until) {
		t.Fatal("old observation revoked newer grant")
	}
}
func TestUnclassifiedDeadlineCannotDeferSettingsFailure(t *testing.T) {
	s, g := grantedToolUpdateServer(t)
	cfg, _ := loadConfig(s.configPath)
	before := g.Status()
	if e := s.finishLocationProbe(t.Context(), &before, cfg, Location{}, context.DeadlineExceeded); e != nil {
		t.Fatal(e)
	}
	if g.Status().Mode != cage.GateClosed {
		t.Fatal("only classified sampling timeouts may keep an existing grant")
	}
}

func TestStaticAddressViolationPrecedesUnavailableLocation(t *testing.T) {
	s := testServer(t)
	cfg := cage.DefaultConfig()
	cfg.ExitPolicy = cage.ExitPolicy{Mode: "static", IP: "8.8.4.4"}
	if state, _ := s.checkExitPolicy(t.Context(), cfg, "8.8.8.8"); state != cage.CheckFailed {
		t.Fatal("different static address must be rejected before geolocation")
	}
}

func TestRenewalReadsCurrentConfigBeforeExtendingGrant(t *testing.T) {
	s, gate := grantedToolUpdateServer(t)
	before := gate.Status()
	cfg, err := loadConfig(s.configPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Timezone = "Europe/London"
	if cfg.Fingerprint() == before.Configuration {
		cfg.Timezone = "Europe/Paris"
	}
	if err = writePrivate(s.configPath, cfg); err != nil {
		t.Fatal(err)
	}
	client, err := s.gateClient()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = client.Renew(t.Context(), before.Report.ID); err == nil || gate.Status().Mode != cage.GateClosed {
		t.Fatal("renewal outlived the persisted configuration", err)
	}
}
