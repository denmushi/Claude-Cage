package workbench

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"al.essio.dev/pkg/shellescape"
	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/guestprofile"
	"github.com/Lee-xeo/Claude-Cage/internal/vm"
)

//go:embed guest_hostname.py
var guestHostnameScript string

const guestHostnameJob = "guest-hostname"

type hostnameChange struct {
	Instance          string
	IdentityUUID      string
	ProfileHostname   string
	IdentityHostname  string
	GuestHostname     string
	Target            string
	GuestWriteStarted bool
	Verified          bool
}

func (s *Server) canManageGuestHostname(r *http.Request) bool {
	return requestConnection(r) == "local" && s.localVMStorage() && !s.storageRecoveryStatus().Required
}

func (s *Server) hostnameChangePath() string {
	return filepath.Join(s.profile, "state", "hostname-change.json")
}

func (s *Server) hostnameChangePending() bool {
	_, err := os.Stat(s.hostnameChangePath())
	return !os.IsNotExist(err)
}

func (s *Server) guestHostnameHandler(w http.ResponseWriter, r *http.Request) {
	if !s.hasTrustedView(r) || !s.canManageGuestHostname(r) {
		http.Error(w, "只能在本机的 Lima 环境中修改主机名", http.StatusForbidden)
		return
	}
	var input struct {
		Hostname         string `json:"hostname"`
		ExpectedHostname string `json:"expected_hostname"`
		Recover          bool   `json:"recover"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&input) != nil || decoder.Decode(new(any)) != io.EOF ||
		input.Recover == (input.Hostname != "") || input.Recover == (input.ExpectedHostname != "") {
		http.Error(w, "主机名修改请求无效", http.StatusBadRequest)
		return
	}
	if !input.Recover {
		if err := (guestprofile.Options{Hostname: input.Hostname}).Validate(); err != nil {
			requestError(w, err)
			return
		}
	}
	jobTarget := "change"
	if input.Recover {
		jobTarget = "recover"
	}
	s.launchRequestWithTarget(w, r, guestHostnameJob, jobTarget, func() error {
		if input.Recover {
			return s.recoverHostnameChange()
		}
		return s.changeGuestHostname(input.ExpectedHostname, input.Hostname)
	})
}

func (s *Server) changeGuestHostname(expected, target string) error {
	if s.hostnameChangePending() {
		return errors.New("请先恢复上次中断的主机名修改")
	}
	s.mu.Lock()
	ready := s.ready && !s.closing
	s.mu.Unlock()
	if !ready || !s.localVMStorage() || s.storageRecoveryStatus().Required {
		return errors.New("Cage 环境尚未就绪")
	}
	ctx := s.operationContext()
	profile, err := guestprofile.Load(s.profile)
	if err != nil || profile == nil {
		return errors.New("找不到现有的设备配置")
	}
	instance := cage.InstanceName(s.profile, s.environmentDir())
	info, err := s.hookCurrentLima(ctx, instance)
	if err != nil || info.Identity == nil || info.Identity.Validate() != nil {
		return errors.New("找不到有效的 Lima 设备身份")
	}
	old, err := s.readGuestHostname(ctx)
	if err != nil {
		return err
	}
	if old != expected {
		return errors.New("当前主机名已变化，请刷新环境状态后重试")
	}
	if strings.EqualFold(old, target) {
		return errors.New("新主机名与当前主机名相同")
	}
	change := hostnameChange{
		Instance: instance, IdentityUUID: info.Identity.UUID, ProfileHostname: profile.Hostname, IdentityHostname: info.Identity.Hostname,
		GuestHostname: old, Target: target,
	}
	if err := writePrivate(s.hostnameChangePath(), change); err != nil {
		return fmt.Errorf("无法保存原主机名配置: %w", err)
	}
	if err := s.applyHostnameChange(ctx, profile, &change); err != nil {
		if change.Verified {
			return fmt.Errorf("新主机名已生效，完成保存失败: %w", err)
		}
		if rollbackErr := s.rollbackHostnameChange(change); rollbackErr != nil {
			return fmt.Errorf("修改主机名失败: %w；恢复原主机名配置失败: %w", err, rollbackErr)
		}
		return fmt.Errorf("修改主机名未完成，已恢复原主机名配置: %w", err)
	}
	return nil
}

func (s *Server) applyHostnameChange(ctx context.Context, profile *guestprofile.Profile, change *hostnameChange) error {
	s.setMessage("正在安全关闭 Chromium")
	if err := s.stopChromiumForHostname(ctx, profile); err != nil {
		return err
	}
	change.GuestWriteStarted = true
	if err := writePrivate(s.hostnameChangePath(), change); err != nil {
		change.GuestWriteStarted = false
		return fmt.Errorf("无法保存主机名修改进度: %w", err)
	}
	if err := s.runGuestHostnameScript(ctx, "change", *change); err != nil {
		return fmt.Errorf("写入来宾主机名失败: %w", err)
	}
	s.setMessage("正在重启 Cage 环境")
	if err := s.hookStopEnv(); err != nil {
		return fmt.Errorf("停止 Cage 环境失败: %w", err)
	}
	if err := s.writeHostnameMetadata(ctx, change.Instance, profile, change.Target, change.Target); err != nil {
		return err
	}
	if err := s.startHostnameEnvironment(); err != nil {
		return fmt.Errorf("启动 Cage 环境失败: %w", err)
	}
	if err := s.verifyGuestHostname(ctx, change.Target, true); err != nil {
		return err
	}
	completed := *change
	completed.Verified = true
	if err := writePrivate(s.hostnameChangePath(), completed); err != nil {
		return fmt.Errorf("无法保存主机名验证结果: %w", err)
	}
	*change = completed
	return s.finishHostnameChange(ctx, *change)
}

func (s *Server) recoverHostnameChange() error {
	data, err := os.ReadFile(s.hostnameChangePath())
	if err != nil {
		return fmt.Errorf("无法读取上次主机名修改记录: %w", err)
	}
	var change hostnameChange
	if err = json.Unmarshal(data, &change); err != nil ||
		change.Instance != cage.InstanceName(s.profile, s.environmentDir()) ||
		change.GuestHostname == "" || change.Target == "" ||
		change.ProfileHostname == "" || change.IdentityHostname == "" {
		return errors.New("上次主机名修改记录与当前 Cage 环境不匹配")
	}
	if change.IdentityUUID == "" {
		return errors.New("旧版主机名修改记录缺少设备 UUID，无法核对原设备。已保留修改记录与备份，请手动核对原环境后恢复")
	}
	ctx := s.operationContext()
	info, err := s.hookCurrentLima(ctx, change.Instance)
	if err != nil {
		return fmt.Errorf("无法核对待恢复环境的设备 UUID: %w", err)
	}
	if info.Identity == nil || info.Identity.UUID != change.IdentityUUID {
		return errors.New("当前设备 UUID 与主机名修改记录不符。已保留备份，请切回原设备后重试")
	}
	if change.Verified {
		if !s.vmRunning() {
			if err := s.startHostnameEnvironment(); err != nil {
				return fmt.Errorf("启动 Cage 环境失败: %w", err)
			}
		}
		if err := s.verifyGuestHostname(ctx, change.Target, true); err != nil {
			return err
		}
		return s.finishHostnameChange(ctx, change)
	}
	return s.rollbackHostnameChange(change)
}

func (s *Server) rollbackHostnameChange(change hostnameChange) error {
	s.setMessage("正在恢复原主机名配置")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	profile, err := guestprofile.Load(s.profile)
	if err != nil || profile == nil {
		return errors.New("无法读取需要恢复的设备配置")
	}
	if !change.GuestWriteStarted {
		if !s.vmRunning() {
			if err := s.startHostnameEnvironment(); err != nil {
				return fmt.Errorf("恢复 Cage 环境失败: %w", err)
			}
		}
		if err := s.startChromiumAfterHostname(ctx); err != nil {
			return err
		}
		return os.Remove(s.hostnameChangePath())
	}

	guestRestored := false
	if s.vmRunning() {
		if err := s.stopChromiumForHostname(ctx, profile); err != nil {
			return err
		}
		if err := s.runGuestHostnameScript(ctx, "restore", change); err != nil {
			return fmt.Errorf("恢复来宾主机名失败: %w", err)
		}
		guestRestored = true
		if err := s.hookStopEnv(); err != nil {
			return fmt.Errorf("停止 Cage 环境失败: %w", err)
		}
	}
	if err := s.writeHostnameMetadata(ctx, change.Instance, profile, change.IdentityHostname, change.ProfileHostname); err != nil {
		return err
	}
	startErr := s.startHostnameEnvironment()
	running := s.vmRunning()
	var restoredHostname string
	if running && guestRestored {
		restoredHostname, _ = s.readGuestHostname(ctx)
	}
	if running && restoredHostname != change.GuestHostname {
		// A previous startup may have failed with the VM already stopped. Once
		// it is reachable again, restore the saved guest files before retrying.
		if err := s.stopChromiumForHostname(ctx, profile); err != nil {
			return errors.Join(err, startErr)
		}
		if err := s.runGuestHostnameScript(ctx, "restore", change); err != nil {
			return fmt.Errorf("恢复来宾主机名失败: %w", errors.Join(err, startErr))
		}
		if err := s.startChromiumAfterHostname(ctx); err != nil {
			return errors.Join(err, startErr)
		}
		startErr = s.startHostnameEnvironment()
	}
	if startErr != nil {
		return fmt.Errorf("恢复后启动 Cage 环境失败: %w", startErr)
	}
	if err := s.verifyGuestHostname(ctx, change.GuestHostname, false); err != nil {
		return err
	}
	return s.finishHostnameChange(ctx, change)
}

func (s *Server) startHostnameEnvironment() error {
	err := s.hookStartEnv(false)
	// A failed egress check leaves the guest running with its network gate
	// closed. The hostname transaction checks the guest and browser itself.
	var networkErr networkCheckError
	if errors.As(err, &networkErr) {
		return nil
	}
	return err
}

func (s *Server) writeHostnameMetadata(ctx context.Context, instance string, profile *guestprofile.Profile, identityHostname, profileHostname string) error {
	err := s.withEnvironmentLima(func(l *vm.Lima) error {
		return l.SetGuestHostname(ctx, instance, identityHostname)
	})
	if err != nil {
		return fmt.Errorf("写入 Lima 启动元数据失败: %w", err)
	}
	next := *profile
	next.Hostname = profileHostname
	if err := guestprofile.Replace(s.profile, &next); err != nil {
		return fmt.Errorf("写入设备配置失败: %w", err)
	}
	return nil
}

func (s *Server) finishHostnameChange(ctx context.Context, change hostnameChange) error {
	if err := s.runGuestHostnameScript(ctx, "commit", change); err != nil {
		return fmt.Errorf("清理来宾主机名备份失败: %w", err)
	}
	return os.Remove(s.hostnameChangePath())
}

func (s *Server) runGuestHostnameScript(ctx context.Context, action string, change hostnameChange) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	command := []string{"sudo", "-n", "python3", "-", action, change.GuestHostname, change.Target}
	cmd := s.link().inputCommand(ctx, shellescape.QuoteCommand(command))
	cmd.Stdin = strings.NewReader(guestHostnameScript)
	var stderr fileControlStderr
	cmd.Stderr = &stderr
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Run(); err != nil {
		if detail := strings.TrimSpace(string(stderr.data)); detail != "" {
			return fmt.Errorf("%w: %s", err, detail)
		}
		return err
	}
	return nil
}

func (s *Server) readGuestHostname(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	data, err := s.guest(ctx, "hostname")
	if err != nil || strings.TrimSpace(string(data)) == "" {
		return "", errors.New("无法读取当前来宾主机名")
	}
	return strings.TrimSpace(string(data)), nil
}

func (s *Server) verifyGuestHostname(ctx context.Context, want string, verifyStatic bool) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	command := "systemctl is-active --quiet browser-session.service && hostname"
	wantOutput := want
	if verifyStatic {
		command += " && cat /etc/hostname"
		wantOutput += "\n" + want
	}
	data, err := s.guest(ctx, command)
	if err != nil || strings.TrimSpace(string(data)) != wantOutput {
		return errors.New("重启后主机名或浏览器就绪状态验证失败")
	}
	return nil
}

func (s *Server) stopChromiumForHostname(ctx context.Context, profile *guestprofile.Profile) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	stop := fmt.Sprintf(`set -eu
systemctl stop browser-session.service
test "$(systemctl show --property=Result --value browser-session.service)" = success
test "$(systemctl show --property=ActiveState --value browser-session.service)" = inactive
if pgrep -u %s -x 'chromium|chrome|chromium-browse' >/dev/null; then
	exit 1
else
	test "$?" -eq 1
fi
lock=%s
test ! -e "$lock"
test ! -L "$lock"`, shellescape.Quote(profile.BrowserUsername), shellescape.Quote(profile.BrowserHomePath()+"/profile/SingletonLock"))
	command := shellescape.QuoteCommand([]string{"sudo", "-n", "bash", "-c", stop})
	if _, err := s.guest(ctx, command); err != nil {
		return errors.New("Chromium 未能正常关闭，主机名未能安全修改")
	}
	return nil
}

func (s *Server) startChromiumAfterHostname(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if _, err := s.guest(ctx, "sudo -n systemctl start browser-session.service"); err != nil {
		return fmt.Errorf("重新启动 Chromium 失败: %w", err)
	}
	return nil
}
