package remotehost

import (
	"context"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Lee-xeo/Claude-Cage/deploy/cloud"
	"github.com/Lee-xeo/Claude-Cage/internal/host"
	"golang.org/x/crypto/ssh"
)

func runSSH(client *ssh.Client, command string, input io.Reader) ([]byte, error) {
	session, err := client.NewSession()
	if err != nil {
		return nil, err
	}
	defer session.Close()
	out := &limitedOutput{limit: 64 << 10}
	session.Stdout, session.Stderr, session.Stdin = out, io.Discard, input
	err = session.Run(command)
	return out.Bytes(), err
}

func lifecycleCommand(p HostProfile, action string, extra ...string) string {
	args := []string{"bash", "-c", cloud.Lifecycle, "cage-cloud", action, p.Executable, p.ConfigPath}
	args = append(args, extra...)
	for i := range args {
		args[i] = shellQuote(args[i])
	}
	return strings.Join(args, " ")
}

func deploymentError(err error) error {
	var exit *ssh.ExitError
	if errors.As(err, &exit) {
		messages := map[int]string{
			61: "需要 Linux x86_64 或 ARM64 服务器，请使用普通 SSH 用户登录",
			62: "服务器缺少 rootless 容器所需的用户映射、工具、FUSE、TUN 或 cgroup v2",
			63: "SSH 用户的 systemd 用户服务不可用",
			64: "自动部署需要由字母、数字、点、短横线、下划线和斜杠组成的绝对配置路径",
			65: "目标目录或服务已属于其他配置。请选择空的配置目录，或填写已安装的 Cage 程序路径",
			66: "找不到指定的 Cage 程序。首次自动部署请将程序路径设为 cage",
			67: "此服务器正在部署 Cage，请稍后重新连接",
			68: "配置目录所在磁盘需要至少 7 GiB 可用空间",
			69: "部署包传输校验失败，请重新部署",
			70: "服务器的独立容器引擎启动失败，请检查用户服务日志和 cgroup 委派",
			71: "服务器无法加载或校验工作环境镜像，请检查磁盘空间",
			72: "服务器准备工作环境失败，可查看配置目录中的 cloud-host/setup.log 后重试",
			74: "下载容器引擎失败，请检查服务器的网络后重试",
			75: "服务器无法获取固定版本的 Debian 基础镜像，请检查云端网络后重试",
			76: "服务器安装工具失败。详细日志位于配置目录的 cloud-host/build 下",
			73: "云端 Cage 用户服务启动失败，请检查服务器用户服务日志",
			77: "服务器的 systemd 用户服务未委派 cpu、memory、pids 控制器。请管理员为 user@<UID>.service 添加 drop-in（如 /etc/systemd/system/user@.service.d/delegate.conf，写入 [Service] 与 Delegate=cpu memory pids），执行 systemctl daemon-reload 后重新登录或重启该用户管理器，再重新部署",
			78: "云端部署包与服务器 CPU 架构不匹配，请使用匹配该服务器架构的部署包",
			79: "上次部署已生成镜像或配置。请使用原安装包继续部署，或为新安装包选择空的配置目录",
			80: "SSH 用户的 D-Bus 会话总线不可用。Debian 或 Ubuntu 请检查 dbus-user-session 是否已安装，重新登录后再试。若启用了 linger，请管理员在保存任务后重启该用户的 systemd 用户服务",
			81: "服务器找不到 iptables 或 ip 命令。请检查 iptables 和 iproute2 是否已安装",
		}
		if message := messages[exit.ExitStatus()]; message != "" {
			return failure("cloud_setup_failed", message)
		}
	}
	return failure("server_entry_failed", "云端 Cage 未就绪，请检查服务器上的 Cage 程序、配置路径和用户服务")
}

// ARM64 首装没有匹配包时单独提示，避免尝试上传默认的 amd64 包。
func missingCloudPayload(arch string) error {
	if arch == "arm64" {
		return failure("payload_missing", "目标服务器为 Linux ARM64，此客户端未随附 ARM64 云端部署包；请使用包含 ARM64 部署包的构建，或按云端部署说明手动部署")
	}
	return failure("payload_missing", "此客户端缺少云端部署包，请安装包含部署包的 Cage")
}

// SSH reads the archive as a stream. Report whole percentages without loading it into memory.
type uploadProgress struct {
	size, sent int64
	last       int
	phase      func(string)
}

