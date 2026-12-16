package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
)

func firstStartWithIsolatedProxy(t *testing.T) *Server {
	t.Helper()
	// The startup path validates Lima's socket length before it reaches the
	// proxy. Keep the isolated profile short, including on Windows CI where
	// TMP normally points inside a per-run directory under RUNNER_TEMP.
	switch runtime.GOOS {
	case "darwin", "linux":
		t.Setenv("TMPDIR", "/tmp")
	case "windows":
		root := os.Getenv("RUNNER_TEMP")
		if root == "" {
			var err error
			root, err = os.UserHomeDir()
			if err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv("TMP", root)
		t.Setenv("TEMP", root)
	}
	s := testServer(t)
	if err := writePrivate(filepath.Join(s.profile, "environment.json"), cage.EnvironmentRecord{Directory: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	setupUnreachableManagedProxy(t, s)
	physical, validate, start := physicalProxyInterface, validateProxyCore, startProxyCore
	t.Cleanup(func() { physicalProxyInterface, validateProxyCore, startProxyCore = physical, validate, start })
	physicalProxyInterface = func(context.Context) (string, error) { return "test-uplink", nil }
	validateProxyCore = func(context.Context, string, managedproxy.Store) error { return nil }
	startProxyCore = func(context.Context, string, managedproxy.Store) error { return nil }
	s.exe = filepath.Join(s.profile, "missing-test-executable")
	return s
}

func TestFirstStartReportsUnreachableProxyBeforeImageSetup(t *testing.T) {
	s := firstStartWithIsolatedProxy(t)
	if _, err := s.submitJob("start", func() error { return s.startEnvironment(false) }); err != nil {
		t.Fatal(err)
	}
	s.jobs.workers.Wait()
	job := s.jobs.snapshot()
	if job.SetupProgress != nil || !strings.Contains(job.Error, "代理出口预检未通过") || !strings.Contains(job.Error, "首跳状态未确定") || !strings.Contains(job.Error, "代理连接失败") {
		t.Fatalf("expected a proxy preflight failure before image preparation, got %+v", job)
	}
}

func TestFirstStartChecksEncryptedDNSBeforeImageSetup(t *testing.T) {
	s := firstStartWithIsolatedProxy(t)
	// A successful exit lookup does not establish that the configured
	// resolver is reachable. Keep the actual DNS query on a closed local port.
	old := probeEnvironmentLocation
	t.Cleanup(func() { probeEnvironmentLocation = old })
	probeEnvironmentLocation = func(context.Context, cage.Config, Preferences) (Location, error) {
		return Location{IP: "8.8.8.8", CountryCode: "US"}, nil
	}
	if _, err := s.submitJob("start", func() error { return s.startEnvironment(false) }); err != nil {
		t.Fatal(err)
	}
	s.jobs.workers.Wait()
	job := s.jobs.snapshot()
	if job.SetupProgress != nil || !strings.Contains(job.Error, "加密 DNS") || !strings.Contains(job.Error, "再测试一次") {
		t.Fatalf("unreachable DNS should be reported before creating the image: %+v", job)
	}
	// A build with a disk can finish from cached packages. The intentionally
	// missing executable will fail only after image setup has been reached.
	dir := filepath.Join(s.profile, "state", "lima", baseBuildInstance)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"lima.yaml", "disk"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.submitJob("start", func() error { return s.startEnvironment(false) }); err != nil {
		t.Fatal(err)
	}
	s.jobs.workers.Wait()
	if job := s.jobs.snapshot(); job.SetupProgress == nil || strings.Contains(job.Error, "加密 DNS") {
		t.Fatalf("blocked existing build before setup: %+v", job)
	}
}

func TestStartEnvironmentRejectsLimaSocketPathBeforeProxy(t *testing.T) {
	profile := filepath.Join(t.TempDir(), strings.Repeat("private-path-", 9))
	if err := os.MkdirAll(profile, 0700); err != nil {
		t.Fatal(err)
	}
	s := &Server{profile: profile, configPath: filepath.Join(profile, "config.json")}
	data, err := json.Marshal(cage.EnvironmentRecord{Directory: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profile, "environment.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	// No configuration or proxy exists yet. The path diagnostic should come
	// first and never include the private directory.
	err = s.startEnvironment(false)
	if !errors.Is(err, cage.ErrLimaSocketPathTooLong) || !strings.Contains(err.Error(), "更短的本地目录") ||
		strings.Contains(err.Error(), profile) {
		t.Fatalf("start did not report a path-free Lima preflight failure: %v", err)
	}
	if err := os.WriteFile(filepath.Join(profile, "container.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.startEnvironment(false); err == nil || errors.Is(err, cage.ErrLimaSocketPathTooLong) {
		t.Fatalf("container should report its own invalid config without checking Lima: %v", err)
	}
}

// Reading the machine identity initializes Lima in the workbench process.
// The next CLI process (including the stop used by settings and quit) must
// see the user's original Lima home. Run the workbench side in a subprocess
// so its process-wide Lima initialization cannot affect other tests.
func TestRunCageAfterLimaInitialization(t *testing.T) {
	const role = "CAGE_TEST_LIMA_PROCESS"
	const wantHome = "CAGE_TEST_EXPECTED_LIMA_HOME"
	const testArg = "-test.run=^TestRunCageAfterLimaInitialization$"
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	switch os.Getenv(role) {
	case "child":
		if got, want := os.Getenv("LIMA_HOME"), os.Getenv(wantHome); want == "" || got != want {
			t.Fatalf("child LIMA_HOME = %q, want %q", got, want)
		}
	case "workbench":
		s := testServer(t)
		s.exe = exe
		if err := writePrivate(filepath.Join(s.profile, "environment.json"), cage.EnvironmentRecord{Directory: t.TempDir()}); err != nil {
			t.Fatal(err)
		}
		home := t.TempDir()
		t.Setenv("LIMA_HOME", home)
		t.Setenv(wantHome, home)
		_, _ = s.hookCurrentLima(context.Background(), "default")
		if got := os.Getenv("LIMA_HOME"); got != home {
			t.Fatalf("reading the identity left LIMA_HOME = %q, want the user's %q", got, home)
		}
		t.Setenv(role, "child")
		if _, err := s.submitJob("stop", func() error { return s.runCage(testArg) }); err != nil {
			t.Fatal(err)
		}
		s.jobs.workers.Wait()
		if job := s.jobs.snapshot(); job.Error != "" {
			t.Fatalf("runCage: %s\n%s", job.Error, job.Log)
		}
	default:
		t.Setenv(role, "workbench")
		cmd := exec.CommandContext(t.Context(), exe, testArg)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("workbench subprocess: %v\n%s", err, out)
		}
	}
}

func TestRunCagePreservesOriginalVMError(t *testing.T) {
	if os.Getenv("CAGE_TEST_START_FAILURE_HELPER") == "1" {
		fmt.Fprintln(os.Stderr, "Error: QEMU 启动失败：WHPX: Failed to enable nested virtualization, hr=80370302 token=private-test-token")
		fmt.Fprintln(os.Stderr, "Error: Failed to start base VM. Full log: local diagnostic logs")
		os.Exit(7)
	}
	t.Setenv("CAGE_TEST_START_FAILURE_HELPER", "1")
	s := testServer(t)
	if err := writePrivate(s.profile+string(os.PathSeparator)+"environment.json", map[string]string{"directory": t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	s.exe = exe
	if _, err := s.submitJob("setup", func() error { return s.runCage("-test.run=^TestRunCagePreservesOriginalVMError$") }); err != nil {
		t.Fatal(err)
	}
	job := awaitJobIdle(t, &s.jobs)
	if !strings.Contains(job.Error, "80370302") || strings.Contains(job.Error, "private-test-token") || !strings.Contains(job.Log, "Failed to start base VM") {
		t.Fatalf("lost or exposed the original error: %+v", job)
	}
}

// A QEMU guest memory failure alone does not say whether physical memory or
// commit headroom ran out (issue #1395), so on Windows the hint names both
// and does not claim either.
func TestGuestMemoryFailureHintNamesBothWindowsMeasures(t *testing.T) {
	windows := guestMemoryFailureHint("windows")
	for _, part := range []string{"可用物理内存", "系统提交余量", "随时变化", "调低内存上限", "系统管理大小的页面文件"} {
		if !strings.Contains(windows, part) {
			t.Fatalf("Windows hint does not name %q: %s", part, windows)
		}
	}
	for _, goos := range []string{"linux", "darwin"} {
		if hint := guestMemoryFailureHint(goos); strings.Contains(hint, "提交") || strings.Contains(hint, "页面文件") {
			t.Fatalf("%s hint mentions Windows commit: %s", goos, hint)
		}
	}
	for _, part := range []string{"瞬时采样", "可用物理内存", "系统管理大小的页面文件"} {
		if !strings.Contains(windowsCommitLowHint, part) {
			t.Fatalf("commit hint does not name %q", part)
		}
	}
}

// Issue #1486: the base system's first boot ran the Debian APT bootstrap under
// cloud-init. Its download failed with an APT marker that Lima relayed as a
// logrus line, and the job only said the program ended with exit status 1.
func TestRunCageExplainsCloudInitAPTFailure(t *testing.T) {
	if os.Getenv("CAGE_TEST_CLOUD_INIT_APT_FAILURE") == "1" {
		for _, line := range []string{
			"Detected dependency provisioning scripts, running before default dependency installation",
			"Updating Debian APT 3.0.3 to a version with the delayed-item memory fix...",
			"Err:1 http://user:secret@deb.debian.org/debian-security trixie-security/main amd64 apt amd64 3.0.4",
			"  SSL connection failed: unexpected eof while reading [IP: 10.0.2.2 7890]",
			"E: Failed to fetch https://deb.debian.org/debian-security/pool/updates/main/a/apt/apt_3.0.4_amd64.deb  unexpected eof while reading [IP: 10.0.2.2 7890]",
			"E: Unable to fetch some archives, maybe run apt-get update or try with --fix-missing?",
			"APT_FAILED exit=100 command=apt-get install -y --only-upgrade --no-install-recommends apt libapt-pkg7.0",
			"+ CODE=1",
			"+ exit 1",
		} {
			fmt.Fprintln(os.Stderr, `time="2026-12-04T10:00:00+08:00" level=info msg=`+strconv.Quote("[cloud-init] "+line))
		}
		fmt.Fprintln(os.Stderr, "Error: Failed to start base VM. Full log: local diagnostic logs")
		os.Exit(1)
	}
	t.Setenv("CAGE_TEST_CLOUD_INIT_APT_FAILURE", "1")
	s := testServer(t)
	if err := writePrivate(s.profile+string(os.PathSeparator)+"environment.json", map[string]string{"directory": t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	s.exe = exe
	if _, err := s.submitJob("setup", func() error { return s.runCage("-test.run=^TestRunCageExplainsCloudInitAPTFailure$") }); err != nil {
		t.Fatal(err)
	}
	job := awaitJobIdle(t, &s.jobs)
	for _, want := range []string{"APT 下载连接提前中断", "失败命令：apt-get install", "涉及软件包：apt libapt-pkg7.0", "unexpected eof", "重试安装"} {
		if !strings.Contains(job.Error, want) {
			t.Fatalf("missing %q in job error: %+v", want, job)
		}
	}
	for _, bad := range []string{"退出码 1", "secret", "deb.debian.org", "10.0.2.2", "7890", "msg="} {
		if strings.Contains(job.Error, bad) {
			t.Fatalf("job error contains %q: %s", bad, job.Error)
		}
	}
}

func TestRunCageExplainsCommonFailure(t *testing.T) {
	if output := os.Getenv("CAGE_TEST_READABLE_FAILURE"); output != "" {
		fmt.Fprintln(os.Stderr, output)
		os.Exit(7)
	}
	for _, tc := range []struct{ output, want string }{
		{"Error: QEMU 启动失败：cannot set up guest memory 'pc.ram': Cannot allocate memory\nError: Failed to start base VM", "虚拟机内存分配失败。" + guestMemoryFailureHint(runtime.GOOS)},
		{"qemu[stderr]: cannot set up guest memory 'pc.ram'\nDriver stopped due to error: exit status 1", "虚拟机内存分配失败"},
		{"Error: " + cage.WindowsStartupMemoryLow, "释放内存后重试"},
		{"Error: " + (cage.HostMemory{Physical: 2560 << 20, Commit: 19046 << 20, CommitKnown: true}).StartupShortfall().Error(), "内存上限 2 GiB 并保存，但电脑可能会卡顿"},
		{"Error: " + cage.WindowsCommitLow + "（本次瞬时采样：可用物理内存 17.8 GiB，系统提交余量（提交上限减已提交量）2.1 GiB）", cage.WindowsCommitLow + "。" + windowsCommitLowHint},
		{"curl: (28) Operation timed out", "超时"},
		{"E: No space left on device", "空间不足"},
		{"curl: (60) certificate verify failed", "证书验证"},
		{"Error: Base VM not found. Run 'agent-vm setup' first.", "基础模板缺失"},
		{"Error: Base VM setup did not complete. Run 'agent-vm setup' again.", "基础模板尚未安装完成"},
		{"Error: could not query Lima: agent-vm's Lima home /Users/alice/.claude-cage/state/lima is also your own Lima's home: set AGENT_VM_LIMA_HOME to a folder for agent-vm alone", "LIMA_HOME"},
		{"unrecognized failure token=private-error-secret", "退出码 7"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			t.Setenv("CAGE_TEST_READABLE_FAILURE", tc.output)
			s := testServer(t)
			if err := writePrivate(s.profile+string(os.PathSeparator)+"environment.json", map[string]string{"directory": t.TempDir()}); err != nil {
				t.Fatal(err)
			}
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			s.exe = exe
			if _, err := s.submitJob("setup", func() error { return s.runCage("-test.run=^TestRunCageExplainsCommonFailure$") }); err != nil {
				t.Fatal(err)
			}
			job := awaitJobIdle(t, &s.jobs)
			if !strings.Contains(job.Error, tc.want) || strings.Contains(job.Error, "private-error-secret") || !strings.Contains(job.Message, "准备环境") {
				t.Fatalf("missing readable operation failure: %+v", job)
			}
		})
	}
}
