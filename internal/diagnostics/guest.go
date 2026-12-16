package diagnostics

import (
	"encoding/json"
	"strings"
)

// GuestRunner uses the same redaction expressions as the host, before journald
// receives service output. stdin and systemd notify sockets remain inherited.
func GuestRunner() string {
	rules := make([][2]string, 0, len(patterns))
	for _, p := range patterns {
		rules = append(rules, [2]string{p.re.String(), strings.ReplaceAll(p.replacement, "${1}", `\g<1>`)})
	}
	b, _ := json.Marshal(rules)
	return "#!/usr/bin/python3\n" + `import json, os, re, select, signal, subprocess, sys
rules = [(re.compile(pattern), replacement) for pattern, replacement in json.loads(` + string(mustJSON(string(b))) + `)]
host_in_message = re.compile(` + string(mustJSON(hostInMessage.String())) + `)
public_diagnostic = re.compile(` + string(mustJSON(publicDiagnostic.String())) + `)
private_block_begin = re.compile(` + string(mustJSON(privateBlockBegin.String())) + `)
def redact_host(match):
    return match[0] if public_diagnostic.fullmatch(match[0]) else match[1] + '[host]'
# Handle stop signals before the child exists, so a stop that arrives while
# it is starting is still forwarded and reported as requested. Use a wakeup
# pipe with select() so a signal delivered right before entering read() cannot
# sit pending behind a blocking pipe read until the child exits.
child = None
stopped_signal = 0
def forward(sig):
    try:
        child.send_signal(sig)
    except ProcessLookupError:
        pass
def stop(sig, _frame):
    global stopped_signal
    stopped_signal = sig
    if child is not None:
        forward(sig)
wake_r, wake_w = os.pipe()
os.set_blocking(wake_r, False)
os.set_blocking(wake_w, False)
signal.set_wakeup_fd(wake_w, warn_on_full_buffer=False)
for sig in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP):
    signal.signal(sig, stop)
child = subprocess.Popen(sys.argv[1:], stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
if stopped_signal:
    forward(stopped_signal)
fd = child.stdout.fileno()
os.set_blocking(fd, False)
# A disconnected journal must not kill the service or turn its exit code
# into Python's 120 on the final stdout flush. Keep draining the child.
log_open = True
def write_log(line):
    global log_open
    if not log_open:
        return
    try:
        print(line, flush=True)
    except (BrokenPipeError, ConnectionResetError):
        log_open = False
        with open(os.devnull, 'wb') as sink:
            os.dup2(sink.fileno(), sys.stdout.fileno())
private_key = False
def emit(data):
    global private_key
    line = data.decode('utf-8', 'replace')
    if private_block_begin.search(line):
        private_key = True
    if private_key:
        if '-----END ' in line:
            private_key = False
        return
    for pattern, replacement in rules:
        line = pattern.sub(lambda match: match.expand(replacement), line)
    write_log(host_in_message.sub(redact_host, line).rstrip())
buf = bytearray()
discarding = False
while True:
    ready, _, _ = select.select([fd, wake_r], [], [])
    if wake_r in ready:
        try:
            while os.read(wake_r, 4096):
                pass
        except BlockingIOError:
            pass
    if fd not in ready:
        continue
    try:
        chunk = os.read(fd, 8192)
    except BlockingIOError:
        continue
    if not chunk:
        if discarding:
            write_log('[oversized output line omitted]')
        elif buf:
            emit(bytes(buf))
        break
    pos = 0
    while log_open and pos < len(chunk):
        nl = chunk.find(b'\n', pos)
        if discarding:
            if nl == -1:
                break
            write_log('[oversized output line omitted]')
            discarding = False
            pos = nl + 1
            continue
        if nl != -1:
            part = chunk[pos:nl + 1]
            if len(buf) + len(part) > 24576:
                buf.clear()
                write_log('[oversized output line omitted]')
            else:
                buf.extend(part)
                emit(bytes(buf))
                buf.clear()
            pos = nl + 1
        else:
            part = chunk[pos:]
            if len(buf) + len(part) > 24576:
                buf.clear()
                discarding = True
            else:
                buf.extend(part)
            break
child.stdout.close()
signal.set_wakeup_fd(-1)
os.close(wake_r)
os.close(wake_w)
code = child.wait()
if stopped_signal and code in (-stopped_signal, 128 + stopped_signal):
    code = 0
sys.exit(code if code >= 0 else 128-code)
`
}
func mustJSON(v string) []byte { b, _ := json.Marshal(v); return b }
