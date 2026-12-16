package workbench

import (
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
	"github.com/Lee-xeo/Claude-Cage/internal/usererror"
)

func TestPackageFailurePreservesInstallProxyRejection(t *testing.T) {
	const log = "E: Failed to fetch [url] Invalid response from proxy: HTTP/1.1 403 Forbidden\n" +
		"E: Failed to fetch [url] SSL connection failed: unexpected eof while reading\n" +
		"APT_FAILED exit=100 command=apt-get update\n"
	cause := errors.New("exit status 1")
	rejected := maintenanceProxyFailure("安装或更新环境软件", cause, []string{"blocked.example:443"}, "", log)
	message := diagnostics.Redact(rejected.Error())
	if strings.Contains(message, "blocked.example") {
		t.Fatalf("proxy destination leaked into the job log: %v", message)
	}
	if got := diagnostics.Redact("package.source.blocked （代码 package.source.blocked.example）"); strings.Contains(got, "package.source") {
		t.Fatalf("an ordinary hostname was treated as a diagnostic: %s", got)
	}
	err := packageInstallFailure("启动环境", cause, log+message+"\n")
	if usererror.Code(err) != maintenanceBlockedCode || !strings.Contains(err.Error(), "安装代理已拦截") || strings.Contains(err.Error(), "blocked.example") {
		t.Fatalf("wrong job failure or exposed destination: %v", err)
	}
	if err := packageInstallFailure("启动环境", cause, message+"\n"+log); err == nil || !strings.Contains(err.Error(), "下载连接提前中断") {
		t.Fatalf("stale denial from a previous attempt: %v", err)
	}
}

func TestPackageInstallFailureClassification(t *testing.T) {
	const cmd = "APT_FAILED exit=100 command=apt-get install -y --no-install-recommends git curl ripgrep\n"
	for _, tc := range []struct {
		name, log string
		reason    string
		pkg       string
	}{
		{"dns", "Err:1 https://deb.debian.org/debian trixie InRelease\n  Temporary failure resolving 'deb.debian.org'\n" + cmd, "无法解析下载服务器域名", "git curl ripgrep"},
		{"dns-nodata", "E: Failed to fetch https://deb.debian.org/debian/pool/main/n/nodejs/nodejs.deb  Something wicked happened resolving 'deb.debian.org:https' (-5 - No address associated with hostname)\n" + cmd, "无法解析下载服务器域名", "git curl ripgrep"},
		{"timeout", "Could not connect to 10.0.2.2:7890 (10.0.2.2). - connect (110: Connection timed out)\n" + cmd, "连接下载服务器失败或超时", "git curl ripgrep"},
		{"tls_eof", "E: Failed to fetch https://deb.debian.org/pkg.deb  OpenSSL error: unexpected eof while reading\n" + cmd, "APT 下载连接提前中断", "git curl ripgrep"},
		{"missing", "E: Unable to locate package ripgrep-x\n" + cmd, "找不到所需的软件包", "ripgrep-x"},
		{"candidate", "E: Package 'fd-find' has no installation candidate\nnext line\n" + cmd, "找不到所需的软件包", "fd-find"},
		{"interrupted", "E: dpkg was interrupted, you must manually run 'sudo dpkg --configure -a' to correct the problem.\n" + cmd, "上次中断的软件安装未能自动补完", "git curl ripgrep"},
		{"unknown", "something odd happened\n" + cmd, "没有可识别的原因", "git curl ripgrep"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := packageInstallFailure("安装 Linux 基础软件包", errors.New("exit status 1"), "Installing base packages...\n"+tc.log)
			if err == nil {
				t.Fatal("expected failure")
			}
			for _, want := range []string{"安装 Linux 基础软件包失败", tc.reason, "失败命令：apt-get install", "涉及软件包：" + tc.pkg, "错误输出末尾"} {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("missing %q: %v", want, err)
				}
			}
			if strings.Contains(err.Error(), "7890") || strings.Contains(err.Error(), "deb.debian.org") {
				t.Fatalf("unredacted address: %v", err)
			}
		})
	}
}

