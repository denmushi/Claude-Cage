package agentcli

import (
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/workbench"
)

// Issue #1448: a dpkg lock still held by another package manager after the
// guest's bounded wait is retryable and names the operation to run again.
// Every other failed job, including interrupted or broken package state and
// permission errors, stays a non-retryable job_failed.
func TestJobFailureRetryableOnlyForBusyPackageManager(t *testing.T) {
	for _, tc := range []struct {
		job       workbench.Job
		code      string
		next      string
		retryable bool
	}{
		{workbench.Job{Kind: "start", Error: "配置桌面服务失败：锁", Recovery: workbench.PackageManagerBusyRecovery}, "package_manager_busy", "environment.start", true},
		{workbench.Job{Kind: "environment-update", Error: "更新环境组件失败：锁", Recovery: workbench.PackageManagerBusyRecovery}, "package_manager_busy", "environment.update", true},
		{workbench.Job{Kind: "start", Error: "配置桌面服务失败：上次中断的软件安装未能自动补完"}, "job_failed", "doctor", false},
		{workbench.Job{Kind: "start", Error: "配置桌面服务失败：APT 没有取得软件包管理所需的系统权限"}, "job_failed", "doctor", false},
		{workbench.Job{Kind: "start", Error: "x", Recovery: "environment-restart"}, "job_failed", "doctor", false},
	} {
		got := jobFailure(tc.job)
		if got.Code != tc.code || got.NextAction != tc.next || got.Retryable != tc.retryable || got.Message != tc.job.Error {
			t.Errorf("%+v: got %+v", tc.job, got)
		}
	}
}
