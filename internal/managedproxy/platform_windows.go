package managedproxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
	"github.com/Lee-xeo/Claude-Cage/internal/host"
	"golang.org/x/sys/windows"
)

type windowsCoreRecord struct {
	PID        uint32 `json:"pid"`
	Executable string `json:"executable"`
	Created    int64  `json:"created"`
}

func windowsCoreRecordPath(profile string) string {
	return filepath.Join(Dir(profile), "managed-process.json")
}

func coreEnvironment(dir string) []string {
	env := []string{"HOME=" + dir, "USERPROFILE=" + dir}
	for _, key := range []string{"SystemRoot", "WINDIR", "TEMP", "TMP"} {
		if value := os.Getenv(key); value != "" {
			env = append(env, key+"="+value)
		}
	}
	return env
}

func identifyCore(handle windows.Handle) (string, int64, error) {
	name := make([]uint16, 32768)
	size := uint32(len(name))
	if err := windows.QueryFullProcessImageName(handle, 0, &name[0], &size); err != nil {
		return "", 0, err
	}
	var created, exited, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(handle, &created, &exited, &kernel, &user); err != nil {
		return "", 0, err
	}
	return windows.UTF16ToString(name[:size]), created.Nanoseconds(), nil
}

// Stop opens one process handle and validates both its image and creation time
// before termination. A reused PID cannot terminate an unrelated application.
func stopWindowsCore(profile string) error {
	path := windowsCoreRecordPath(profile)
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		return nil
	}
	if err := host.CheckPrivateFile(path); err != nil {
		return err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var record windowsCoreRecord
	if len(b) > 4096 || json.Unmarshal(b, &record) != nil || record.PID == 0 || record.Created == 0 {
		return errors.New("Cage 代理进程记录无效")
	}
	core, err := CorePath()
	if err != nil {
		return err
	}
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.PROCESS_TERMINATE|windows.SYNCHRONIZE, false, record.PID)
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
		return removeStaleCore(profile, path)
	}
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) && !recordedCoreRunning(record) {
		// The core runs as the current user, so a PID that cannot be
		// terminated now belongs to another account's process.
		return removeStaleCore(profile, path)
	}
	if err != nil {
		return err
	}
	defer windows.CloseHandle(handle)
	// An exited process stays openable while another handle keeps it, and its
	// image name can no longer be queried (ERROR_GEN_FAILURE). Its PID cannot be
	// reused meanwhile, so an exited object here never names a running process.
	if exited, err := windows.WaitForSingleObject(handle, 0); err == nil && exited == windows.WAIT_OBJECT_0 {
		return removeStaleCore(profile, path)
	}
	image, created, err := identifyCore(handle)
	if err != nil {
		return err
	}
	if !sameCore(record, image, created) {
		// The recorded core exited and its PID was reused, typically after a
		// reboot. Forget the stale record and leave the other process alone.
		return removeStaleCore(profile, path)
	}
	if !strings.EqualFold(filepath.Clean(core), filepath.Clean(record.Executable)) {
		return errCoreFromOtherInstall
	}
	var code uint32
	if err := windows.GetExitCodeProcess(handle, &code); err != nil {
		return err
	}
	if code == 259 {
		if err := windows.TerminateProcess(handle, 0); err != nil {
			return err
		}
		state, err := windows.WaitForSingleObject(handle, 5000)
		if err != nil {
			return err
		}
		if state != windows.WAIT_OBJECT_0 {
			return errors.New("Cage 代理进程未能及时停止")
		}
	}
	return removeStaleCore(profile, path)
}

func sameCore(record windowsCoreRecord, image string, created int64) bool {
	return strings.EqualFold(filepath.Clean(image), filepath.Clean(record.Executable)) && created == record.Created
}

func recordedCoreRunning(record windowsCoreRecord) bool {
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, record.PID)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(handle)
	image, created, err := identifyCore(handle)
	return err == nil && sameCore(record, image, created)
}

func removeStaleCore(profile, path string) error {
	if err := removeWindowsCoreSocket(profile); err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return &coreError{stage: "record.remove", err: err}
	}
	return nil
}

func removeWindowsCoreSocket(profile string) error {
	// Earlier versions kept the socket in Temp, where removing it can fail
	// (ERROR_CANT_ACCESS_FILE). It is no longer used: clean it up when
	// possible, and never let it block stopping or starting the core.
	legacy := legacyWindowsSocket(profile)
	_ = os.Remove(legacy)
	_ = os.Remove(filepath.Dir(legacy)) // only when empty
	if err := os.Remove(Socket(profile)); err != nil && !os.IsNotExist(err) {
		return &coreError{stage: "socket.remove", err: err}
	}
	return nil
}

func stopWindowsCoreAfterFailure(profile string, cause error) error {
	if err := stopWindowsCore(profile); err != nil {
		return errors.Join(cause, &coreError{stage: "startup.cleanup", err: err})
	}
	return cause
}

func startWindowsCore(ctx context.Context, profile string, s Store) error {
	name, err := EgressInterface(ctx, profile)
	if err != nil {
		return err
	}
	path := filepath.Join(Dir(profile), "config.yaml")
	if BindingMatches(path, name) && Running(ctx, profile, s) {
		return nil
	}
	if err := Validate(ctx, profile, s); err != nil {
		return err
	}
	if err := stopWindowsCore(profile); err != nil {
		return err
	}
	l, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", s.Port))
	if err != nil {
		return errors.New("Cage 代理端口已被占用，请更换独立端口")
	}
	l.Close()
	core, err := CorePath()
	if err != nil {
		return err
	}
	if _, err := WindowsSocket(profile); err != nil {
		return err
	}
	b, err := s.Runtime(profile)
	if err != nil {
		return err
	}
	b, err = BindInterface(b, name)
	if err != nil {
		return err
	}
	if err := Write(path, b); err != nil {
		return err
	}
	if err := removeWindowsCoreSocket(profile); err != nil {
		return err
	}
	log := CoreLogStream(diagnostics.New(profile), profile, "warn")

	cmd := exec.Command(core, "-d", Dir(profile), "-f", path)
	cmd.Env, cmd.Stdout, cmd.Stderr = coreEnvironment(Dir(profile)), log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW}
	if err := cmd.Start(); err != nil {
		_ = log.Close()
		return err
	}
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(cmd.Process.Pid))
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return err
	}
	image, created, err := identifyCore(handle)
	windows.CloseHandle(handle)
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return err
	}
	record, _ := json.Marshal(windowsCoreRecord{PID: uint32(cmd.Process.Pid), Executable: image, Created: created})
	if err := Write(windowsCoreRecordPath(profile), record); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return err
	}
	exited := make(chan struct{})
	go func() {
		err := cmd.Wait()
		_ = log.Close()
		if err != nil {
			_ = diagnostics.New(profile).Record("error", "proxy", "core exited: "+err.Error())
		}
		close(exited)
	}()
	if err := waitForCoreReady(ctx, exited, coreReadyTimeout, func() error {
		return checkRunning(ctx, profile, s)
	}); err != nil {
		return stopWindowsCoreAfterFailure(profile, err)
	}
	if err := host.ProtectFile(Socket(profile)); err != nil {
		return stopWindowsCoreAfterFailure(profile, &coreError{stage: "socket.protect", err: err})
	}
	return nil
}
