package managedproxy

import "regexp"

// Windows rejects a connect from a socket bound to an adapter it cannot use
// with WSAEADDRNOTAVAIL (10049). Go formats Windows errors in US English when
// the system has that text and otherwise in the system language, so the core
// log can carry either form.
var interfaceDialRefusedLine = regexp.MustCompile(`(?i)\bconnectex:\s*(?:the requested address is not valid in its context|在其上下文中，该请求的地址无效)`)

// InterfaceDialRefused reports whether a proxy core log line records Windows
// refusing an outbound connection with WSAEADDRNOTAVAIL. It also matches
// redacted records.
func InterfaceDialRefused(line string) bool {
	return interfaceDialRefusedLine.MatchString(line)
}
