package workbench

import (
	"bytes"
	"encoding/base64"
	"strings"
	"unicode"
	"unicode/utf8"
)

// HostCLIDiagnostic renders controller errors and notices as plain terminal text.
func HostCLIDiagnostic(message string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, message)
}

// cliScreen is a streaming allowlist for bytes written to an actual host
// terminal. Pipe output stays byte-for-byte intact. Control strings (including
// clipboard and file transfer requests) are consumed through their terminator;
// only the OSC payloads accepted by safeCLIOSC are forwarded.
type cliScreen struct {
	state   byte
	csi     []byte
	osc     []byte
	pending []byte
	invalid bool
	oscDrop bool
}

const cliOSCLimit = 512

// A status can include a base64-encoded 2048-byte message and other fields.
const cliStatusLimit = 4096

// OSC 52 copies up to 2 MiB of text, the same limit as the workbench terminal.
const cliClipboardLimit = 2 << 20

func (p *cliScreen) filter(chunk []byte, history bool) []byte {
	if len(p.pending) > 0 {
		chunk = append(p.pending, chunk...)
		p.pending = nil
	}
	out := make([]byte, 0, len(chunk))
	for len(chunk) > 0 {
		b := chunk[0]
		switch p.state {
		case 0:
			switch {
			case b == 0x1b:
				p.state = 'e'
			case b == 0x9b:
				p.state = '['
				p.csi = p.csi[:0]
				p.invalid = false
			case b == 0x9d:
				p.startOSC()
			case b == 0x90 || b == 0x98 || b == 0x9e || b == 0x9f:
				p.state = 's'
			case b >= 0x80:
				if !utf8.FullRune(chunk) {
					p.pending = append(p.pending, chunk...)
					return out
				}
				r, n := utf8.DecodeRune(chunk)
				if n > 1 && r >= 0xa0 {
					out = append(out, chunk[:n]...)
				}
				chunk = chunk[n:]
				continue
			case b >= 0x20 && b < 0x7f || b == '\r' || b == '\n' || b == '\t' || b == '\b':
				out = append(out, b)
			}
		case 'e':
			p.state = 0
			switch b {
			case '[':
				p.state = '['
				p.csi = p.csi[:0]
				p.invalid = false
			case ']':
				p.startOSC()
			case 'P', 'X', '^', '_':
				p.state = 's'
			case '(', ')':
				p.state = b
			case '7', '8', 'D', 'M', 'E', '=', '>':
				out = append(out, 0x1b, b)
			case 0x1b:
				p.state = 'e'
			}
		case '(', ')':
			if b == 'B' || b == '0' {
				out = append(out, 0x1b, p.state, b)
			}
			p.state = 0
		case 's':
			if b >= 0xc0 {
				// A UTF-8 continuation byte can be 0x9c, as in the title
				// prefix ✳ (E2 9C B3): only a lone 0x9c is an 8-bit ST.
				if !utf8.FullRune(chunk) {
					p.pending = append(p.pending, chunk...)
					return out
				}
				if _, n := utf8.DecodeRune(chunk); n > 1 {
					chunk = chunk[n:]
					continue
				}
			}
			if b == 0x07 || b == 0x9c {
				p.state = 0
			} else if b == 0x1b {
				p.state = 't'
			}
		case 't':
			if b == '\\' || b == 0x07 || b == 0x9c {
				p.state = 0
			} else if b != 0x1b {
				p.state = 's'
				continue
			}
		case 'o':
			switch {
			case b == 0x07:
				out = p.endOSC(out, history, "\x07")
			case b == 0x1b:
				p.state = 'q'
			case b >= 0xc0:
				if !utf8.FullRune(chunk) {
					p.pending = append(p.pending, chunk...)
					return out
				}
				if _, n := utf8.DecodeRune(chunk); n > 1 {
					p.appendOSC(chunk[:n])
					chunk = chunk[n:]
					continue
				}
				p.oscDrop = true
			case b == 0x9c:
				out = p.endOSC(out, history, "\x1b\\")
			case b < 0x20 || b >= 0x7f:
				p.oscDrop = true
			default:
				p.appendOSC(chunk[:1])
			}
		case 'q':
			if b == '\\' || b == 0x07 || b == 0x9c {
				out = p.endOSC(out, history, "\x1b\\")
			} else {
				p.oscDrop = true
				if b != 0x1b {
					p.state = 'o'
					continue
				}
			}
		case '[':
			if b >= 0x40 && b <= 0x7e {
				if !p.invalid && safeCLICSI(p.csi, b, history) {
					out = append(out, 0x1b, '[')
					out = append(out, p.csi...)
					out = append(out, b)
				}
				p.state = 0
			} else if (b >= '0' && b <= '9' || b == ';' || b == ':' || b == '?') && len(p.csi) < 128 {
				p.csi = append(p.csi, b)
			} else {
				p.invalid = true
			}
		}
		chunk = chunk[1:]
	}
	return out
}

