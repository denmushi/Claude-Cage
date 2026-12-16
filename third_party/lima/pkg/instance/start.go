// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package instance

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"text/template"
	"time"

	"github.com/docker/go-units"
	"github.com/lima-vm/go-qcow2reader"
	"github.com/lima-vm/go-qcow2reader/image/vhdx"
	"github.com/sirupsen/logrus"

	"github.com/lima-vm/lima/v2/pkg/autostart"
	"github.com/lima-vm/lima/v2/pkg/cacheutil"
	"github.com/lima-vm/lima/v2/pkg/driver"
	"github.com/lima-vm/lima/v2/pkg/driverutil"
	"github.com/lima-vm/lima/v2/pkg/executil"
	"github.com/lima-vm/lima/v2/pkg/fileutils"
	hostagentevents "github.com/lima-vm/lima/v2/pkg/hostagent/events"
	"github.com/lima-vm/lima/v2/pkg/imgutil/proxyimgutil"
	"github.com/lima-vm/lima/v2/pkg/limatype"
	"github.com/lima-vm/lima/v2/pkg/limatype/filenames"
	"github.com/lima-vm/lima/v2/pkg/limayaml"
	"github.com/lima-vm/lima/v2/pkg/osutil"
	"github.com/lima-vm/lima/v2/pkg/registry"
	"github.com/lima-vm/lima/v2/pkg/store"
	"github.com/lima-vm/lima/v2/pkg/usrlocal"
)

// DefaultWatchHostAgentEventsTimeout is the duration to wait for the instance
// to be running before timing out.
const DefaultWatchHostAgentEventsTimeout = 10 * time.Minute

// Since the initial boot of Windows usually takes longer than DefaultWatchHostAgentEventsTimeout,
// use a windows-specific default timeout duration.
const WinDefaultWatchHostAgentEventsTimeout = 30 * time.Minute

// ErrBootProgressTimeout is specific to idle expiry before the first running
// event. Provisioning can also stall later, after the kernel has booted.
var ErrBootProgressTimeout = errors.New("did not receive an event with the `running` status: no boot progress")

type Prepared struct {
	Driver              driver.Driver
	GuestAgent          string
	NerdctlArchiveCache string
}

