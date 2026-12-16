package host

import (
	"errors"
	"strings"
	"testing"
)

func TestHypervisorPreflightExplainsUnavailableHypervisor(t *testing.T) {
	ready := whpCapability{found: true, written: 4, present: 1}
	absent := whpCapability{found: true, written: 4}
	options := func(s string) func() (string, error) { return func() (string, error) { return s, nil } }
	unused := func() (string, error) { t.Fatal("boot options read while the hypervisor answered"); return "", nil }
	for _, c := range []struct {
		name    string
		cap     whpCapability
		boot    func() (string, error)
		want    []string
		without []string
	}{
		{"platform missing", whpCapability{}, unused, []string{HypervisorPlatformMissing}, []string{"检测结果"}},
		{"call failed", whpCapability{found: true, result: 0x80070005}, unused, []string{HypervisorNotReady, "HRESULT 0x80070005", "written=0"}, []string{"hypervisorlaunchtype"}},
		{"short write", whpCapability{found: true, written: 2, present: 1}, unused, []string{HypervisorNotReady, "written=2"}, nil},
		{"launch off", absent, options(" NOEXECUTE=OPTIN  HYPERVISORLAUNCHTYPE=OFF  FVEBOOT=2666496"), []string{HypervisorLaunchOff, HypervisorLaunchHint, "present=0"}, []string{HypervisorNotReady}},
		{"launch off lowercase", absent, options("hypervisorlaunchtype=off"), []string{HypervisorLaunchOff}, nil},
		{"launch auto", absent, options(" NOEXECUTE=OPTIN  HYPERVISORLAUNCHTYPE=AUTO"), []string{HypervisorNotReady, "为 Auto", "present=0"}, []string{HypervisorLaunchHint}},
		{"launch not recorded", absent, options(" NOEXECUTE=OPTIN  FVEBOOT=2666496"), []string{HypervisorLaunchUnchecked, HypervisorLaunchHint, "未包含"}, []string{HypervisorLaunchOff}},
		{"launch unknown value", absent, options("HYPERVISORLAUNCHTYPE=MAYBE"), []string{HypervisorLaunchUnchecked, "为 MAYBE"}, nil},
		{"options unreadable", absent, func() (string, error) { return "", errors.New("Access is denied.") }, []string{HypervisorLaunchUnchecked, HypervisorLaunchHint, "Access is denied."}, []string{HypervisorLaunchOff}},
	} {
		err := hypervisorPreflight(c.cap, c.boot)
		if err == nil {
			t.Fatalf("%s: preflight passed", c.name)
		}
		for _, s := range c.want {
			if !strings.Contains(err.Error(), s) {
				t.Fatalf("%s: %q lacks %q", c.name, err, s)
			}
		}
		for _, s := range c.without {
			if strings.Contains(err.Error(), s) {
				t.Fatalf("%s: %q has %q", c.name, err, s)
			}
		}
	}
	if err := hypervisorPreflight(ready, unused); err != nil {
		t.Fatalf("running hypervisor: %v", err)
	}
}