func (p *cliScreen) startOSC() {
	p.state = 'o'
	p.osc = p.osc[:0]
	p.oscDrop = false
}

func (p *cliScreen) appendOSC(b []byte) {
	if p.oscDrop {
		return
	}
	limit := cliOSCLimit
	if bytes.HasPrefix(p.osc, []byte("7501;")) {
		limit = cliStatusLimit
	} else if bytes.HasPrefix(p.osc, []byte("52;")) {
		limit = len("52;c;") + base64.StdEncoding.EncodedLen(cliClipboardLimit)
	}
	if len(p.osc)+len(b) > limit {
		p.oscDrop = true
		return
	}
	p.osc = append(p.osc, b...)
}

func (p *cliScreen) endOSC(out []byte, history bool, st string) []byte {
	if !p.oscDrop && safeCLIOSC(p.osc, history) {
		out = append(out, 0x1b, ']')
		out = append(out, p.osc...)
		out = append(out, st...)
	}
	p.state = 0
	p.osc = p.osc[:0]
	p.oscDrop = false
	return out
}

// safeCLIOSC allows window titles (OSC 0/2), Program Status (OSC 7501) and
// clipboard writes (OSC 52). Title reports (CSI 21 t) stay blocked in
// safeCLICSI, so a title cannot be echoed back as terminal input. Replayed
// history would announce stale states or overwrite the host clipboard.
func safeCLIOSC(payload []byte, history bool) bool {
	code, text, ok := bytes.Cut(payload, []byte{';'})
	if !ok {
		return false
	}
	switch string(code) {
	case "0", "2":
		for _, r := range string(text) {
			if unicode.IsControl(r) {
				return false
			}
		}
		return true
	case "7501":
		if history {
			return false
		}
		for _, c := range text {
			if c < 0x20 || c > 0x7e {
				return false
			}
		}
		return true
	case "52":
		// Writes only: a "?" query would ask the host terminal to send its
		// clipboard back to the guest.
		selection, data, ok := bytes.Cut(text, []byte{';'})
		if history || !ok || len(selection) > 1 || len(selection) == 1 && selection[0] != 'c' {
			return false
		}
		decoded, err := base64.StdEncoding.DecodeString(string(data))
		return err == nil && len(decoded) <= cliClipboardLimit && utf8.Valid(decoded)
	}
	return false
}

func safeCLICSI(params []byte, final byte, history bool) bool {
	if len(params) > 0 && params[0] == '?' {
		if final != 'h' && final != 'l' {
			return false
		}
		for _, p := range strings.Split(string(params[1:]), ";") {
			switch p {
			case "1", "7", "12", "25", "47", "1000", "1002", "1003", "1004", "1005", "1006", "1015", "1047", "1048", "1049", "2004", "2026":
			default:
				return false
			}
		}
		return true
	}
	if bytes.IndexByte(params, '?') >= 0 {
		return false
	}
	if final == 'n' {
		return !history && (string(params) == "5" || string(params) == "6")
	}
	return strings.IndexByte("@ABCDEFGHJKLMPSTX`abdefgmdrsu", final) >= 0
}