// Prepare ensures the disk, the nerdctl archive, etc.
func Prepare(ctx context.Context, inst *limatype.Instance, guestAgent string) (*Prepared, error) {
	var needsGuestAgent bool
	switch *inst.Config.OS {
	case limatype.DARWIN:
		// macOS guests always need the guest agent for running fake-cloud-init
		needsGuestAgent = true
	case limatype.FREEBSD, limatype.WINDOWS:
		// guest agent is not implemented for FreeBSD and Windows yet
		needsGuestAgent = false
	default:
		needsGuestAgent = !*inst.Config.Plain
	}
	if needsGuestAgent && guestAgent == "" {
		var err error
		guestAgent, err = usrlocal.GuestAgentBinary(*inst.Config.OS, *inst.Config.Arch)
		if err != nil {
			return nil, err
		}
	}
	limaDriver, err := driverutil.CreateConfiguredDriver(ctx, inst, 0)
	if err != nil {
		return nil, fmt.Errorf("failed to create driver instance: %w", err)
	}
	if err := limayaml.Validate(inst.Config, true); err != nil {
		return nil, fmt.Errorf("failed to validate the instance YAML after filling defaults: %w", err)
	}

	if err := limaDriver.Validate(ctx); err != nil {
		return nil, err
	}

	if err := limaDriver.Create(ctx); err != nil {
		return nil, err
	}

	// Migrate legacy disk layout (diffdisk → disk, ISO basedisk → iso)
	if err := driverutil.MigrateDiskLayout(inst.Dir); err != nil {
		return nil, err
	}

	supportedImageFormats := limaDriver.Info(ctx).Features.SupportedImageFormats

	created := limayaml.IsExistingInstanceDir(inst.Dir)

	imagePath := filepath.Join(inst.Dir, filenames.Image)
	disk := filepath.Join(inst.Dir, filenames.Disk)
	kernel := filepath.Join(inst.Dir, filenames.Kernel)
	kernelCmdline := filepath.Join(inst.Dir, filenames.KernelCmdline)
	initrd := filepath.Join(inst.Dir, filenames.Initrd)
	if !osutil.FileExists(imagePath) && !osutil.FileExists(disk) {
		var ensuredImage bool
		var targetVariant, targetArchVariant string
		var targetVariantSet bool
		for _, img := range inst.Config.Images {
			if img.Arch == *inst.Config.Arch {
				targetVariant = img.Variant
				targetArchVariant = img.ArchVariant
				targetVariantSet = true
				break
			}
		}

		if len(inst.Config.Images) == 0 {
			return nil, errors.New("no images are configured (did you set --image-variant or --arch-variant to a value not present in the template?)")
		}
		errs := make([]error, len(inst.Config.Images))
		for i, f := range inst.Config.Images {
			if targetVariantSet && f.Variant != targetVariant {
				errs[i] = fmt.Errorf("%w: variant mismatch (expected %q, got %q)", fileutils.ErrSkipped, targetVariant, f.Variant)
				continue
			}
			if targetVariantSet && f.ArchVariant != targetArchVariant {
				errs[i] = fmt.Errorf("%w: archVariant mismatch (expected %q, got %q)", fileutils.ErrSkipped, targetArchVariant, f.ArchVariant)
				continue
			}
			if _, err := fileutils.DownloadFile(ctx, imagePath, f.File, true, "the image", *inst.Config.Arch, supportedImageFormats); err != nil {
				errs[i] = err
				continue
			}
			if f.Kernel != nil {
				// ensure decompress kernel because vz expects it to be decompressed
				if _, err := fileutils.DownloadFile(ctx, kernel, f.Kernel.File, true, "the kernel", *inst.Config.Arch, nil); err != nil {
					errs[i] = err
					continue
				}
				if f.Kernel.Cmdline != "" {
					if err := os.WriteFile(kernelCmdline, []byte(f.Kernel.Cmdline), 0o644); err != nil {
						errs[i] = err
						continue
					}
				}
			}
			if f.Initrd != nil {
				// vz does not need initrd to be decompressed
				if _, err := fileutils.DownloadFile(ctx, initrd, *f.Initrd, false, "the initrd", *inst.Config.Arch, nil); err != nil {
					errs[i] = err
					continue
				}
			}
			ensuredImage = true
			break
		}
		if !ensuredImage {
			return nil, fileutils.Errors(errs)
		}
	}

	if *inst.Config.OS == limatype.WINDOWS {
		var winOpts limatype.WindowsOpts
		if err := limayaml.Convert(inst.Config.OsOpts[limatype.WINDOWS], &winOpts, "osOpts.Windows"); err != nil {
			return nil, err
		}

		if len(winOpts.VirtioWin) > 0 {
			ensuredImage := false
			errs := make([]error, len(winOpts.VirtioWin))
			virtioWin := filepath.Join(inst.Dir, filenames.VirtioWin)
			for i, f := range winOpts.VirtioWin {
				if _, err := fileutils.DownloadFile(ctx, virtioWin, f, true, "virtio-win", *inst.Config.Arch, nil); err != nil {
					errs[i] = err
					continue
				}
				ensuredImage = true
				break
			}
			if !ensuredImage {
				return nil, fileutils.Errors(errs)
			}
		}
	}

	if os.Getenv("CAGE_SETUP_PROGRESS") == "1" {
		fmt.Fprintln(os.Stderr, "CAGE_IMAGE_READY")
	}
	if err := limaDriver.CreateDisk(ctx); err != nil {
		return nil, err
	}

	// Ensure disk size matches the configured value
	if err := prepareDisk(ctx, inst); err != nil {
		return nil, err
	}

	nerdctlArchiveCache, err := cacheutil.EnsureNerdctlArchiveCache(ctx, inst.Config, created)
	if err != nil {
		return nil, err
	}

	return &Prepared{
		Driver:              limaDriver,
		GuestAgent:          guestAgent,
		NerdctlArchiveCache: nerdctlArchiveCache,
	}, nil
}

