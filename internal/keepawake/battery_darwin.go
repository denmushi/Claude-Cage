package keepawake

import (
	"context"
	"errors"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
)

// LowBattery reports whether the Mac is on battery and below 20 percent.
func LowBattery(ctx context.Context) (bool, error) {
	cmd := exec.CommandContext(ctx, "/usr/bin/pmset", "-g", "batt")
	cmd.Env = append(cmd.Environ(), "LC_ALL=C")
	output, err := cmd.Output()
	if err != nil {
		return false, err
	}
	return parseBattery(string(output))
}

var batteryPercent = regexp.MustCompile(`\b([0-9]{1,3})%`)

func parseBattery(output string) (bool, error) {
	source, batteries, _ := strings.Cut(output, "\n")
	switch strings.TrimSpace(source) {
	case "Now drawing from 'AC Power'", "Now drawing from 'UPS Power'":
		return false, nil
	case "Now drawing from 'Battery Power'":
		percent := batteryPercent.FindStringSubmatch(batteries)
		if len(percent) == 2 {
			n, _ := strconv.Atoi(percent[1])
			if n <= 100 {
				return n < 20, nil
			}
		}
	}
	return false, errors.New("unrecognized Mac battery status")
}
