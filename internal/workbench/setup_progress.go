package workbench

import (
	"strconv"
	"strings"
	"time"
)

type SetupProgress struct {
	Phase          string  `json:"phase"`
	Label          string  `json:"label"`
	Received       *int64  `json:"received,omitempty"`
	Total          int64   `json:"total,omitempty"`
	System         string  `json:"system,omitempty"`
	Operation      string  `json:"operation,omitempty"`
	BytesPerSecond float64 `json:"bytes_per_second,omitempty"`
}

// Only fixed component names from the installer are displayed. Other output
// continues through the existing redacted operation log.
func parseSetupProgress(line string) *SetupProgress {
	line = strings.TrimSpace(line)
	if strings.HasPrefix(line, "CAGE_GUEST_BYTES ") {
		fields := strings.Fields(line)
		if len(fields) != 5 {
			return nil
		}
		name := guestProgressName(fields[1])
		received, err := strconv.ParseInt(fields[3], 10, 64)
		total, te := strconv.ParseInt(fields[4], 10, 64)
		if name == "" || err != nil || te != nil || received < 0 || total < 0 || (total > 0 && received > total) {
			return nil
		}
		label := "正在下载 " + name + " 系统镜像"
		switch fields[2] {
		case "download":
		case "verify":
			label = "正在校验 " + name + " 系统镜像"
		default:
			return nil
		}
		return &SetupProgress{Phase: "image", Label: label, Received: &received, Total: total, System: fields[1], Operation: fields[2]}
	}
	if strings.HasPrefix(line, "CAGE_IMAGE_BYTES ") {
		fields := strings.Fields(line)
		if len(fields) != 3 {
			return nil
		}
		received, err := strconv.ParseInt(fields[1], 10, 64)
		total, te := strconv.ParseInt(fields[2], 10, 64)
		if err != nil || te != nil || received < 0 || total < -1 || (total > 0 && received > total) {
			return nil
		}
		return &SetupProgress{Phase: "image", Label: "正在下载 Debian 13 镜像", Received: &received, Total: max(total, 0)}
	}
	if strings.HasPrefix(line, "CAGE_TOOL_BYTES ") {
		fields := strings.Fields(line)
		if len(fields) != 3 && len(fields) != 4 {
			return nil
		}
		received, err := strconv.ParseInt(fields[2], 10, 64)
		if err != nil || received < 0 {
			return nil
		}
		p := &SetupProgress{Phase: "tools", Received: &received}
		if len(fields) == 4 {
			total, err := strconv.ParseInt(fields[3], 10, 64)
			if err != nil || total <= 0 || received > total {
				return nil
			}
			p.Total = total
		}
		switch fields[1] {
		case "mise.tar.gz":
			p.Phase, p.Label = "packages", "正在下载 mise"
		case "code-server.deb":
			p.Label = "正在下载网页编辑器 code-server"
		case "chromium.deb":
			p.Phase, p.Label = "packages", "正在下载 Chromium 浏览器"
		case "gh.deb":
			p.Phase, p.Label = "packages", "正在下载 GitHub CLI"
		case "chromium-common.deb":
			p.Phase, p.Label = "packages", "正在下载 Chromium 公共资源"
		case "claude-code-linux-x64.tgz", "claude-code-linux-arm64.tgz":
			p.Label = "正在下载 Claude Code"
		default:
			return nil
		}
		return p
	}
	switch line {
	case "CAGE_IMAGE_READY":
		return &SetupProgress{Phase: "image", Label: "正在启动 Linux 基础环境"}
	case "CAGE_IMAGE_VERIFY":
		return &SetupProgress{Phase: "image", Label: "正在校验 Debian 镜像"}
	case "Installing packages inside VM...", "Installing base packages...":
		return &SetupProgress{Phase: "packages", Label: "正在安装 Linux 基础软件包"}
	case "Installing Python 3...":
		return &SetupProgress{Phase: "packages", Label: "正在安装 Python"}
	case "Installing Chromium...":
		return &SetupProgress{Phase: "packages", Label: "正在安装 Chromium 浏览器"}
	case "Installing Node.js 24...":
		return &SetupProgress{Phase: "packages", Label: "正在安装 Node.js 24"}
	case "Installing GitHub CLI...":
		return &SetupProgress{Phase: "packages", Label: "正在安装 GitHub CLI"}
	case "Installing mise...":
		return &SetupProgress{Phase: "packages", Label: "正在安装 mise"}
	case "Installing Claude Code...":
		return &SetupProgress{Phase: "tools", Label: "正在安装 Claude Code"}
	case "Installing code-server...":
		return &SetupProgress{Phase: "tools", Label: "正在安装网页编辑器 code-server"}
	}
	if strings.HasPrefix(line, "Running custom setup from ") {
		return &SetupProgress{Phase: "services", Label: "正在配置桌面服务"}
	}
	if label := cloudInitAPTLabel(line); label != "" {
		return &SetupProgress{Phase: "image", Label: label}
	}
	return nil
}