// StartWithPaths starts the hostagent in the background, which in turn will start the instance.
// StartWithPaths will listen to hostagent events and log them to STDOUT until either the instance
// is running, or has failed to start.
//
// The launchHostAgentForeground argument makes the hostagent run in the foreground.
// The function will continue to listen and log hostagent events until the instance is
// shut down again.
//
// The showProgress argument tells the hostagent to show provision script progress by tailing cloud-init logs.
//
// The limactl argument allows the caller to specify the full path of the limactl executable.
// The guestAgent argument allows the caller to specify the full path of the guest agent executable.
// Inside limactl this function is only called by Start, which passes empty strings for both
// limactl and guestAgent, in which case the location of the current executable is used for
// limactl and the guest agent is located from the corresponding <prefix>/share/lima directory.
//
// StartWithPaths calls Prepare by itself, so you do not need to call Prepare manually before calling Start.
func StartWithPaths(ctx context.Context, inst *limatype.Instance, launchHostAgentForeground, showProgress bool, limactl, guestAgent string) error {
	haPIDPath := filepath.Join(inst.Dir, filenames.HostAgentPID)
	// ReadPIDFile removes the PID file when it was left behind by a process that is not
	// running anymore, or by a previous boot of the host.
	if err := store.CheckHostAgentLaunch(inst.Dir); err != nil {
		return err
	}
	if haPID, err := store.ReadPIDFile(haPIDPath); err != nil {
		return err
	} else if haPID != 0 {
		return fmt.Errorf("%w: instance %#q already has hostagent PID %d", store.ErrHostAgentStarting, inst.Name, haPID)
	}
	logrus.Infof("Starting the instance %#q with %s VM driver %#q", inst.Name, registry.CheckInternalOrExternal(inst.VMType), inst.VMType)

	haSockPath := filepath.Join(inst.Dir, filenames.HostAgentSock)

	prepared, err := Prepare(ctx, inst, guestAgent)
	if err != nil {
		return err
	}

	if limactl == "" {
		limactl, err = os.Executable()
		if err != nil {
			return err
		}
	}
	haStdoutPath := filepath.Join(inst.Dir, filenames.HostAgentStdoutLog)
	haStderrPath := filepath.Join(inst.Dir, filenames.HostAgentStderrLog)

	begin := time.Now() // used for logrus propagation
	var exited <-chan error
	var childPID int
	if isRegisteredToAutoStart, err := autostart.IsRegistered(ctx, inst); err != nil && !errors.Is(err, autostart.ErrNotSupported) {
		return fmt.Errorf("failed to check autostart registration: %w", err)
	} else if !isRegisteredToAutoStart || launchHostAgentForeground {
		if err := os.RemoveAll(haStdoutPath); err != nil {
			return err
		}
		if err := os.RemoveAll(haStderrPath); err != nil {
			return err
		}
		haStdoutW, err := os.Create(haStdoutPath)
		if err != nil {
			return err
		}
		// no defer haStdoutW.Close()
		haStderrW, err := os.Create(haStderrPath)
		if err != nil {
			return err
		}
		// no defer haStderrW.Close()

		var args []string
		if logrus.GetLevel() >= logrus.DebugLevel {
			args = append(args, "--debug")
		}
		args = append(args,
			"hostagent",
			"--pidfile", haPIDPath,
			"--socket", haSockPath)
		if prepared.Driver.Info(ctx).Features.CanRunGUI {
			args = append(args, "--run-gui")
		}
		if prepared.GuestAgent != "" {
			args = append(args, "--guestagent", prepared.GuestAgent)
		}
		if prepared.NerdctlArchiveCache != "" {
			args = append(args, "--nerdctl-archive", prepared.NerdctlArchiveCache)
		}
		if showProgress {
			args = append(args, "--progress")
		}
		args = append(args, inst.Name)
		// Not exec.CommandContext: the hostagent outlives this call, and os/exec
		// would kill it whenever ctx ends, even after Start returned.
		haCmd := exec.Command(limactl, args...)
		// The hostagent outlives the caller: run it in the instance
		// directory, not in whatever directory the caller was started from,
		// which it would otherwise keep in use (busy, undeletable on Windows).
		haCmd.Dir = inst.Dir

		haCmd.SysProcAttr = executil.BackgroundSysProcAttr

		haCmd.Stdout = haStdoutW
		haCmd.Stderr = haStderrW

		if launchHostAgentForeground {
			if isRegisteredToAutoStart {
				logrus.Warn("The instance is registered to start at login, but the --foreground option was given, so starting the instance directly")
			}
			haCmd.SysProcAttr = executil.ForegroundSysProcAttr
			if err := execHostAgentForeground(limactl, haCmd); err != nil {
				return err
			}
		} else {
			// Publish the child as soon as Start returns, so an interrupted
			// caller can be retried before the child has written ha.pid.
			if err := haCmd.Start(); err != nil {
				return err
			}
			childPID = haCmd.Process.Pid
			wait := make(chan error, 1)
			exited = wait
			go func() {
				err := haCmd.Wait()
				if err == nil {
					err = errors.New("exited before the instance was ready")
				}
				wait <- fmt.Errorf("hostagent process exited (see %#q): %w", haStderrPath, err)
			}()
			if err := store.RecordHostAgentLaunch(inst.Dir, childPID); err != nil {
				// It may already be starting the VM. Keep following the same
				// child until it registers, exits or the caller cancels.
				logrus.WithError(err).Warn("Could not record the launching hostagent PID")
			}
		}
	} else if err = autostart.RequestStart(ctx, inst); err != nil {
		return fmt.Errorf("failed to request start via autostart manager: %w", err)
	}

	if err := waitHostAgentStart(ctx, haPIDPath, haStderrPath, childPID, exited); err != nil {
		return err
	}
	if childPID != 0 {
		store.RetireHostAgentLaunch(inst.Dir, childPID)
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	watchErrCh := make(chan error, 1)
	go func() {
		watchErrCh <- watchHostAgentEvents(ctx, inst, haStdoutPath, haStderrPath, begin, showProgress)
	}()

	select {
	case err := <-watchErrCh:
		return err
	case err := <-exited:
		cancel()
		<-watchErrCh
		return err
	}
}

func Start(ctx context.Context, inst *limatype.Instance, launchHostAgentForeground, showProgress bool) error {
	return StartWithPaths(ctx, inst, launchHostAgentForeground, showProgress, "", "")
}

func waitHostAgentStart(ctx context.Context, haPIDPath, haStderrPath string, childPID int, exited <-chan error) error {
	const grace = time.Minute
	timeout := time.NewTimer(grace)
	defer timeout.Stop()
	poll := time.NewTicker(100 * time.Millisecond)
	defer poll.Stop()
	for {
		pid, err := store.ReadPIDFile(haPIDPath)
		if err != nil {
			return fmt.Errorf("%w: cannot inspect PID file: %w", store.ErrHostAgentStarting, err)
		}
		if pid != 0 {
			if childPID != 0 && pid != childPID {
				return fmt.Errorf("%w: PID file %#q belongs to hostagent %d, expected %d", store.ErrHostAgentStarting, haPIDPath, pid, childPID)
			}
			return nil
		}
		select {
		case err := <-exited:
			return err
		case <-ctx.Done():
			return ctx.Err()
		case <-timeout.C:
			return fmt.Errorf("%w: no PID file %#q after %s (see %#q)", store.ErrHostAgentStarting, haPIDPath, grace, haStderrPath)
		case <-poll.C:
		}
	}
}

func watchHostAgentEvents(ctx context.Context, inst *limatype.Instance, haStdoutPath, haStderrPath string, begin time.Time, showProgress bool) error {
	ctx, cancel := context.WithTimeout(ctx, watchHostAgentTimeout(ctx))
	defer cancel()
	// With an idle timeout, boot progress (including each cloud-init output
	// line in progress mode) postpones the deadline: a boot that keeps making
	// progress is not cut off, a stalled one still fails. Periodic events, such
	// as port forwarding, repeat the last status and are not progress.
	ctx, touch, idleExpired := withIdleDeadline(ctx, watchHostAgentIdleTimeout(ctx))
	defer touch(false)
	var lastProgress string
	var lastCloudInit *hostagentevents.CloudInitProgress

	var (
		printedSSHLocalPort  bool
		receivedRunningEvent bool
		cloudInitCompleted   bool
		err                  error
	)

	onEvent := func(ev hostagentevents.Event) bool {
		if progress := bootProgress(ev.Status); progress != lastProgress {
			lastProgress = progress
			touch(true)
		}
		if !printedSSHLocalPort && ev.Status.SSHLocalPort != 0 {
			logrus.Infof("SSH Local Port: %d", ev.Status.SSHLocalPort)
			printedSSHLocalPort = true

			// Update the instance's SSH port
			inst.SSHLocalPort = ev.Status.SSHLocalPort
		}

		// Every event repeats the last cloud-init progress (see bootProgress),
		// so print it only when it changes, and "done" only once.
		if showProgress && ev.Status.CloudInitProgress != nil && (lastCloudInit == nil || *ev.Status.CloudInitProgress != *lastCloudInit) {
			progress := ev.Status.CloudInitProgress
			lastCloudInit = progress
			if progress.Active && progress.LogLine == "" {
				logrus.Infof("Cloud-init provisioning started...")
			}

			if progress.LogLine != "" {
				logrus.Infof("[cloud-init] %s", progress.LogLine)
			}

			if progress.Completed && !cloudInitCompleted {
				cloudInitCompleted = true
				logrus.Infof("Cloud-init progress monitoring done.")
			}
		}
		if len(ev.Status.Errors) > 0 {
			logrus.Errorf("%+v", ev.Status.Errors)
		}
		if ev.Status.Exiting {
			err = fmt.Errorf("exiting, status=%+v (hint: see %#q)", ev.Status, haStderrPath)
			return true
		} else if ev.Status.Running {
			receivedRunningEvent = true
			if ev.Status.Degraded {
				logrus.Warnf("DEGRADED. The VM seems running, but file sharing and port forwarding may not work. (hint: see %#q)", haStderrPath)
				err = fmt.Errorf("degraded, status=%+v", ev.Status)
				return true
			}

			if xerr := runAnsibleProvision(ctx, inst); xerr != nil {
				err = xerr
				return true
			}

			if showProgress && !cloudInitCompleted {
				return false
			}

			if !isLaunchingShell(ctx) {
				if *inst.Config.Plain {
					logrus.Infof("READY. Run `ssh -F %#q %s` to open the shell.", inst.SSHConfigFile, inst.Hostname)
				} else {
					logrus.Infof("READY. Run `%s` to open the shell.", LimactlShellCmd(inst.Name))
				}
			}
			_ = ShowMessage(inst)
			err = nil
			return true
		}
		return false
	}

	if xerr := hostagentevents.Watch(ctx, haStdoutPath, haStderrPath, begin, true, onEvent); xerr != nil {
		return xerr
	}

	if err != nil {
		return err
	}

	if !receivedRunningEvent {
		if idleExpired() {
			return fmt.Errorf("%w for %v", ErrBootProgressTimeout, watchHostAgentIdleTimeout(ctx))
		}
		return errors.New("did not receive an event with the `running` status")
	}
	// Watch also returns when a deadline ends the wait for cloud-init. The VM
	// runs, but its provisioning is not known to be complete.
	if showProgress && !cloudInitCompleted {
		if idleExpired() {
			return fmt.Errorf("cloud-init did not report completion: no boot progress for %v (hint: see %#q)", watchHostAgentIdleTimeout(ctx), haStderrPath)
		}
		return fmt.Errorf("cloud-init did not report completion (hint: see %#q)", haStderrPath)
	}

	return nil
}

// bootProgress identifies the boot state an event reports. Each status event
// carries the latest cloud-init line and state, so an event that differs only
// in port forwarding or vsock repeats the previous progress.
func bootProgress(status hostagentevents.Status) string {
	return fmt.Sprintf("%v|%v|%v|%q|%d|%+v", status.Running, status.Degraded, status.Exiting, status.Errors, status.SSHLocalPort, status.CloudInitProgress)
}

// withIdleDeadline cancels ctx after idle passes without touch(true).
// touch(false) stops the timer. An idle of zero disables the deadline.
func withIdleDeadline(ctx context.Context, idle time.Duration) (context.Context, func(bool), func() bool) {
	if idle <= 0 {
		return ctx, func(bool) {}, func() bool { return false }
	}
	ctx, cancel := context.WithCancelCause(ctx)
	errIdle := errors.New("no hostagent progress")
	timer := time.AfterFunc(idle, func() { cancel(errIdle) })
	touch := func(alive bool) {
		if alive {
			timer.Reset(idle)
			return
		}
		timer.Stop()
		cancel(nil)
	}
	return ctx, touch, func() bool { return errors.Is(context.Cause(ctx), errIdle) }
}

// A defined type, not an alias of struct{}: watchHostAgentEventsTimeoutKey
// and launchingShellKey are aliases of struct{}, and an alias here would make
// the idle timeout replace the overall one stored under the same key.
type watchHostAgentIdleTimeoutKey struct{}

// WithWatchHostAgentIdleTimeout makes watchHostAgentEvents fail only after
// idle passes without any hostagent event, within the overall timeout set by
// WithWatchHostAgentTimeout.
func WithWatchHostAgentIdleTimeout(ctx context.Context, idle time.Duration) context.Context {
	return context.WithValue(ctx, watchHostAgentIdleTimeoutKey{}, idle)
}

func watchHostAgentIdleTimeout(ctx context.Context) time.Duration {
	idle, _ := ctx.Value(watchHostAgentIdleTimeoutKey{}).(time.Duration)
	return idle
}

type watchHostAgentEventsTimeoutKey = struct{}

// WithWatchHostAgentTimeout sets the value of the timeout to use for
// watchHostAgentEvents in the given Context.
func WithWatchHostAgentTimeout(ctx context.Context, timeout time.Duration) context.Context {
	return context.WithValue(ctx, watchHostAgentEventsTimeoutKey{}, timeout)
}

type launchingShellKey = struct{}

// WithLaunchingShell marks the context as launching a shell after start,
// suppressing the "READY. Run ... to open the shell" message.
func WithLaunchingShell(ctx context.Context) context.Context {
	return context.WithValue(ctx, launchingShellKey{}, true)
}

// IsLaunchingShell returns whether the launching shell flag is set in the context.
func isLaunchingShell(ctx context.Context) bool {
	v, _ := ctx.Value(launchingShellKey{}).(bool)
	return v
}

// watchHostAgentTimeout returns the value of the timeout to use for
// watchHostAgentEvents contained in the given Context, or its default value.
func watchHostAgentTimeout(ctx context.Context) time.Duration {
	if timeout, ok := ctx.Value(watchHostAgentEventsTimeoutKey{}).(time.Duration); ok {
		return timeout
	}
	return DefaultWatchHostAgentEventsTimeout
}

func LimactlShellCmd(instName string) string {
	shellCmd := fmt.Sprintf("limactl shell %s", instName)
	if instName == "default" {
		shellCmd = "lima"
	}
	return shellCmd
}

func ShowMessage(inst *limatype.Instance) error {
	if inst.Message == "" {
		return nil
	}
	t, err := template.New("message").Parse(inst.Message)
	if err != nil {
		return err
	}
	data, err := store.AddGlobalFields(inst)
	if err != nil {
		return err
	}
	var b bytes.Buffer
	if err := t.Execute(&b, data); err != nil {
		return err
	}
	scanner := bufio.NewScanner(&b)
	logrus.Infof("Message from the instance %#q:", inst.Name)
	for scanner.Scan() {
		// Avoid prepending logrus "INFO" header, for ease of copy pasting
		fmt.Fprintln(logrus.StandardLogger().Out, scanner.Text())
	}
	return scanner.Err()
}

// prepareDisk resizes the VM disk if its size differs from the configured size.
// Returns nil if the disk does not yet exist (instance not yet initialized).
func prepareDisk(ctx context.Context, inst *limatype.Instance) error {
	disk := filepath.Join(inst.Dir, filenames.Disk)

	_, err := os.Stat(disk)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}

	f, err := os.Open(disk)
	if err != nil {
		return err
	}
	defer f.Close()

	img, err := qcow2reader.Open(f)
	if err != nil {
		return err
	}

	diskSize := img.Size()

	if img.Type() == vhdx.Type {
		logrus.Warn("Skip resizing the instance because go-qcow2reader cannot read vhdx type image")
		return nil
	}

	if inst.Disk == diskSize {
		return nil
	}

	logrus.Infof("Resize instance %s's disk from %s to %s", inst.Name, units.BytesSize(float64(diskSize)), units.BytesSize(float64(inst.Disk)))

	if inst.Disk < diskSize {
		inst.Disk = diskSize
		return errors.New("disk shrinking is not supported")
	}

	diskUtil := proxyimgutil.NewDiskUtil(ctx)

	return diskUtil.ResizeDisk(ctx, disk, inst.Disk)
}
