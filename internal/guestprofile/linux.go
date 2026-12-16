package guestprofile

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// Linux renders Cage-owned provisioning/control templates, never user commands.
// Service names and clipboard role names deliberately stay stable: only OS
// accounts, home directories and the chosen public device preferences change.
func (p *Profile) Linux(script string) string {
	if p == nil {
		return script
	}
	script = linuxHomePaths.ReplaceAllStringFunc(script, func(path string) string {
		m := linuxHomePaths.FindStringSubmatch(path)
		home := p.WorkHomePath()
		if m[1] == "cage-browser" {
			home = p.BrowserHomePath()
		}
		return home + m[2]
	})
	for _, rule := range linuxAccountRules {
		name := p.Username
		if rule.browser {
			name = p.BrowserUsername
		}
		script = rule.pattern.ReplaceAllString(script, rule.prefix+name+"${1}")
	}
	script = strings.NewReplacer("cage-browser ALL=", p.BrowserUsername+" ALL=", "cage ALL=", p.Username+" ALL=").Replace(script)
	script = strings.ReplaceAll(script, "useradd --create-home --shell /bin/bash "+p.BrowserUsername, "useradd --create-home --home-dir "+p.BrowserHomePath()+" --shell /bin/bash "+p.BrowserUsername)
	// Clipboard messages carry stable roles, not operating-system usernames.
	roles := fmt.Sprintf("{'cage': '%s', 'cage-browser': '%s'}", p.Username, p.BrowserUsername)
	for _, v := range []string{"user", "sys.argv[2]"} {
		script = strings.ReplaceAll(script, "pwd.getpwnam("+v+")", "pwd.getpwnam("+roles+".get("+v+", "+v+"))")
	}
	// Environments without a profile use PulseAudio's default null sink and input source.
	script = strings.ReplaceAll(script, "sink_name=null rate=48000 channels=2 format=s16le", "sink_name="+p.AudioName+" rate=48000 channels=2 format=s16le "+`sink_properties="device.description='`+p.AudioDescription+`'"`)
	script = strings.ReplaceAll(script, "source_name=null_input file=/run/audio-output/input.fifo format=s16le rate=48000 channels=1", "source_name="+p.AudioInputName()+" file=/run/audio-output/input.fifo format=s16le rate=48000 channels=1 "+`source_properties="device.description='`+p.AudioDescription+`'"`)
	script = strings.ReplaceAll(script, "set-default-sink null\n", "set-default-sink "+p.AudioName+"\n")
	script = strings.ReplaceAll(script, "set-default-source null_input", "set-default-source "+p.AudioInputName())
	script = strings.ReplaceAll(script, "set-default-source null.monitor", "set-default-source "+p.AudioName+".monitor")
	script = strings.ReplaceAll(script, "--device=null.monitor", "--device="+p.AudioName+".monitor")
	script = strings.ReplaceAll(script, "audio-input null_input", "audio-input "+p.AudioInputName())
	script = strings.ReplaceAll(script, "2880x1800", fmt.Sprintf("%dx%d", p.DisplayWidth, p.DisplayHeight))
	script = strings.ReplaceAll(script, "--window-size=1440,900", fmt.Sprintf("--window-size=%d,%d", p.BrowserWidth, p.BrowserHeight))
	if p.GPUBackend == "virgl" {
		script = strings.ReplaceAll(script, "/usr/bin/Xtigervnc :77 -geometry ", "/usr/bin/Xtigervnc :77 -rendernode /dev/dri/renderD128 -geometry ")
		script = strings.ReplaceAll(script, `Xtigervnc "$DISPLAY" -geometry `, `Xtigervnc "$DISPLAY" -rendernode /dev/dri/renderD128 -geometry `)
		// Dependencies and both accounts must exist before checking DRI3.
		marker := "# New website passwords belong to the host vault. Keep existing browser data."
		if !strings.Contains(script, "# CAGE_VIRGL_SETUP") {
			script = strings.Replace(script, marker, p.virGLSetup()+"\n"+marker, 1)
		}
	}
	manifestName, _ := json.Marshal(p.ExtensionName)
	script = strings.ReplaceAll(script, `"name": "Cage browser panes"`, `"name": `+string(manifestName))
	// The unpacked extension ID is derived from its path. Give each new
	// environment a saved path as well as a configurable display name.
	script = strings.ReplaceAll(script, "/usr/local/lib/cage-split", "/usr/local/lib/browser-panes-"+p.ExtensionSuffix)
	flags := p.GraphicsFlags()
	if p.WebGL == "disabled" {
		flags = append(flags, "--disable-3d-apis", "--disable-webgl")
	}
	if p.Canvas == "blocked" {
		flags = append(flags, "--disable-reading-from-canvas")
	}
	for _, flag := range flags {
		if strings.Contains(script, fmt.Sprintf("%q", flag)) {
			continue
		}
		script = strings.ReplaceAll(script, `"--no-first-run",`, `"--no-first-run", `+fmt.Sprintf("%q", flag)+",")
	}
	return script
}