func (p *uploadProgress) Write(data []byte) (int, error) {
	p.sent += int64(len(data))
	percent := int(p.sent * 100 / p.size)
	if percent != p.last {
		p.last = percent
		if percent == 100 {
			p.phase("cloud_install")
		} else {
			p.phase("cloud_upload_" + strconv.Itoa(percent))
		}
	}
	return len(data), nil
}

func cloudEntry(ctx context.Context, client *ssh.Client, p HostProfile, deploy bool, phase func(string)) ([]byte, error) {
	return cloudEntryWithPayloadDir(ctx, client, p, deploy, phase, "")
}

func cloudEntryWithPayloadDir(ctx context.Context, client *ssh.Client, p HostProfile, deploy bool, phase func(string), payloadDir string) ([]byte, error) {
	command, err := ServerEntryCommand(p)
	if err != nil {
		return nil, err
	}
	if p.Platform == "linux" && p.Executable == "cage" {
		// 已有程序的 server-entry 失败时可能写日志，使新配置目录不再为空。
		control := `"$(dirname -- "${CLAUDE_CAGE_CONFIG:-$HOME/.claude-cage/config.json}")/control.json"`
		if p.ConfigPath != "" {
			// 显式路径按远端 Linux 的规则清理，与 Cage 读取配置时一致。
			control = shellQuote(path.Join(path.Dir(path.Clean(p.ConfigPath)), "control.json"))
		}
		command = "exec sh -c " + shellQuote("[ -f "+control+" ] && "+command)
	}
	if out, err := runSSH(client, command, nil); err == nil {
		return out, nil
	}
	if p.Platform == "windows" {
		// A Windows host must never fall through to the Linux/rootless-Docker
		// installer. Provisioning the interactive user is a separate operation.
		return nil, failure("windows_server_not_ready", "Windows Cage 服务尚未就绪，请检查已部署的服务和配置路径；不能在此主机运行 Linux 部署包")
	}
	phase("cloud_detect")
	out, err := runSSH(client, lifecycleCommand(p, "probe"), nil)
	if err != nil {
		return nil, deploymentError(err)
	}
	switch result := string(out); result {
	case "missing", "missing:amd64", "missing:arm64":
		if !deploy {
			return nil, failure("deployment_required", "此主机尚未部署 Cage。部署将在 SSH 用户的目录中安装 Cage 和独立容器环境。")
		}
		arch := "amd64" // 兼容旧版的 missing 探测结果。
		if result == "missing:arm64" {
			arch = "arm64"
		}
		if payloadDir == "" {
			binary, err := host.Executable()
			if err != nil {
				return nil, err
			}
			payloadDir = filepath.Dir(binary)
		}
		payload := filepath.Join(payloadDir, "cloud-linux-"+arch+".tar")
		sum, err := os.ReadFile(payload + ".sha256")
		digest := strings.TrimSpace(string(sum))
		if errors.Is(err, os.ErrNotExist) {
			return nil, missingCloudPayload(arch)
		}
		if err != nil || !regexp.MustCompile("^[a-f0-9]{64}$").MatchString(digest) {
			return nil, failure("payload_missing", "无法读取云端部署包校验值，请检查 Cage 安装")
		}
		file, err := os.Open(payload)
		if errors.Is(err, os.ErrNotExist) {
			return nil, missingCloudPayload(arch)
		}
		if err != nil {
			return nil, failure("payload_missing", "无法读取云端部署包，请检查 Cage 安装")
		}
		defer file.Close()
		info, err := file.Stat()
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			return nil, failure("payload_missing", "云端部署包无效，请检查 Cage 安装")
		}
		input := io.TeeReader(file, &uploadProgress{size: info.Size(), phase: phase})
		phase("cloud_upload_0")
		if _, err = runSSH(client, lifecycleCommand(p, "install", digest), input); err != nil {
			return nil, deploymentError(err)
		}
	case "manual", "managed":
		if out, err := runSSH(client, lifecycleCommand(p, "entry"), nil); err == nil {
			return out, nil
		}
		phase("cloud_start")
		if _, err := runSSH(client, lifecycleCommand(p, "start"), nil); err != nil {
			return nil, deploymentError(err)
		}
	default:
		return out, nil
	}
	phase("server_handshake")
	for i := 0; i < 40; i++ {
		if out, err := runSSH(client, lifecycleCommand(p, "entry"), nil); err == nil {
			return out, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	return nil, failure("server_start_timeout", "云端服务已请求启动，但连接入口尚未就绪，请检查用户服务日志后重连")
}