// cloudInitLine returns the guest's own text of a cloud-init output line that
// Lima relays during a first boot as `[cloud-init] …`, either bare or as a
// logrus `msg="…"` field. ok is false for any other line.
func cloudInitLine(line string) (string, bool) {
	if strings.HasPrefix(line, "time=") {
		_, quoted, ok := strings.Cut(line, " msg=")
		if !ok {
			return "", false
		}
		prefix, err := strconv.QuotedPrefix(quoted)
		if err != nil {
			return "", false
		}
		if line, err = strconv.Unquote(prefix); err != nil {
			return "", false
		}
	}
	return strings.CutPrefix(line, "[cloud-init] ")
}

// cloudInitAPTLabel names the APT step of the base system's first boot from
// a cloud-init output line that Lima relays as `[cloud-init] …`, either bare
// or as a logrus `msg="…"` field. Cage's later setup script prints the same
// APT lines without that prefix and keeps its own labels. APT reports only
// per-file sizes, never a total, so the step has no byte progress.
func cloudInitAPTLabel(line string) string {
	line, ok := cloudInitLine(line)
	if !ok {
		return ""
	}
	const index, install = "正在下载 Debian 软件索引", "正在安装基础依赖"
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return ""
	}
	switch {
	case fields[0] == "+" && len(fields) > 2 && fields[1] == "apt-get" && fields[2] == "update":
		return index
	case fields[0] == "+" && len(fields) > 2 && fields[1] == "apt-get" && fields[2] == "install":
		return install
	case strings.HasPrefix(fields[0], "Hit:") || strings.HasPrefix(fields[0], "Ign:"):
		return index
	case strings.HasPrefix(fields[0], "Get:"):
		// Index files have capitalised names (InRelease, Sources, Packages,
		// Translation-en); Debian package names are lower case.
		for _, f := range fields[min(3, len(fields)):min(5, len(fields))] {
			for _, name := range []string{"InRelease", "Release", "Sources", "Packages", "Translation-", "Contents-", "Components-"} {
				if strings.HasPrefix(f, name) {
					return index
				}
			}
		}
		if len(fields) >= 7 {
			return install
		}
	}
	for _, prefix := range []string{"Need to get ", "Selecting previously unselected package ", "Preparing to unpack ", "Unpacking ", "Setting up ", "Processing triggers for "} {
		if strings.HasPrefix(line, prefix) {
			return install
		}
	}
	return ""
}

func guestProgressName(system string) string {
	return map[string]string{"debian-12": "Debian 12", "debian-13": "Debian 13"}[system]
}

func (e *jobExecution) setSetupProgress(p *SetupProgress) {
	e.owner.mu.Lock()
	defer e.owner.mu.Unlock()
	if e.id != "" && e.id == e.owner.state.ID && e.owner.state.Running {
		e.owner.state.SetupProgress = p
		e.progressUpdated = time.Now()
	}
}