func (p *Profile) virGLSetup() string {
	return `# CAGE_VIRGL_SETUP
cage_vnc_help=$(/usr/bin/Xtigervnc -help 2>&1 || true)
if ! printf '%s' "$cage_vnc_help" | grep -qi rendernode; then
  echo 'This guest needs TigerVNC with DRI3 rendernode support; select a newer Linux image.' >&2
  exit 1
fi
test -c /dev/dri/renderD128 || { echo 'VirGL render node is unavailable in this guest.' >&2; exit 1; }
cage_virgl_arch=$(dpkg --print-architecture)
for cage_virgl_pkg in libgl1-mesa-dri libegl1 mesa-vulkan-drivers; do
  # 读完查询输出，避免 grep 提前关闭管道时 pipefail 把 SIGPIPE 当成缺包。
  if ! dpkg-query -W -f='${Architecture}:${Status}\n' "$cage_virgl_pkg" 2>/dev/null |
    grep -Fx -e "${cage_virgl_arch}:install ok installed" -e 'all:install ok installed' >/dev/null; then
    cage_apt_get update
    cage_apt_get install -y --no-install-recommends libgl1-mesa-dri libegl1 mesa-vulkan-drivers
    break
  fi
done
unset cage_virgl_arch cage_virgl_pkg
cage_render_group=$(stat -c %G /dev/dri/renderD128)
getent group "$cage_render_group" >/dev/null
sudo usermod -a -G "$cage_render_group" ` + p.Username + `
sudo usermod -a -G "$cage_render_group" ` + p.BrowserUsername + `
sudo -u ` + p.BrowserUsername + ` test -r /dev/dri/renderD128
sudo -u ` + p.BrowserUsername + ` test -w /dev/dri/renderD128
`
}

var linuxHomePaths = regexp.MustCompile(`/home/(cage-browser|cage)([/\s"']|$)`)

type accountRule struct {
	pattern *regexp.Regexp
	prefix  string
	browser bool
}

var linuxAccountRules = func() []accountRule {
	var rules []accountRule
	for _, old := range []string{"cage-browser", "cage"} {
		for _, prefix := range []string{"User=", "Group=", "-u ", `"-u", "`, "-o ", "-g ", "id ", "id -u ", "enable-linger ", "--shell /bin/bash ", "-G pulse-access ", "ALL=(", "getpwnam('", "getgrnam('", `getpwnam("`, `getgrnam("`, "= "} {
			rules = append(rules, accountRule{regexp.MustCompile(regexp.QuoteMeta(prefix+old) + `([^A-Za-z0-9_-]|$)`), prefix, old == "cage-browser"})
		}
	}
	return rules
}()

func (p *Profile) WorkUser() string {
	if p == nil {
		return "cage"
	}
	return p.Username
}
func (p *Profile) BrowserUser() string {
	if p == nil {
		return "cage-browser"
	}
	return p.BrowserUsername
}

// AudioInputName derives a matching PulseAudio input source name from the
// profile's audio sink name without introducing guest or product identifiers.
func (p *Profile) AudioInputName() string {
	if p == nil || p.AudioName == "" {
		return "null_input"
	}
	if strings.HasPrefix(p.AudioName, "alsa_output.") {
		return "alsa_input." + strings.TrimPrefix(p.AudioName, "alsa_output.")
	}
	const suffix = "_input"
	base := p.AudioName
	if len(base)+len(suffix) > 120 {
		base = base[:120-len(suffix)]
	}
	return base + suffix
}
