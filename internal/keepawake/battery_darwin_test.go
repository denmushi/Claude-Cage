package keepawake

import (
	"context"
	"testing"
	"time"
)

func TestPowerSourceAndBatteryThreshold(t *testing.T) {
	for _, tc := range []struct {
		output string
		low    bool
		ok     bool
	}{
		{"Now drawing from 'Battery Power'\n -InternalBattery-0 (id=7340131)\t19%; discharging", true, true},
		{"Now drawing from 'Battery Power'\n -InternalBattery-0 (id=7340131)\t20%; discharging", false, true},
		{"Now drawing from 'AC Power'\n -InternalBattery-0 (id=7340131)\t2%; charging", false, true},
		{"Now drawing from 'AC Power'\n", false, true},
		{"Now drawing from 'Battery Power'\n -InternalBattery-0 (id=7340131)\t(no estimate)", false, false},
		{"", false, false},
	} {
		low, err := parseBattery(tc.output)
		if low != tc.low || (err == nil) != tc.ok {
			t.Errorf("%q: low=%v err=%v", tc.output, low, err)
		}
	}
}

func TestReadMacPowerSource(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := LowBattery(ctx); err != nil {
		t.Fatal(err)
	}
}
