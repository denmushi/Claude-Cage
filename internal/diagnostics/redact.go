// Package diagnostics owns Cage's local, bounded diagnostic record. Never pass
// terminal traffic, user files, request bodies or credential objects to it.
package diagnostics

import (
	"regexp"
	"strings"
)

const ipv4Address = `(?:[0-9]{1,3}\.){3}[0-9]{1,3}`

// Require either eight groups, an embedded IPv4 tail, or "::". Matching any
// colon-separated hex would also erase timestamps and their diagnostic value.
const ipv6Address = `(?:(?:[0-9a-f]{1,4}:){7}[0-9a-f]{1,4}|(?:[0-9a-f]{1,4}:){6}` + ipv4Address + `|(?:[0-9a-f]{1,4}:){0,6}[0-9a-f]{0,4}::[0-9a-f:.]*)`

var patterns = []struct {
	re          *regexp.Regexp
	replacement string
}{
	{regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]`), ""},
	{regexp.MustCompile(`(?im)^(\s*(?:cookie|set-cookie|authorization|proxy-authorization)\s*[:=]).*$`), "${1} [redacted]"},
	{regexp.MustCompile(`(?i)(host key mismatch, server send:)\s*[^\r\n"]+`), "${1} [redacted key]"},
	{regexp.MustCompile(`(?is)-----BEGIN [^-]*(?:PRIVATE KEY|CERTIFICATE)-----.*?(?:-----END [^-]+-----|$)`), "[redacted key]"},
	{regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://[^\s<>"'` + "`" + `]+`), "[url]"},
	{regexp.MustCompile(`(?i)\b(?:Bearer|Basic)\s+[a-z0-9._~+/=-]+`), "[redacted authorization]"},
	{regexp.MustCompile(`(?i)(["']?(?:password|passwd|pwd|token|access[_-]?token|refresh[_-]?token|id[_-]?token|api[_-]?key|apikey|secret|client[_-]?secret|authorization|proxy-authorization|cookie|set-cookie|auth|credential|subscription[_-]?url)["']?\s*[:=]\s*)(?:"[^"\r\n]*"|'[^'\r\n]*'|[^\s,;}]+)`), "${1}[redacted]"},
	{regexp.MustCompile(`\b(?:sk-[A-Za-z0-9_-]{8,}|gh[pousr]_[A-Za-z0-9_]{12,}|github_pat_[A-Za-z0-9_]+|eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+)\b`), "[redacted token]"},
	// Imported proxy names are replaced with 24-character node IDs at runtime.
	{regexp.MustCompile(`\b(?:[a-fA-F0-9]{24,}|[a-fA-F0-9]{8}(?:-[a-fA-F0-9]{4}){3}-[a-fA-F0-9]{12})\b`), "[redacted id]"},
	// Lima formats socket paths with Go's %#q, usually as backtick strings.
	{regexp.MustCompile("(?i)`(?:[a-z]:[\\\\/]|/|\\\\\\\\)[^`\\r\\n]+`"), "`[home path]`"},
	// Consecutive drive paths can share one unquoted command line. Consume
	// the next drive separator too, but retain a trailing ": error". Older
	// records may have lost the drive letter just after a masked path.
	{regexp.MustCompile("(?i)(?:(?:[a-z]|\\[home path\\]):[\\\\/]|\\\\{1,2}Users[\\\\/])(?:[^\\r\\n\"'<>:`]|:[\\\\/])+"), "[home path]"},
	{regexp.MustCompile("(?i)/(?:Users|home|Volumes|mnt|media|private|tmp|var|opt|Applications|usr|etc|run)/[^\\r\\n\"'<>:`]+"), "[home path]"},
	// An apostrophe inside a name can leave a suffix after the mask, even
	// in an old log. Keep closing quotes followed by a space or an error.
	{regexp.MustCompile("\\[home path\\](?:'+[^\\s\"'<>:;,.`][^\\r\\n\"'<>:`]*)+"), "[home path]"},
	{regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`), "[email]"},
	// IPv6 must precede IPv4 so mapped addresses are removed as a whole. These
	// expressions also run in GuestRunner's Python re engine.
	{regexp.MustCompile(`(?i)(^|[^a-z0-9_])(?:\[` + ipv6Address + `(?:%[a-z0-9_.-]+)?\](?::[0-9]+)?|` + ipv6Address + `(?:%[a-z0-9_.-]+)?)`), "${1}[ip]"},
	{regexp.MustCompile(`\b` + ipv4Address + `\b(?::[0-9]+)?`), "[ip]"},
	// Older logs already contain masked IPs with their original ports attached.
	{regexp.MustCompile(`\[ip\]:[0-9]+`), "[ip]"},
}

// Core errors contain bare endpoints as well as URLs. Match the whole endpoint,
// including its port, before considering a dotted word in a diagnostic message.
const bareHost = `(?i:(?:[a-z0-9_][a-z0-9_-]*\.)+(?:xn--[a-z0-9-]+|[a-z]{2,}(?:-[a-z0-9-]+)?)\b\.?(?::[0-9]+)?)`
const operationLead = `(?:call |then |recovery=)`
const localeLead = `(?:Locale=|LANG=|LC_ALL=|locale \()`
const cageFile = `(?:lima\.yaml|setup\.sh|main\.go)`
const fileLead = `(?:writing|reading|opening) (?:` + cageFile + ` and )*`
const sourceLead = `panic at `

// usererror.Coded closes a message with （代码 <code>）. Dial-failure codes are
// dotted, so bareHost would mask them. The marker does not start on a word
// boundary, unlike the leads above, so it has to be its own alternative.
// The same dotted words without the marker are still hosts.
const diagnosticLead = `（代码 `

// The maintenance proxy code and the codes in docs/guide/network.md.
// Any other reason, an extra label, or a port remains a host.
const diagnosticCode = `(?:package\.source\.blocked|node\.(?:` +
	`bind\.(?:interface-missing|address-unavailable|refused)|` +
	`resolve\.(?:not-found|unavailable)|` +
	`connect\.(?:refused|timeout|unreachable|reset)|` +
	`handshake\.(?:reality|ech|host-key|http-302|session-closed|certificate|not-tls|rejected|timeout|closed|tls)|` +
	`forward\.closed))`

var hostInMessage = regexp.MustCompile(`(\b(?:` + operationLead + `|` + localeLead + `|` + fileLead + `|` + sourceLead + `)|` + diagnosticLead + `|\b)(` + bareHost + `)`)

// A filename such as setup.sh can also be an endpoint. Preserve only complete,
// known diagnostic forms. A port or a further domain label still masks the host.
var publicDiagnostic = regexp.MustCompile(`^(?:` +
	operationLead + `(?:network\.check|settings\.probe|proxy\.(?:route|select))|` +
	localeLead + `(?:C|[a-zA-Z]{2,3}_[a-zA-Z]{2,3})\.UTF-8|` +
	fileLead + cageFile + `|` +
	sourceLead + `main\.go:[0-9]+|` +
	diagnosticLead + diagnosticCode + `)$`)

func Redact(s string) string {
	return RedactWithPublicNames(s, nil)
}

// RedactWithPublicNames keeps exact public protocol names in Agent feedback.
// A URL, a host with a port or an additional domain label is still private.
func RedactWithPublicNames(s string, names map[string]bool) string {
	for _, p := range patterns {
		s = p.re.ReplaceAllString(s, p.replacement)
	}
	s = hostInMessage.ReplaceAllStringFunc(s, func(match string) string {
		if publicDiagnostic.MatchString(match) {
			return match
		}
		parts := hostInMessage.FindStringSubmatch(match)
		if names[strings.TrimSuffix(parts[2], ".")] {
			return match
		}
		return parts[1] + "[host]"
	})
	return strings.ToValidUTF8(s, "�")
}