// Issue #1448: only a package-manager lock held by another live process is recoverable by
// waiting. Interrupted or broken package state and missing permissions keep the
// plain, non-retryable failure.
func TestPackageInstallFailureLockBusyIsRecoverable(t *testing.T) {
	const services = "APT_FAILED exit=100 command=apt-get install -y --no-install-recommends tigervnc-standalone-server xdg-utils\n"
	const update = "APT_FAILED exit=100 command=apt-get update\n"
	const replay = "APT_FAILED exit=2 command=dpkg --configure -a\n"
	for _, tc := range []struct {
		name, log, reason string
		busy              bool
	}{
		{"lists-lock", "E: Could not get lock /var/lib/apt/lists/lock. It is held by process 812 (apt-get)\nN: Be aware that removing the lock file is not a solution and may break your system.\nE: Unable to lock directory /var/lib/apt/lists/\n" + update, aptLockBusyReason, true},
		{"lists-permission", "E: Could not open lock file /var/lib/apt/lists/lock - open (13: Permission denied)\nE: Unable to lock directory /var/lib/apt/lists/\n" + update, "没有取得软件包管理所需的系统权限", false},
		{"frontend-lock", "Waiting for cache lock: Could not get lock /var/lib/dpkg/lock-frontend. It is held by process 812 (unattended-upgr)\nE: Could not get lock /var/lib/dpkg/lock-frontend. It is held by process 812 (unattended-upgr)\nN: Be aware that removing the lock file is not a solution and may break your system.\nE: Unable to acquire the dpkg frontend lock (/var/lib/dpkg/lock-frontend), is another process using it?\n" + services, aptLockBusyReason, true},
		{"old-wait-then-missing", "Waiting for cache lock: Could not get lock /var/lib/dpkg/lock-frontend. It is held by process 812\nE: Unable to locate package fixture\n" + services, "软件源中找不到", false},
		{"legacy-lock", "E: Could not get lock /var/lib/dpkg/lock-frontend - open (11: Resource temporarily unavailable)\n" + services, aptLockBusyReason, true},
		{"dpkg-replay-lock", "dpkg: error: dpkg frontend lock was locked by another process with pid 812\nNote: removing the lock file is always wrong, can damage the locked area\n" + replay, aptLockBusyReason, true},
		{"dpkg-named-holder", "dpkg: error: dpkg frontend lock was locked by /usr/bin/python3.13 process with pid 2\n" + replay, aptLockBusyReason, true},
		{"permission", "E: Could not open lock file /var/lib/dpkg/lock-frontend - open (13: Permission denied)\nE: Unable to acquire the dpkg frontend lock (/var/lib/dpkg/lock-frontend), are you root?\n" + services, "没有取得软件包管理所需的系统权限", false},
		{"interrupted", "E: dpkg was interrupted, you must manually run 'sudo dpkg --configure -a' to correct the problem.\n" + services, "上次中断的软件安装未能自动补完", false},
		{"broken", "The following packages have unmet dependencies:\n openbox : Depends: libobt2v5 but it is not going to be installed\nE: Unable to correct problems, you have held broken packages.\n" + services, "没有可识别的原因", false},
		{"replay-fails", "dpkg: error processing package openbox (--configure):\n installed openbox package post-installation script subprocess returned error exit status 1\n" + replay, "没有可识别的原因", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := packageInstallFailure("配置桌面服务", errors.New("exit status 1"), tc.log)
			if err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("reason %q missing: %v", tc.reason, err)
			}
			var recovery *jobRecoveryError
			busy := errors.As(err, &recovery) && recovery.Recovery == PackageManagerBusyRecovery
			if busy != tc.busy {
				t.Fatalf("busy = %t, want %t: %v", busy, tc.busy, err)
			}
			if tc.busy && (!strings.Contains(err.Error(), "package.lock.busy") || !strings.Contains(err.Error(), "不会删除锁文件")) {
				t.Fatalf("busy failure lacks code or safe next step: %v", err)
			}
		})
	}
}

func TestPackageManagerBusyReachesJobRecovery(t *testing.T) {
	var manager jobManager
	defer manager.close()
	log := "E: Could not get lock /var/lib/dpkg/lock-frontend. It is held by process 812 (apt-get)\nAPT_FAILED exit=100 command=apt-get install -y xdg-utils\n"
	if _, err := manager.submit(&sync.Mutex{}, "start", 0, nil, nil, func() error {
		return packageInstallFailure("配置桌面服务", errors.New("exit status 100"), log)
	}); err != nil {
		t.Fatal(err)
	}
	job := awaitJobIdle(t, &manager)
	if job.Recovery != PackageManagerBusyRecovery || !strings.Contains(job.Error, aptLockBusyReason) {
		t.Fatalf("job = %+v", job)
	}
}

func TestPackageInstallFailureWithoutMarkerFallsBack(t *testing.T) {
	if err := packageInstallFailure("安装", errors.New("x"), "Installing base packages...\nboom"); err != nil {
		t.Fatalf("no evidence must keep the generic path: %v", err)
	}
}

func TestPackageInstallFailureBoundsAndRedacts(t *testing.T) {
	log := strings.Repeat("noise\n", 50) + "proxy=http://user:pass@127.0.0.1:7890 token=abc123 " + strings.Repeat("x", 500) + "\nAPT_FAILED exit=1 command=apt-get update\n"
	msg := packageInstallFailure("安装", errors.New("x"), log).Error()
	for _, bad := range []string{"user:pass", "127.0.0.1", "abc123"} {
		if strings.Contains(msg, bad) {
			t.Fatalf("leaked %q: %s", bad, msg)
		}
	}
	if len(msg) > 1500 || strings.Count(msg, "noise") > aptTailLines {
		t.Fatalf("not bounded: %d", len(msg))
	}
}

