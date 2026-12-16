package containerenv

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"strings"
	"time"
)

// containerScopes is the host user systemd view used by start recovery.
type containerScopes interface {
	Properties(ctx context.Context, unit string) (map[string]any, error)
	Stop(ctx context.Context, unit string) error
	Close()
}

var dockerIDPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Longer than the user manager's default 90 s stop timeout, so a leftover
// that ignores SIGTERM still reaches systemd's SIGKILL before Cage gives up.
const scopeStopTimeout = 100 * time.Second

// startExisting starts the stopped, already verified container. After a
// kernel OOM kill, rootless Docker can leave processes in the container's own
// systemd scope, and runc then refuses every start with "container's cgroup
// is not empty". Only when the engine reports this exact container as exited
// by OOM and systemd places its scope inside Cage's slice does Cage stop that
// one scope and retry once. It never removes or recreates the container,
// signals processes by PID, or touches any other unit.
func (r *Runtime) startExisting(ctx context.Context, id string, log io.Writer) error {
	_, err := r.output(ctx, "start", id)
	if err == nil || r.config.Engine != "docker" || !dockerIDPattern.MatchString(id) ||
		!strings.Contains(err.Error(), "container's cgroup is not empty") {
		return err
	}
	unit := "docker-" + id + ".scope"
	if cause := r.stopOOMScope(ctx, id, unit); cause != nil {
		return oomScopeDiagnostic(unit, cause, err)
	}
	if _, err := r.output(ctx, "start", id); err != nil {
		return fmt.Errorf("已停止该容器的残留 scope，但重试启动仍失败: %w", err)
	}
	if log != nil {
		fmt.Fprintln(log, "Stopped the leftover systemd scope after OOM and started the same container.")
	}
	return nil
}

func (r *Runtime) stopOOMScope(ctx context.Context, id, unit string) error {
	open := r.scopes
	if open == nil {
		open = openScopes
	}
	scopes, err := open(ctx)
	if err != nil {
		return fmt.Errorf("无法连接宿主用户 systemd: %w", err)
	}
	defer scopes.Close()
	slice, err := scopes.Properties(ctx, r.resourceSlice())
	if err != nil {
		return err
	}
	parent, _ := slice["ControlGroup"].(string)
	if slice["Description"] != "Cage container "+r.identity || slice["ActiveState"] != "active" || !strings.HasPrefix(parent, "/") || path.Clean(parent) != parent || path.Base(parent) != r.resourceSlice() {
		return fmt.Errorf("Cage 资源 slice %s 未处于预期的活动状态", r.resourceSlice())
	}
	scope, err := scopes.Properties(ctx, unit)
	if err != nil {
		return err
	}
	if scope["Slice"] != r.resourceSlice() || scope["ControlGroup"] != parent+"/"+unit || scope["ActiveState"] != "active" {
		return fmt.Errorf("scope 不在 Cage 资源 slice 内或不是活动状态（slice=%v active=%v cgroup=%v）", scope["Slice"], scope["ActiveState"], scope["ControlGroup"])
	}
	// Refresh Docker's view after the systemd queries, just before the stop.
	container, err := r.inspectContainer(ctx)
	if err != nil {
		return err
	}
	if container == nil || container.ID != id || container.Name != "/"+r.Name() || container.HostConfig.CgroupParent != r.resourceSlice() {
		return errors.New("容器身份与正在启动的容器不一致")
	}
	if err := checkContainerConfiguration(container); err != nil {
		return err
	}
	if s := container.State; s.Status != "exited" || !s.OOMKilled || s.Running || s.Paused || s.Restarting || s.Dead || s.Pid != 0 {
		return fmt.Errorf("容器不是已确认的 OOM 停止状态（status=%s oom_killed=%t exit_code=%d pid=%d）", s.Status, s.OOMKilled, s.ExitCode, s.Pid)
	}
	stopCtx, cancel := context.WithTimeout(ctx, scopeStopTimeout)
	defer cancel()
	if err := scopes.Stop(stopCtx, unit); err != nil {
		return fmt.Errorf("停止残留 scope 失败: %w", err)
	}
	return nil
}

func oomScopeDiagnostic(unit string, cause, startErr error) error {
	return fmt.Errorf("原容器未自动恢复：%v。请在服务器上以运行 Docker 的用户执行 `systemctl --user status %s` 查看该容器的进程状态。启动错误: %w", cause, unit, startErr)
}
