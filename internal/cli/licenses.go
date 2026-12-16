package cli

import (
	"fmt"

	agentvm "github.com/Lee-xeo/Claude-Cage"
)

// `licenses`: agent-vm's license, the notice about what is built into it,
// and the licenses of those parts, as embedded at build time.
func licensesCmd(args []string, io IO) int {
	if len(args) > 0 {
		fmt.Fprintf(io.Stderr, "Usage: %s licenses\n", Command)
		return 2
	}
	fmt.Fprint(io.Stdout, agentvm.License, "\n", agentvm.Notice, "\n", agentvm.ThirdPartyLicenses)
	return 0
}