// The first-boot Debian dependency script runs under cloud-init, and Lima
// relays its output as `[cloud-init] …` lines, bare or inside logrus msg="…".
// Its APT marker must still name the stage, not end as a bare exit 1 (#1486).
func TestPackageInstallFailureReadsCloudInitRelayedMarker(t *testing.T) {
	guest := []string{
		"Updating Debian APT 3.0.3 to a version with the delayed-item memory fix...",
		"Get:1 http://deb.debian.org/debian-security trixie-security/main amd64 apt amd64 3.0.4 [1,404 kB]",
		"Err:2 http://deb.debian.org/debian-security trixie-security/main amd64 libapt-pkg7.0 amd64 3.0.4",
		"  403  Forbidden [IP: 151.101.2.132 80]",
		"E: Failed to fetch http://deb.debian.org/debian-security/pool/updates/main/a/apt/libapt-pkg7.0_3.0.4_amd64.deb  403  Forbidden [IP: 151.101.2.132 80]",
		"E: Unable to fetch some archives, maybe run apt-get update or try with --fix-missing?",
		"APT_FAILED exit=100 command=apt-get install -y --only-upgrade --no-install-recommends apt libapt-pkg7.0",
		"+ CODE=1",
		"+ exit 1",
	}
	logrus := func(s string) string {
		return `time="2026-12-04T10:00:00+08:00" level=info msg=` + strconv.Quote("[cloud-init] "+s)
	}
	for name, wrap := range map[string]func(string) string{
		"logrus": logrus,
		"bare":   func(s string) string { return "[cloud-init] " + s },
	} {
		t.Run(name, func(t *testing.T) {
			var log strings.Builder
			for _, line := range guest {
				log.WriteString(wrap(line) + "\n")
			}
			log.WriteString("Error: Failed to start base VM. Full log: local diagnostic logs\n")
			err := packageInstallFailure("安装基础依赖", errors.New("exit status 1"), log.String())
			if err == nil {
				t.Fatal("a relayed APT marker fell back to the bare exit status")
			}
			msg := err.Error()
			for _, want := range []string{"安装基础依赖失败", "APT 未能从软件源下载部分文件", "失败命令：apt-get install", "涉及软件包：apt libapt-pkg7.0", "403  Forbidden", "可复用缓存"} {
				if !strings.Contains(msg, want) {
					t.Fatalf("missing %q: %s", want, msg)
				}
			}
			for _, bad := range []string{"deb.debian.org", "151.101", "http://", "time=", "msg=", "[cloud-init]", "退出码"} {
				if strings.Contains(msg, bad) {
					t.Fatalf("leaked %q: %s", bad, msg)
				}
			}
		})
	}
}

func TestPackageInstallFailureReadsOlderSetupOutput(t *testing.T) {
	const output = "E: Unable to locate package missing-package\n"
	const payload = "exit=100 command=apt-get install missing-package\n"
	cause := errors.New("exit status 100")
	current := packageInstallFailure("安装", cause, output+"APT_FAILED "+payload)
	older := packageInstallFailure("安装", cause, output+"CAGE_APT_FAILED "+payload)
	if current == nil || older == nil || current.Error() != older.Error() {
		t.Fatalf("old setup output lost its failure details: current=%v older=%v", current, older)
	}
}

func TestPackageInstallFailureReportsKeptPartialDownload(t *testing.T) {
	const marker = "APT_FAILED exit=100 command=apt-get install -y --no-install-recommends claude-desktop\n"
	const tail = "Err:1 https://downloads.claude.ai/claude-desktop/apt/stable/main arm64 claude-desktop arm64 1.0\n  Connection timed out\nE: Failed to fetch https://downloads.claude.ai/claude-desktop.deb  Connection timed out\n"
	err := packageInstallFailure("安装", errors.New("exit status 100"), tail+"APT_PARTIAL bytes=7864320\n"+marker)
	if err == nil {
		t.Fatal("expected failure")
	}
	msg := err.Error()
	for _, want := range []string{"连接下载服务器失败或超时", "7.5 MiB", "APT 会尝试复用匹配的缓存"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("missing %q: %s", want, msg)
		}
	}
	if strings.Contains(msg, "APT_PARTIAL") {
		t.Fatalf("partial marker leaked into the output tail: %s", msg)
	}
	for name, log := range map[string]string{
		"none":  tail + marker,
		"zero":  tail + "APT_PARTIAL bytes=0\n" + marker,
		"stale": "APT_PARTIAL bytes=4096\n" + tail + marker,
	} {
		if msg := packageInstallFailure("安装", errors.New("x"), log).Error(); strings.Contains(msg, "未完成的软件包") {
			t.Fatalf("%s: reported a partial download that was not kept: %s", name, msg)
		}
	}
	if msg := packageInstallFailure("安装", errors.New("x"), tail+"APT_PARTIAL bytes=2048\n"+marker).Error(); !strings.Contains(msg, "2 KiB") {
		t.Fatalf("small partial size: %s", msg)
	}
}
