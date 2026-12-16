// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package hostagent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lima-vm/sshocker/pkg/ssh"
	"github.com/sethvargo/go-password/password"
	"github.com/sirupsen/logrus"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/lima-vm/lima/v2/pkg/autostart"
	"github.com/lima-vm/lima/v2/pkg/cidata"
	"github.com/lima-vm/lima/v2/pkg/driver"
	"github.com/lima-vm/lima/v2/pkg/driver/external/server"
	"github.com/lima-vm/lima/v2/pkg/driverutil"
	"github.com/lima-vm/lima/v2/pkg/freeport"
	guestagentapi "github.com/lima-vm/lima/v2/pkg/guestagent/api"
	guestagentclient "github.com/lima-vm/lima/v2/pkg/guestagent/api/client"
	hostagentapi "github.com/lima-vm/lima/v2/pkg/hostagent/api"
	"github.com/lima-vm/lima/v2/pkg/hostagent/dns"
	"github.com/lima-vm/lima/v2/pkg/hostagent/events"
	"github.com/lima-vm/lima/v2/pkg/limatype"
	"github.com/lima-vm/lima/v2/pkg/limatype/filenames"
	"github.com/lima-vm/lima/v2/pkg/limayaml"
	"github.com/lima-vm/lima/v2/pkg/networks"
	"github.com/lima-vm/lima/v2/pkg/networks/usernet"
	"github.com/lima-vm/lima/v2/pkg/osutil"
	"github.com/lima-vm/lima/v2/pkg/portfwd"
	"github.com/lima-vm/lima/v2/pkg/sshutil"
	"github.com/lima-vm/lima/v2/pkg/store"
	"github.com/lima-vm/lima/v2/pkg/strutil"
	"github.com/lima-vm/lima/v2/pkg/version/versionutil"
)

type HostAgent struct {
	instConfig        *limatype.LimaYAML
	sshLocalPort      int
	udpDNSLocalPort   int
	tcpDNSLocalPort   int
	instDir           string
	instName          string
	instSSHAddress    string
	sshExe            sshutil.SSHExe
	sshConfig         *ssh.SSHConfig
	portForwarder     *portForwarder // legacy SSH port forwarder
	grpcPortForwarder *portfwd.Forwarder
	// grpcTunnelDialer dials through the current guest agent client.
	grpcTunnelDialer func(ctx context.Context, network, addr string) (net.Conn, error)

	onClose   []func() error // LIFO
	onCloseMu sync.Mutex

	driver   driver.Driver
	signalCh chan os.Signal

	eventEnc   *json.Encoder
	eventEncMu sync.Mutex

	vSockPort  int
	virtioPort string
	iid        string // instance ID, changes on every boot

	clientMu sync.RWMutex
	client   *guestagentclient.GuestAgentClient

	// gaSockForwardMu serializes (re-)establishment of the SSH forward for
	// the guest-agent unix socket. The reconnect loop in watchGuestAgentEvents
	// and the inotify goroutine both touch the same local socket path; without
	// this lock they can race on os.RemoveAll/bind and leave ga.sock missing.
	gaSockForwardMu sync.Mutex

	// reverse-sshfs mounts, set before the guest agent routines start.
	mounts []*mount

	guestAgentAliveCh     chan struct{} // closed on establishing the connection
	guestAgentAliveChOnce sync.Once

	showProgress bool // whether to show cloud-init progress

	statusMu      sync.RWMutex
	currentStatus events.Status
}

type options struct {
	guestAgentBinary string
	nerdctlArchive   string // local path, not URL
	showProgress     bool
}

type Opt func(*options) error

func WithGuestAgentBinary(s string) Opt {
	return func(o *options) error {
		o.guestAgentBinary = s
		return nil
	}
}

func WithNerdctlArchive(s string) Opt {
	return func(o *options) error {
		o.nerdctlArchive = s
		return nil
	}
}

func WithCloudInitProgress(enabled bool) Opt {
	return func(o *options) error {
		o.showProgress = enabled
		return nil
	}
}

// New creates the HostAgent.
//
// stdout is for emitting JSON lines of Events.
func New(ctx context.Context, instName string, stdout io.Writer, signalCh chan os.Signal, opts ...Opt) (*HostAgent, error) {
	var o options
	for _, f := range opts {
		if err := f(&o); err != nil {
			return nil, err
		}
	}
	inst, err := store.Inspect(ctx, instName)
	if err != nil {
		return nil, err
	}

	var limaVersion string
	limaVersionFile := filepath.Join(inst.Dir, filenames.LimaVersion)
	if b, err := os.ReadFile(limaVersionFile); err == nil {
		limaVersion = strings.TrimSpace(string(b))
	} else if !errors.Is(err, os.ErrNotExist) {
		logrus.WithError(err).Warnf("Failed to read %#q", limaVersionFile)
	}

	// inst.Config is loaded with FillDefault() already, so no need to care about nil pointers.
	sshLocalPort, err := determineSSHLocalPort(*inst.Config.SSH.LocalPort, instName, limaVersion)
	if err != nil {
		return nil, err
	}

	var udpDNSLocalPort, tcpDNSLocalPort int
	if limayaml.HostResolverEnabled(inst.Config) {
		udpDNSLocalPort, err = freeport.UDP()
		if err != nil {
			return nil, err
		}
		tcpDNSLocalPort, err = freeport.TCP()
		if err != nil {
			return nil, err
		}
	}

	limaDriver, err := driverutil.CreateConfiguredDriver(ctx, inst, sshLocalPort)
	if err != nil {
		return nil, fmt.Errorf("failed to create driver instance: %w", err)
	}
	if err := limayaml.Validate(inst.Config, true); err != nil {
		return nil, fmt.Errorf("failed to validate the instance YAML after filling defaults: %w", err)
	}
	sshLocalPort = inst.SSHLocalPort

	info := limaDriver.Info(ctx)
	vSockPort := info.VsockPort
	virtioPort := info.VirtioPort
	noCloudInit := info.Features.NoCloudInit
	rosettaEnabled := info.Features.RosettaEnabled
	rosettaBinFmt := info.Features.RosettaBinFmt

	// Disable Rosetta in Plain mode
	if *inst.Config.Plain {
		rosettaEnabled = false
		rosettaBinFmt = false
	}

	var iid string
	switch *inst.Config.OS {
	case limatype.WINDOWS:
		iid, err = cidata.GenerateWindowsISO(ctx, inst.Dir, instName, inst.Config, udpDNSLocalPort, tcpDNSLocalPort, vSockPort, virtioPort, noCloudInit, rosettaEnabled, rosettaBinFmt)
		if err != nil {
			return nil, err
		}
	default:
		if err := cidata.GenerateCloudConfig(ctx, inst.Dir, instName, inst.Config); err != nil {
			return nil, err
		}
		iid, err = cidata.GenerateISO9660(ctx, limaDriver, inst.Dir, instName, inst.Config, udpDNSLocalPort, tcpDNSLocalPort, o.guestAgentBinary, o.nerdctlArchive, vSockPort, virtioPort, noCloudInit, rosettaEnabled, rosettaBinFmt)
		if err != nil {
			return nil, err
		}
	}

	sshExe, err := sshutil.NewSSHExe()
	if err != nil {
		return nil, err
	}
	sshOpts, err := sshutil.SSHOpts(
		ctx,
		sshExe,
		inst.Dir,
		*inst.Config.User.Name,
		*inst.Config.SSH.LoadDotSSHPubKeys,
		*inst.Config.SSH.ForwardAgent,
		*inst.Config.SSH.ForwardX11,
		*inst.Config.SSH.ForwardX11Trusted)
	if err != nil {
		return nil, err
	}
	if err = writeSSHConfigFile("ssh", inst.Name, inst.Dir, inst.SSHAddress, sshLocalPort, sshOpts); err != nil {
		return nil, err
	}
	sshConfig := &ssh.SSHConfig{
		AdditionalArgs: sshutil.SSHArgsFromOpts(sshOpts),
	}

	ignoreTCP := false
	ignoreUDP := false
	for _, rule := range inst.Config.PortForwards {
		if rule.Ignore && rule.GuestPortRange[0] == 1 && rule.GuestPortRange[1] == 65535 {
			switch rule.Proto {
			case limatype.ProtoTCP:
				ignoreTCP = true
				logrus.Info("TCP port forwarding is disabled (except for SSH)")
			case limatype.ProtoUDP:
				ignoreUDP = true
				logrus.Info("UDP port forwarding is disabled")
			case limatype.ProtoAny:
				ignoreTCP = true
				ignoreUDP = true
				logrus.Info("TCP (except for SSH) and UDP port forwarding is disabled")
			}
		} else {
			break
		}
	}
	rules := portForwardRules(inst.Dir, inst.Config.User, inst.Param, sshLocalPort, inst.Config.PortForwards)

	a := &HostAgent{
		instConfig:        inst.Config,
		sshLocalPort:      sshLocalPort,
		udpDNSLocalPort:   udpDNSLocalPort,
		tcpDNSLocalPort:   tcpDNSLocalPort,
		instDir:           inst.Dir,
		instName:          instName,
		instSSHAddress:    inst.SSHAddress,
		sshExe:            sshExe,
		sshConfig:         sshConfig,
		driver:            limaDriver,
		signalCh:          signalCh,
		eventEnc:          json.NewEncoder(stdout),
		vSockPort:         vSockPort,
		virtioPort:        virtioPort,
		iid:               iid,
		guestAgentAliveCh: make(chan struct{}),
		showProgress:      o.showProgress,
	}
	a.grpcTunnelDialer = portfwd.DialContextToCurrentGRPCTunnel(a.getClient)
	a.grpcPortForwarder = portfwd.NewPortForwarder(rules, ignoreTCP, ignoreUDP, func(ev *events.PortForwardEvent) {
		a.emitPortForwardEvent(context.Background(), ev)
	})
	a.portForwarder = newPortForwarder(sshConfig, a.sshAddressPort, rules, ignoreTCP, inst.VMType, func(ev *events.PortForwardEvent) {
		a.emitPortForwardEvent(context.Background(), ev)
	})

	// Set up vsock event callback if the driver supports it
	if vsockEmitter, ok := limaDriver.Driver.(driver.VsockEventEmitter); ok {
		vsockEmitter.SetVsockEventCallback(func(ev *events.VsockEvent) {
			a.emitVsockEvent(context.Background(), ev)
		})
	}

	return a, nil
}

func writeSSHConfigFile(sshPath, instName, instDir, instSSHAddress string, sshLocalPort int, sshOpts []string) error {
	if instDir == "" {
		return fmt.Errorf("directory is unknown for the instance %#q", instName)
	}
	b := bytes.NewBufferString(`# This SSH config file can be passed to 'ssh -F'.
# This file is created by Lima, but not used by Lima itself currently.
# Modifications to this file will be lost on restarting the Lima instance.
`)
	if runtime.GOOS == "windows" {
		// Remove ControlMaster, ControlPath, and ControlPersist options,
		// because Cygwin-based SSH clients do not support multiplexing when executing commands.
		// References:
		//   https://inbox.sourceware.org/cygwin/c98988a5-7e65-4282-b2a1-bb8e350d5fab@acm.org/T/
		//   https://stackoverflow.com/questions/20959792/is-ssh-controlmaster-with-cygwin-on-windows-actually-possible
		// By removing these options:
		//   - Avoids execution failures when the control master is not yet available.
		//   - Prevents error messages such as:
		//     > mux_client_request_session: read from master failed: Connection reset by peer
		//     > ControlSocket ....sock already exists, disabling multiplexing
		// Only remove these options when writing the SSH config file and executing `limactl shell`, since multiplexing seems to work with port forwarding.
		sshOpts = sshutil.SSHOptsRemovingControlPath(sshOpts)
	}
	if err := sshutil.Format(b, sshPath, instName, sshutil.FormatConfig,
		append(sshOpts,
			fmt.Sprintf("Hostname=%s", instSSHAddress),
			fmt.Sprintf("Port=%d", sshLocalPort),
		)); err != nil {
		return err
	}
	fileName := filepath.Join(instDir, filenames.SSHConfig)
	return os.WriteFile(fileName, b.Bytes(), 0o600)
}

func determineSSHLocalPort(confLocalPort int, instName, limaVersion string) (int, error) {
	if confLocalPort > 0 {
		return confLocalPort, nil
	}
	if confLocalPort < 0 {
		return 0, fmt.Errorf("invalid ssh local port %d", confLocalPort)
	}
	if versionutil.LessThan(limaVersion, "2.0.0") && instName == "default" {
		// use hard-coded value for "default" instance, for backward compatibility
		return 60022, nil
	}
	sshLocalPort, err := freeport.TCP()
	if err != nil {
		return 0, fmt.Errorf("failed to find a free port, try setting `ssh.localPort` manually: %w", err)
	}
	return sshLocalPort, nil
}

func (a *HostAgent) emitEvent(_ context.Context, ev events.Event) {
	a.eventEncMu.Lock()
	defer a.eventEncMu.Unlock()

	a.statusMu.Lock()
	a.currentStatus = ev.Status
	a.statusMu.Unlock()

	if ev.Time.IsZero() {
		ev.Time = time.Now()
	}
	if err := a.eventEnc.Encode(ev); err != nil {
		logrus.WithField("event", ev).WithError(err).Error("failed to emit an event")
	}
}

// emitStatusUpdate atomically updates currentStatus and encodes the resulting
// event under eventEncMu so concurrent updates (such as CloudInitProgress and
// Running) cannot overwrite each other.
func (a *HostAgent) emitStatusUpdate(_ context.Context, update func(*events.Status)) {
	a.eventEncMu.Lock()
	defer a.eventEncMu.Unlock()

	a.statusMu.Lock()
	status := a.currentStatus
	update(&status)
	a.currentStatus = status
	a.statusMu.Unlock()

	ev := events.Event{
		Time:   time.Now(),
		Status: status,
	}
	if err := a.eventEnc.Encode(ev); err != nil {
		logrus.WithField("event", ev).WithError(err).Error("failed to emit an event")
	}
}

func (a *HostAgent) emitCloudInitProgressEvent(ctx context.Context, progress *events.CloudInitProgress) {
	// LogLine is read verbatim from the guest's cloud-init output over SSH, so an
	// untrusted guest controls its bytes. limactl start/watch print it to the
	// operator's terminal, so strip control characters here to keep the guest
	// from injecting ANSI/OSC escape sequences.
	progress.LogLine = strutil.RemoveControlChars(progress.LogLine)

	a.emitStatusUpdate(ctx, func(status *events.Status) {
		status.CloudInitProgress = progress
	})
}

func (a *HostAgent) emitPortForwardEvent(ctx context.Context, pfEvent *events.PortForwardEvent) {
	a.emitStatusUpdate(ctx, func(status *events.Status) {
		status.PortForward = pfEvent
	})
}

func (a *HostAgent) emitVsockEvent(ctx context.Context, vsockEvent *events.VsockEvent) {
	a.emitStatusUpdate(ctx, func(status *events.Status) {
		status.Vsock = vsockEvent
	})
}

func generatePassword(length int) (string, error) {
	// avoid any special symbols, to make it easier to copy/paste
	return password.Generate(length, length/4, 0, false, false)
}

func (a *HostAgent) Run(ctx context.Context) (err error) {
	defer func() {
		exitingEv := events.Event{
			Status: events.Status{
				Exiting: true,
			},
		}
		// The start command reads only the events: without the reason it
		// reports nothing but Exiting:true.
		if err != nil {
			exitingEv.Status.Errors = []string{err.Error()}
		}
		a.emitEvent(ctx, exitingEv)
	}()
	adjustNofileRlimit()

	if limayaml.FirstUsernetIndex(a.instConfig) == -1 && limayaml.HostResolverEnabled(a.instConfig) {
		hosts := a.instConfig.HostResolver.Hosts
		if hosts == nil {
			hosts = make(map[string]string)
		}
		hosts["host.lima.internal"] = networks.SlirpGateway
		name := limayaml.GuestHostname(a.instConfig, a.instName)
		hosts[name] = networks.SlirpIPAddress
		// The guest reaches this server on the host's loopback, past any
		// usernet.Outbound policy.
		usernet.AllowHostService("udp", a.udpDNSLocalPort)
		usernet.AllowHostService("tcp", a.tcpDNSLocalPort)
		srvOpts := dns.ServerOptions{
			UDPPort: a.udpDNSLocalPort,
			TCPPort: a.tcpDNSLocalPort,
			Address: "127.0.0.1",
			HandlerOptions: dns.HandlerOptions{
				IPv6:        *a.instConfig.HostResolver.IPv6,
				StaticHosts: hosts,
			},
		}
		dnsServer, err := dns.Start(srvOpts)
		if err != nil {
			return fmt.Errorf("cannot start DNS server: %w", err)
		}
		defer dnsServer.Shutdown()
	}

	errCh, err := a.driver.Start(ctx)
	if err != nil {
		return err
	}

	if err := a.driver.AdditionalSetupForSSH(ctx); err != nil {
		return err
	}
	stopResources := a.startResourceManager(ctx)
	defer stopResources()
	a.cleanUp(func() error { stopResources(); return nil })

	// WSL instance SSH address isn't known until after VM start
	if a.driver.Info(ctx).Features.DynamicSSHAddress {
		sshAddr, err := a.driver.SSHAddress(ctx)
		if err != nil {
			return err
		}
		a.instSSHAddress = sshAddr
	}

	if a.instConfig.Video.Display != nil && *a.instConfig.Video.Display == "vnc" {
		vncdisplay, vncoptions, _ := strings.Cut(*a.instConfig.Video.VNC.Display, ",")
		vnchost, vncnum, err := net.SplitHostPort(vncdisplay)
		if err != nil {
			return err
		}
		n, err := strconv.Atoi(vncnum)
		if err != nil {
			return err
		}
		vncport := strconv.Itoa(5900 + n)
		vncpwdfile := filepath.Join(a.instDir, filenames.VNCPasswordFile)
		vncpasswd, err := generatePassword(8)
		if err != nil {
			return err
		}
		if err := a.driver.ChangeDisplayPassword(ctx, vncpasswd); err != nil {
			return err
		}
		if err := os.WriteFile(vncpwdfile, []byte(vncpasswd), 0o600); err != nil {
			return err
		}
		if strings.Contains(vncoptions, "to=") {
			vncport, err = a.driver.DisplayConnection(ctx)
			if err != nil {
				return err
			}
			p, err := strconv.Atoi(vncport)
			if err != nil {
				return err
			}
			vncnum = strconv.Itoa(p - 5900)
			vncdisplay = net.JoinHostPort(vnchost, vncnum)
		}
		vncfile := filepath.Join(a.instDir, filenames.VNCDisplayFile)
		if err := os.WriteFile(vncfile, []byte(vncdisplay), 0o600); err != nil {
			return err
		}
		vncurl := "vnc://" + net.JoinHostPort(vnchost, vncport)
		logrus.Infof("VNC server running at %s <%s>", vncdisplay, vncurl)
		logrus.Infof("VNC Display: `%s`", vncfile)
		logrus.Infof("VNC Password: `%s`", vncpwdfile)
	}

	if a.driver.Info(ctx).Features.CanRunGUI {
		go func() {
			err = a.startRoutinesAndWait(ctx, errCh)
			if err != nil {
				logrus.Error(err)
			}
		}()
		return a.driver.RunGUI(ctx)
	}
	return a.startRoutinesAndWait(ctx, errCh)
}

func (a *HostAgent) startRoutinesAndWait(ctx context.Context, errCh <-chan error) error {
	stBase := events.Status{
		SSHLocalPort: a.sshLocalPort,
	}
	stBooting := stBase
	a.emitEvent(ctx, events.Event{Status: stBooting})
	ctxHA, cancelHA := context.WithCancel(ctx)
	go func() {
		haErr := a.startHostAgentRoutines(ctxHA)
		if haErr != nil && ctxHA.Err() != nil {
			// Shutting down ended the routines: the VM is not running.
			logrus.WithError(haErr).Info("The host agent routines ended with the shutdown")
			return
		}
		a.emitStatusUpdate(ctx, func(st *events.Status) {
			st.SSHLocalPort = a.sshLocalPort
			st.PortForward = nil
			st.Vsock = nil
			if haErr != nil {
				st.Degraded = true
				st.Errors = append(st.Errors, haErr.Error())
			}
			st.Running = true
		})
	}()
	// wait for either the driver to stop or a signal to shut down
	select {
	case driverErr := <-errCh:
		logrus.Infof("Driver stopped due to error: %#q", driverErr)
	case sig := <-a.signalCh:
		logrus.Infof("Received %s, shutting down the host agent", osutil.SignalName(sig))
	}
	// close the host agent routines before cancelling the context
	if closeErr := a.close(); closeErr != nil {
		logrus.WithError(closeErr).Warn("an error during shutting down the host agent")
	}
	cancelHA()
	stopErr := a.driver.Stop(ctx)
	// Stop the external driver gRPC server now that the instance is shutting down.
	server.Stop(a.instDir, false)
	return stopErr
}

func (a *HostAgent) Screenshot(ctx context.Context, format string) ([]byte, error) {
	// ConfiguredDriver wraps the concrete driver; unwrap to reach optional interfaces.
	inner := a.driver
	if cd, ok := a.driver.(*driver.ConfiguredDriver); ok {
		inner = cd.Driver
	}
	s, ok := inner.(driver.Screenshotter)
	if !ok {
		return nil, fmt.Errorf("driver %q: %w", a.driver.Info(ctx).Name, driver.ErrDriverNotScreenshotter)
	}
	return s.CaptureScreenshot(format)
}

func (a *HostAgent) Info(_ context.Context) (*hostagentapi.Info, error) {
	info := &hostagentapi.Info{
		AutoStartedIdentifier: autostart.AutoStartedIdentifier(),
		SSHLocalPort:          a.sshLocalPort,
	}
	return info, nil
}

func (a *HostAgent) sshAddressPort() (sshAddress string, sshPort int) {
	sshAddress = a.instSSHAddress
	sshPort = a.sshLocalPort
	return sshAddress, sshPort
}

func (a *HostAgent) startHostAgentRoutines(ctx context.Context) error {
	if *a.instConfig.Plain {
		msg := "Running in plain mode. Mounts, dynamic port forwarding, containerd, etc. will be ignored. Guest agent will not be running."
		for _, port := range a.instConfig.PortForwards {
			if port.Static {
				msg += " Static port forwarding is allowed." //nolint:modernize // stringsbuilder is not needed
				break
			}
		}
		logrus.Info(msg)
	}
	a.cleanUp(func() error {
		// Skip ExitMaster when the control socket does not exist.
		// On Windows, the ControlMaster is used only for SSH port forwarding.
		if !sshutil.IsControlMasterExisting(a.instDir) {
			return nil
		}
		logrus.Debugf("shutting down the SSH master")
		if exitMasterErr := ssh.ExitMaster(a.instSSHAddress, a.sshLocalPort, a.sshConfig); exitMasterErr != nil {
			logrus.WithError(exitMasterErr).Warn("failed to exit SSH master")
		}
		return nil
	})
	var errs []error

	essentialRequirements := a.essentialRequirements()
	if *a.instConfig.OS == limatype.WINDOWS {
		essentialRequirements = a.essentialWinRequirements()
	}

	if err := a.waitForRequirements(ctx, "essential", essentialRequirements); err != nil {
		if ctx.Err() != nil {
			// Shutting down: the guest is powering off, and the clean-ups
			// for mounts and forwards set up from here on would never run.
			return err
		}
		errs = append(errs, err)
	}

	// Windows guest needs a marker file which shows all installation is done.
	// In the next boot, Lima will not mount OS installer ISO file to prevent unexpected re-installation.
	if *a.instConfig.OS == limatype.WINDOWS {
		if _, err := os.Create(filepath.Join(a.instDir, filenames.WinDoneInstallation)); err != nil {
			errs = append(errs, errors.New("failed to create a windows installation marker"))
		}
	}

	if *a.instConfig.SSH.ForwardAgent {
		if *a.instConfig.Plain {
			logrus.Warn("Running in plain mode. Ignoring ssh.forwardAgent")
		} else {
			faScript := `#!/bin/bash
set -eux -o pipefail
ln -sf "${SSH_AUTH_SOCK}" /run/host-services/ssh-auth.sock`
			faDesc := "linking ssh auth socket to static location /run/host-services/ssh-auth.sock"
			stdout, stderr, err := ssh.ExecuteScript(a.instSSHAddress, a.sshLocalPort, a.sshConfig, faScript, faDesc)
			logrus.Debugf("stdout=%#q, stderr=%#q, err=%v", stdout, stderr, err)
			if err != nil {
				errs = append(errs, fmt.Errorf("stdout=%#q, stderr=%#q: %w", stdout, stderr, err))
			}
		}
	}
	if *a.instConfig.MountType == limatype.REVSSHFS && !*a.instConfig.Plain {
		mounts, err := a.setupMounts(ctx)
		if err != nil {
			errs = append(errs, err)
		}
		a.mounts = mounts
		a.cleanUp(func() error {
			var unmountErrs []error
			for _, m := range mounts {
				if unmountErr := m.close(); unmountErr != nil {
					unmountErrs = append(unmountErrs, unmountErr)
				}
			}
			return errors.Join(unmountErrs...)
		})
	}
	if len(a.instConfig.AdditionalDisks) > 0 {
		a.cleanUp(func() error {
			var unlockErrs []error
			for _, d := range a.instConfig.AdditionalDisks {
				disk, inspectErr := store.InspectDisk(d.Name, d.FSType)
				if inspectErr != nil {
					unlockErrs = append(unlockErrs, inspectErr)
					continue
				}
				logrus.Infof("Unmounting disk %#q", disk.Name)
				if unlockErr := disk.Unlock(); unlockErr != nil {
					unlockErrs = append(unlockErrs, unlockErr)
				}
			}
			return errors.Join(unlockErrs...)
		})
	}

	staticPortForwards := a.separateStaticPortForwards()
	a.addStaticPortForwardsFromList(ctx, staticPortForwards)

	hasGuestAgentDaemon := !*a.instConfig.Plain && *a.instConfig.OS == limatype.LINUX
	var bootDone chan struct{}
	var bootDeadline time.Time
	if hasGuestAgentDaemon {
		go a.watchGuestAgentEvents(ctx)
		go a.startTimeSync(ctx)
		if a.showProgress {
			bootDone = make(chan struct{})
			bootDeadline = time.Now().Add(cloudInitMonitorTimeout)
			cloudInitDone := make(chan struct{})
			go func() {
				// Progress mode follows a first boot that may download packages
				// for a long time; the caller's idle timeout detects a stall.
				timeoutCtx, cancel := context.WithDeadline(ctx, bootDeadline)
				defer cancel()

				a.watchCloudInitProgress(timeoutCtx, bootDone)
				close(cloudInitDone)
			}()

			go func() {
				<-cloudInitDone
				logrus.Debug("Cloud-init monitoring completed, VM is fully ready")
			}()
		}
	}

	optionalRequirements := a.optionalRequirements()
	if *a.instConfig.OS == limatype.WINDOWS {
		optionalRequirements = a.optionalWinRequirements()
	}

	if err := a.waitForRequirements(ctx, "optional", optionalRequirements); err != nil {
		errs = append(errs, err)
	}
	if hasGuestAgentDaemon {
		logrus.Info("Waiting for the guest agent to be running")
		select {
		case <-a.guestAgentAliveCh:
			// NOP
		case <-time.After(time.Minute):
			errs = append(errs, errors.New("guest agent does not seem to be running; port forwards will not work"))
		}
	}

	if err := a.waitForFinalRequirements(ctx, bootDeadline); err != nil {
		errs = append(errs, err)
	} else if bootDone != nil {
		close(bootDone)
	}
	// Copy all config files _after_ the requirements are done
	for _, rule := range a.instConfig.CopyToHost {
		sshAddress, sshPort := a.sshAddressPort()
		if err := copyToHost(ctx, a.sshConfig, sshAddress, sshPort, rule.HostFile, rule.GuestFile, rule.SkipIfMissing); err != nil {
			errs = append(errs, err)
		}
	}
	a.cleanUp(func() error {
		var rmErrs []error
		for _, rule := range a.instConfig.CopyToHost {
			if rule.DeleteOnStop {
				logrus.Infof("Deleting %s", rule.HostFile)
				if err := os.RemoveAll(rule.HostFile); err != nil {
					rmErrs = append(rmErrs, err)
				}
			}
		}
		return errors.Join(rmErrs...)
	})
	return errors.Join(errs...)
}

// cleanUp registers a cleanup function to be called when the host agent is stopped.
// The cleanup functions are called before the context is cancelled, in the reverse order of their registration.
func (a *HostAgent) cleanUp(fn func() error) {
	a.onCloseMu.Lock()
	defer a.onCloseMu.Unlock()
	a.onClose = append(a.onClose, fn)
}

func (a *HostAgent) close() error {
	a.onCloseMu.Lock()
	defer a.onCloseMu.Unlock()
	logrus.Infof("Shutting down the host agent")
	var errs []error
	for _, f := range slices.Backward(a.onClose) {
		if err := f(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (a *HostAgent) watchGuestAgentEvents(ctx context.Context) {
	// TODO: use vSock (when QEMU for macOS gets support for vSock)

	// Setup all socket forwards and defer their teardown
	if !a.driver.Info(ctx).Features.SkipSocketForwarding {
		logrus.Debugf("Forwarding unix sockets")
		sshAddress, sshPort := a.sshAddressPort()
		for _, rule := range a.instConfig.PortForwards {
			if rule.GuestSocket != "" {
				local := hostAddress(rule, &guestagentapi.IPPort{})
				_ = forwardSSH(ctx, a.sshConfig, sshAddress, sshPort, local, rule.GuestSocket, verbForward, rule.Reverse)
			}
		}
	}

	localUnix := filepath.Join(a.instDir, filenames.GuestAgentSock)
	remoteUnix := "/run/lima-guestagent.sock"

	a.cleanUp(func() error {
		logrus.Debugf("Stop forwarding unix sockets")
		var errs []error
		sshAddress, sshPort := a.sshAddressPort()
		for _, rule := range a.instConfig.PortForwards {
			if rule.GuestSocket != "" {
				local := hostAddress(rule, &guestagentapi.IPPort{})
				if err := forwardSSH(ctx, a.sshConfig, sshAddress, sshPort, local, rule.GuestSocket, verbCancel, rule.Reverse); err != nil {
					errs = append(errs, err)
				}
			}
		}
		if a.driver.ForwardGuestAgent(ctx) {
			if err := a.cancelGuestAgentSockForward(ctx, localUnix, remoteUnix); err != nil {
				errs = append(errs, err)
			}
		}
		return errors.Join(errs...)
	})

	go func() {
		if a.instConfig.MountInotify == nil || !*a.instConfig.MountInotify {
			return
		}
		client := a.getClient()
		if client == nil || !isGuestAgentSocketAccessible(ctx, client) {
			if a.driver.ForwardGuestAgent(ctx) {
				a.forwardGuestAgentSock(ctx, localUnix, remoteUnix)
			}
		}
		// Re-spawn startInotify when its gRPC stream dies (typically because
		// the guest agent restarted). Without this, host-side file changes
		// silently stop propagating into the guest after the first reconnect.
		for {
			if err := a.startInotify(ctx); err != nil && !errors.Is(err, context.Canceled) {
				logrus.WithError(err).Warn("inotify stream ended; will retry")
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(10 * time.Second):
			}
		}
	}()

	// ensure close before ctx is cancelled
	a.cleanUp(a.grpcPortForwarder.Close)
	a.cleanUp(func() error {
		a.clientMu.Lock()
		defer a.clientMu.Unlock()
		if a.client == nil {
			return nil
		}
		err := a.client.Close()
		a.client = nil
		return err
	})

	const (
		minRetryBackoff = 2 * time.Second
		maxRetryBackoff = 10 * time.Second
	)
	retryBackoff := minRetryBackoff
	for {
		client := a.getClient()
		if client == nil || !isGuestAgentSocketAccessible(ctx, client) {
			if a.driver.ForwardGuestAgent(ctx) {
				a.forwardGuestAgentSock(ctx, localUnix, remoteUnix)
			}
		}
		client, err := a.getOrCreateClient(ctx)
		if err == nil {
			started := time.Now()
			if err := a.processGuestAgentEvents(ctx, client); err != nil {
				if !errors.Is(err, context.Canceled) {
					logrus.WithError(err).Warn("guest agent events closed unexpectedly")
				}
			}
			if time.Since(started) >= 5*time.Second {
				retryBackoff = minRetryBackoff
			}
		} else {
			if !strings.Contains(err.Error(), context.Canceled.Error()) {
				logrus.WithError(err).Warn("connection to the guest agent was closed unexpectedly")
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(retryBackoff):
		}
		retryBackoff = min(retryBackoff*2, maxRetryBackoff)
	}
}

func (a *HostAgent) addStaticPortForwardsFromList(ctx context.Context, staticPortForwards []limatype.PortForward) {
	sshAddress, sshPort := a.sshAddressPort()
	for _, rule := range staticPortForwards {
		if rule.GuestSocket == "" {
			guest := &guestagentapi.IPPort{
				Ip:       rule.GuestIP.String(),
				Port:     int32(rule.GuestPort),
				Protocol: rule.Proto,
			}
			local, remote := a.portForwarder.forwardingAddresses(guest)
			if local != "" {
				logrus.Infof("Setting up static TCP forwarding from %s to %s", remote, local)
				if err := forwardTCP(ctx, a.sshConfig, sshAddress, sshPort, local, remote, verbForward); err != nil {
					logrus.WithError(err).Warnf("failed to set up static TCP forwarding %s -> %s", remote, local)
				}
			}
		}
	}
}

// separateStaticPortForwards separates static port forwards from a.instConfig.PortForwards,
// updates a.instConfig.PortForwards to contain only non-static port forwards,
// and returns the list of static port forwards.
func (a *HostAgent) separateStaticPortForwards() []limatype.PortForward {
	staticPortForwards := make([]limatype.PortForward, 0, len(a.instConfig.PortForwards))
	nonStaticPortForwards := make([]limatype.PortForward, 0, len(a.instConfig.PortForwards))

	for i := range len(a.instConfig.PortForwards) {
		rule := a.instConfig.PortForwards[i]
		if rule.Static {
			logrus.Debugf("Found static port forward: guest=%d host=%d", rule.GuestPort, rule.HostPort)
			staticPortForwards = append(staticPortForwards, rule)
		} else {
			logrus.Debugf("Found non-static port forward: guest=%d host=%d", rule.GuestPort, rule.HostPort)
			nonStaticPortForwards = append(nonStaticPortForwards, rule)
		}
	}

	logrus.Debugf("Static port forwards: %d, Non-static port forwards: %d", len(staticPortForwards), len(nonStaticPortForwards))

	a.instConfig.PortForwards = nonStaticPortForwards
	return staticPortForwards
}

func isGuestAgentSocketAccessible(ctx context.Context, client *guestagentclient.GuestAgentClient) bool {
	// Reconnection holds clientMu while probing. Bound the RPC so a stale guest
	// connection cannot prevent shutdown from acquiring the same lock.
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, err := client.Info(ctx)
	return err == nil
}

// getClient returns the current guest agent client under the clientMu lock,
// so callers observe a consistent (non-mid-transition) snapshot. It only
// reads, so port forwarding dials (one per accepted connection) do not
// serialize on each other; they still wait while getOrCreateClient probes or
// replaces the client, which the probe timeout bounds.
func (a *HostAgent) getClient() *guestagentclient.GuestAgentClient {
	a.clientMu.RLock()
	defer a.clientMu.RUnlock()
	return a.client
}

func (a *HostAgent) getOrCreateClient(ctx context.Context) (*guestagentclient.GuestAgentClient, error) {
	a.clientMu.Lock()
	defer a.clientMu.Unlock()
	if a.client != nil && isGuestAgentSocketAccessible(ctx, a.client) {
		return a.client, nil
	}
	// The previous client (if any) is unreachable: close its underlying gRPC
	// ClientConn before replacing it, otherwise the resolver/transport
	// goroutines and the dialed net.Conn (e.g. forwarded ga.sock) leak across
	// every guest agent restart or VM reboot.
	if a.client != nil {
		if err := a.client.Close(); err != nil {
			logrus.WithError(err).Debug("failed to close stale guest agent client")
		}
		a.client = nil
	}
	var err error
	a.client, err = guestagentclient.NewGuestAgentClient(a.createConnection)
	return a.client, err
}

func (a *HostAgent) createConnection(ctx context.Context) (net.Conn, error) {
	conn, _, err := a.driver.GuestAgentConn(ctx)
	// default to forwarded sock
	if conn == nil && err == nil {
		var d net.Dialer
		conn, err = d.DialContext(ctx, "unix", filepath.Join(a.instDir, filenames.GuestAgentSock))
	}
	return conn, err
}

func (a *HostAgent) processGuestAgentEvents(ctx context.Context, client *guestagentclient.GuestAgentClient) error {
	info, err := client.Info(ctx)
	if err != nil {
		return err
	}
	logrus.Info("Guest agent is running")
	a.guestAgentAliveChOnce.Do(func() {
		close(a.guestAgentAliveCh)
	})

	logrus.Debugf("guest agent info: %+v", info)

	onEvent := func(ev *guestagentapi.Event) error {
		logrus.Debugf("guest agent event: %+v", ev)
		for _, f := range ev.Errors {
			logrus.Warnf("received error from the guest: %#q", f)
		}
		// IPPort.Ip is under the guest's control and ends up in PortForwardEvent.GuestAddr,
		// which limactl start/watch print to the terminal, so reject anything that is not an IP.
		for _, f := range slices.Concat(ev.AddedLocalPorts, ev.RemovedLocalPorts) {
			if net.ParseIP(f.Ip) == nil {
				return fmt.Errorf("guest agent reported invalid IP %#q", f.Ip)
			}
		}
		// History of the default value of useSSHFwd:
		// - v0.1.0:        true  (effectively)
		// - v1.0.0:        false
		// - v1.0.1:        true
		// - v1.1.0-beta.0: false
		useSSHFwd := false
		if envVar := os.Getenv("LIMA_SSH_PORT_FORWARDER"); envVar != "" {
			b, err := strconv.ParseBool(envVar)
			if err != nil {
				logrus.WithError(err).Warnf("invalid LIMA_SSH_PORT_FORWARDER value %#q", envVar)
			} else {
				useSSHFwd = b
			}
		}
		if useSSHFwd {
			a.portForwarder.OnEvent(ctx, ev)
		} else {
			// Dial through whichever client is current, not the one that
			// reported the port: the listener stays open across reconnects.
			a.grpcPortForwarder.OnEvent(ctx, a.grpcTunnelDialer, ev)
		}
		return nil
	}

	if err := client.Events(ctx, onEvent); err != nil {
		if status.Code(err) == codes.Canceled {
			return context.Canceled
		}
		return err
	}
	return io.EOF
}

const (
	verbForward = "forward"
	verbCancel  = "cancel"
)

func executeSSH(ctx context.Context, sshConfig *ssh.SSHConfig, sshAddress string, sshPort int, command ...string) error {
	args := sshConfig.Args()
	args = append(args,
		"-p", strconv.Itoa(sshPort),
		sshAddress,
		"--",
	)
	args = append(args, command...)
	cmd := exec.CommandContext(ctx, sshConfig.Binary(), args...)
	if out, err := cmd.Output(); err != nil {
		return fmt.Errorf("failed to run %v: %#q: %w", cmd.Args, string(out), err)
	}
	return nil
}

// forwardGuestAgentSock establishes (or re-establishes) the SSH local forward
// of the guest-agent unix socket. It is used both for the initial setup and
// to bring the forward back up after the guest agent has been restarted, the
// VM has been rebooted, or the gRPC stream has otherwise become unhealthy.
//
// The previous behavior was to call forwardSSH(verbForward) directly on every
// reconnect tick. forwardSSH unlinks the local socket file as its first step
// (so a fresh listener can bind), and the SSH ControlMaster still has the
// previous forward registered for the same listen path. The duplicate
// registration causes ssh -O forward to exit non-zero and forwardSSH to unlink
// the socket a second time on its failure branch — leaving ga.sock permanently
// missing on disk and breaking host↔guest gRPC, dynamic port forwarding, and
// inotify mount invalidation until limactl stop && limactl start. See #2227.
//
// The fix is twofold:
//  1. Best-effort verbCancel before verbForward, so the ControlMaster releases
//     the prior registration and the new bind succeeds cleanly.
//  2. Serialize via gaSockForwardMu, so the reconnect loop in
//     watchGuestAgentEvents, the inotify setup goroutine, and the cleanup
//     path cannot race on os.RemoveAll/bind of the same path.
func (a *HostAgent) forwardGuestAgentSock(ctx context.Context, localUnix, remoteUnix string) {
	a.gaSockForwardMu.Lock()
	defer a.gaSockForwardMu.Unlock()
	sshAddress, sshPort := a.sshAddressPort()
	// Best-effort teardown of any prior forward registered with the
	// ControlMaster. Errors are expected (e.g. on the very first call when
	// no forward exists yet) and intentionally ignored. Use ctx so shutdown
	// can unblock this call if the ControlMaster is unresponsive.
	_ = forwardSSH(ctx, a.sshConfig, sshAddress, sshPort, localUnix, remoteUnix, verbCancel, false)
	if err := forwardSSH(ctx, a.sshConfig, sshAddress, sshPort, localUnix, remoteUnix, verbForward, false); err != nil {
		logrus.WithError(err).Warn("failed to (re-)establish forward for the guest agent socket; will retry")
	}
}

// cancelGuestAgentSockForward tears down the SSH forward for the guest-agent
// unix socket. Serialized via gaSockForwardMu so it cannot race with the
// reconnect path in forwardGuestAgentSock.
func (a *HostAgent) cancelGuestAgentSockForward(ctx context.Context, localUnix, remoteUnix string) error {
	a.gaSockForwardMu.Lock()
	defer a.gaSockForwardMu.Unlock()
	sshAddress, sshPort := a.sshAddressPort()
	return forwardSSH(ctx, a.sshConfig, sshAddress, sshPort, localUnix, remoteUnix, verbCancel, false)
}

// forwardSSH is a var (not a func) so tests can stub it without touching real ssh.
var forwardSSH = func(ctx context.Context, sshConfig *ssh.SSHConfig, sshAddress string, sshPort int, local, remote, verb string, reverse bool) error {
	args := sshConfig.Args()
	args = append(args,
		"-T",
		"-O", verb,
	)
	if reverse {
		args = append(args,
			"-R", remote+":"+local,
		)
	} else {
		args = append(args,
			"-L", local+":"+remote,
		)
	}
	args = append(args,
		"-N",
		"-f",
		"-p", strconv.Itoa(sshPort),
		sshAddress,
		"--",
	)
	if strings.HasPrefix(local, "/") {
		switch verb {
		case verbForward:
			if reverse {
				logrus.Infof("Forwarding %#q (host) to %#q (guest)", local, remote)
				if err := executeSSH(ctx, sshConfig, sshAddress, sshPort, "rm", "-f", remote); err != nil {
					logrus.WithError(err).Warnf("Failed to clean up %#q (guest) before setting up forwarding", remote)
				}
			} else {
				logrus.Infof("Forwarding %#q (guest) to %#q (host)", remote, local)
				if err := osutil.RemoveStaleSocket(local); err != nil {
					logrus.WithError(err).Warnf("Failed to clean up %#q (host) before setting up forwarding", local)
				}
			}
			if err := os.MkdirAll(filepath.Dir(local), 0o750); err != nil {
				return fmt.Errorf("can't create directory for local socket %#q: %w", local, err)
			}
		case verbCancel:
			if reverse {
				logrus.Infof("Stopping forwarding %#q (host) to %#q (guest)", local, remote)
				if err := executeSSH(ctx, sshConfig, sshAddress, sshPort, "rm", "-f", remote); err != nil {
					logrus.WithError(err).Warnf("Failed to clean up %#q (guest) after stopping forwarding", remote)
				}
			} else {
				logrus.Infof("Stopping forwarding %#q (guest) to %#q (host)", remote, local)
				defer func() {
					if err := osutil.RemoveStaleSocket(local); err != nil {
						logrus.WithError(err).Warnf("Failed to clean up %#q (host) after stopping forwarding", local)
					}
				}()
			}
		default:
			panic(fmt.Errorf("invalid verb %#q", verb))
		}
	}
	cmd := exec.CommandContext(ctx, sshConfig.Binary(), args...)
	logrus.Debugf("Running %#q", cmd)
	if out, err := cmd.Output(); err != nil {
		if verb == verbForward && strings.HasPrefix(local, "/") {
			if reverse {
				logrus.WithError(err).Warnf("Failed to set up forward from %#q (host) to %#q (guest)", local, remote)
				if err := executeSSH(ctx, sshConfig, sshAddress, sshPort, "rm", "-f", remote); err != nil {
					logrus.WithError(err).Warnf("Failed to clean up %#q (guest) after forwarding failed", remote)
				}
			} else {
				logrus.WithError(err).Warnf("Failed to set up forward from %#q (guest) to %#q (host)", remote, local)
				if removeErr := osutil.RemoveStaleSocket(local); removeErr != nil {
					logrus.WithError(removeErr).Warnf("Failed to clean up %#q (host) after forwarding failed", local)
				}
			}
		}
		return fmt.Errorf("failed to run %v: %#q: %w", cmd.Args, string(out), err)
	}
	return nil
}

// cloudInitMonitorTimeout bounds how long watchCloudInitProgress follows a
// first boot; the caller's idle timeout detects a stall long before that.
const (
	cloudInitMonitorTimeout   = 2 * time.Hour
	cloudInitPostBootGrace    = 3 * time.Second
	cloudInitPostBootInterval = 3 * time.Second
)

// cloudInitProbe checks the guest's authoritative cloud-init state once
// finalRequirements has confirmed /run/lima-boot-done matches this boot.
type cloudInitProbe func(ctx context.Context) bool

// watchCloudInitProgress follows the guest's cloud-init output and reports it
// as CloudInitProgress events. It reports Completed only after it has seen
// cloud-init finish (either in the log stream or via guest status once
// bootDone confirms /run/lima-boot-done for this boot): a log stream that ends
// early (sshd restarting during provisioning, a dropped connection) is reopened
// until cloud-init finishes or ctx ends.
func (a *HostAgent) watchCloudInitProgress(ctx context.Context, bootDone <-chan struct{}) {
	a.watchCloudInitWithProbe(ctx, a.streamCloudInitLog, bootDone, a.probeCloudInitCompleted, cloudInitPostBootGrace, cloudInitPostBootInterval)
}

func (a *HostAgent) watchCloudInit(ctx context.Context, stream cloudInitStream) {
	a.watchCloudInitWithProbe(ctx, stream, nil, nil, 0, 0)
}

func (a *HostAgent) watchCloudInitWithProbe(ctx context.Context, stream cloudInitStream, bootDone <-chan struct{}, probe cloudInitProbe, probeDelay, probeInterval time.Duration) {
	completed := false
	defer func() {
		progress := &events.CloudInitProgress{Completed: true, LogLine: "Cloud-init monitoring completed successfully"}
		if !completed {
			// Not Completed: the caller must not take the VM as provisioned.
			reason := "Cloud-init monitoring stopped before cloud-init reported completion"
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				reason = fmt.Sprintf("Cloud-init monitoring timed out after %v before cloud-init reported completion", cloudInitMonitorTimeout)
				logrus.Warn(reason)
			} else {
				logrus.Info(reason)
			}
			progress = &events.CloudInitProgress{LogLine: reason}
		}
		a.emitCloudInitProgressEvent(context.Background(), progress)
		logrus.Debug("Cloud-init progress monitoring ended")
	}()

	logrus.Debug("Starting cloud-init progress monitoring")

	a.emitCloudInitProgressEvent(ctx, &events.CloudInitProgress{
		Active: true,
	})

	streamCtx, cancelStream := context.WithCancel(ctx)
	defer cancelStream()

	var verifiedComplete atomic.Bool
	probeDone := make(chan struct{})
	if bootDone != nil && probe != nil {
		go func() {
			defer close(probeDone)
			select {
			case <-streamCtx.Done():
				return
			case <-bootDone:
			}
			if probeDelay > 0 {
				timer := time.NewTimer(probeDelay)
				select {
				case <-streamCtx.Done():
					timer.Stop()
					return
				case <-timer.C:
				}
			}
			for {
				if streamCtx.Err() != nil {
					return
				}
				if probe(streamCtx) {
					verifiedComplete.Store(true)
					cancelStream()
					return
				}
				wait := probeInterval
				if wait <= 0 {
					wait = time.Second
				}
				timer := time.NewTimer(wait)
				select {
				case <-streamCtx.Done():
					timer.Stop()
					return
				case <-timer.C:
				}
			}
		}()
	} else {
		close(probeDone)
	}

	completed = followCloudInit(streamCtx, stream, func(line string, finished bool) {
		a.emitCloudInitProgressEvent(ctx, &events.CloudInitProgress{
			Active:    !finished,
			LogLine:   line,
			Completed: finished,
		})
	}, cloudInitRetryDelay)
	cancelStream()
	<-probeDone
	if !completed && verifiedComplete.Load() {
		completed = true
		a.emitCloudInitProgressEvent(ctx, &events.CloudInitProgress{
			Active:    false,
			LogLine:   "Cloud-init completed (verified via guest status)",
			Completed: true,
		})
	}
}

// cloudInitLogStreamScript follows cloud-init logs for the current boot.
// When falling back to /var/log/cloud-init-output.log, it advances past a
// previous boot only when a new "Cloud-init ... running" line starts after an
// earlier "Cloud-init ... finished" line, so trailing lines after the current
// boot's completion never cause tail to skip the completion marker (#782).
const cloudInitLogStreamScript = `if command -v systemctl >/dev/null 2>&1 && systemctl is-enabled -q cloud-init-main.service; then
	exec sudo journalctl -u cloud-init-main.service -b -S @0 -o cat -f
else
	start_line=$(sudo awk '
		BEGIN{b=1; e=0}
		/^Cloud-init.* running/{if(e>0 && b<=e){b=NR}}
		/^Cloud-init.* finished/{e=NR}
		END{print b}
	' /var/log/cloud-init-output.log 2>/dev/null || echo 1)
	exec sudo tail -n +"${start_line:-1}" -f /var/log/cloud-init-output.log
fi
`

func cloudInitCompletedProbeScript(iid string) string {
	return fmt.Sprintf(`BOOT_DONE=/run/lima-boot-done
[ "$(cat "$BOOT_DONE" 2>/dev/null)" = "%s" ] || exit 1
if command -v systemctl >/dev/null 2>&1 && systemctl is-enabled -q cloud-init-main.service 2>/dev/null; then
	state=$(systemctl show -p ActiveState --value cloud-init-main.service 2>/dev/null)
	sub=$(systemctl show -p SubState --value cloud-init-main.service 2>/dev/null)
	result=$(systemctl show -p Result --value cloud-init-main.service 2>/dev/null)
	case "$state:$sub:$result" in
		inactive:*:success|active:exited:success) exit 0 ;;
	esac
fi
if command -v cloud-init >/dev/null 2>&1; then
	status=$(cloud-init status 2>/dev/null || true)
	if [ -z "$status" ]; then
		status=$(sudo -n cloud-init status 2>/dev/null || true)
	fi
	case "$status" in
		*"status: done"*|*"status: degraded done"*|*"status: disabled"*) exit 0 ;;
	esac
fi
exit 1
`, iid)
}

func (a *HostAgent) probeCloudInitCompleted(ctx context.Context) bool {
	probeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return a.cloudInitCommand(probeCtx, cloudInitCompletedProbeScript(a.iid)).Run() == nil
}

func (a *HostAgent) cloudInitCommand(ctx context.Context, script string) *exec.Cmd {
	sshAddress, sshPort := a.sshAddressPort()
	args := a.sshConfig.Args()
	if runtime.GOOS == "windows" {
		// Windows SSH clients need a separate session for piped guest commands.
		args = sshutil.DisableControlMasterOptsFromSSHArgs(args)
	}
	args = append(args, "-T", "-p", strconv.Itoa(sshPort), sshAddress, "sh", "-s")
	cmd := exec.CommandContext(ctx, a.sshConfig.Binary(), args...)
	cmd.Stdin = strings.NewReader(script)
	return cmd
}

// cloudInitStream runs one command that follows the guest's cloud-init log
// from the start of the current boot, and passes its output to read. The
// command is ended once read returns.
type cloudInitStream func(ctx context.Context, read func(io.Reader)) error

func (a *HostAgent) streamCloudInitLog(ctx context.Context, read func(io.Reader)) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := a.cloudInitCommand(ctx, cloudInitLogStreamScript)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("failed to create stdout pipe for cloud-init monitoring: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("failed to start cloud-init monitoring command: %w", err)
	}
	read(stdout)
	// Ends `-f` once cloud-init has finished; a no-op if ssh already exited.
	cancel()
	return cmd.Wait()
}

// followCloudInit reads cloud-init log streams until one shows that cloud-init
// finished, and reports whether it did before ctx ended. Each stream replays
// the log from the start of the boot, so lines already reported by an earlier
// stream are parsed again but not reported again. retryDelay gives the wait
// before reopening a stream after attempt consecutive streams without new
// lines.
func followCloudInit(ctx context.Context, stream cloudInitStream, emit func(line string, finished bool), retryDelay func(attempt int) time.Duration) bool {
	reported := 0
	attempt := 0
	for {
		var lines int
		var finished bool
		err := stream(ctx, func(r io.Reader) {
			lines, finished = followCloudInitLog(r, reported, emit)
		})
		if finished {
			return true
		}
		if ctx.Err() != nil {
			return false
		}
		if lines > reported {
			reported = lines
			attempt = 0
		}
		delay := retryDelay(attempt)
		attempt++
		logrus.WithError(err).Debugf("cloud-init log stream ended before cloud-init finished; reopening in %v", delay)
		select {
		case <-ctx.Done():
			return false
		case <-time.After(delay):
		}
	}
}

func cloudInitRetryDelay(attempt int) time.Duration {
	const maxDelay = 30 * time.Second
	if attempt >= 5 {
		return maxDelay
	}
	return min(time.Second<<attempt, maxDelay)
}

// cloudInitMaxLine bounds one reported log line; the rest of a longer line
// (such as a progress bar without newlines) is dropped.
const cloudInitMaxLine = 64 * 1024

// followCloudInitLog reads one cloud-init log stream until it ends or shows
// that cloud-init finished. It reports every non-blank line after the first
// skip ones, and the line that shows cloud-init finished in any case. It
// returns the number of non-blank lines read and whether cloud-init finished.
func followCloudInitLog(r io.Reader, skip int, emit func(line string, finished bool)) (lines int, finished bool) {
	var p cloudInitLogParser
	br := bufio.NewReaderSize(r, cloudInitMaxLine)
	for {
		line, err := readCloudInitLine(br)
		if strings.TrimSpace(line) != "" {
			lines++
			finished = p.feed(line)
			if lines > skip || finished {
				emit(line, finished)
			}
			if finished {
				logrus.Debug("Cloud-init completion detected via log pattern")
				return lines, true
			}
		}
		if err != nil {
			return lines, false
		}
	}
}

// readCloudInitLine returns the next line without its line ending, cut to
// cloudInitMaxLine. err is set once the stream has ended.
func readCloudInitLine(br *bufio.Reader) (string, error) {
	var line []byte
	for {
		frag, isPrefix, err := br.ReadLine()
		if len(line) < cloudInitMaxLine {
			line = append(line, frag[:min(len(frag), cloudInitMaxLine-len(line))]...)
		}
		if err != nil || !isPrefix {
			return string(line), err
		}
	}
}

// cloudInitLogParser recognizes the end of cloud-init in its log output.
type cloudInitLogParser struct {
	mainServiceStarted bool
	finished           bool
}

// feed parses the next log line and reports whether cloud-init has finished.
func (p *cloudInitLogParser) feed(line string) bool {
	if p.finished {
		return true
	}
	if !p.mainServiceStarted {
		if isStartedCloudInitMainService(line) {
			logrus.Debug("cloud-init-main.service started detected via log pattern")
			p.mainServiceStarted = true
		} else if isCloudInitFinished(line) {
			p.finished = true
		}
	} else if isDeactivatedCloudInitMainService(line) {
		logrus.Debug("cloud-init-main.service deactivated detected via log pattern")
		p.finished = true
	}
	return p.finished
}

func isCloudInitFinished(line string) bool {
	line = strings.ToLower(strings.TrimSpace(line))
	return strings.Contains(line, "cloud-init") && strings.Contains(line, "finished")
}

func isStartedCloudInitMainService(line string) bool {
	line = strings.ToLower(strings.TrimSpace(line))
	return strings.HasPrefix(line, "started cloud-init-main.service")
}

func isDeactivatedCloudInitMainService(line string) bool {
	line = strings.ToLower(strings.TrimSpace(line))
	// Deactivated event lines normally end with a line reporting consumed CPU
	// time, while Type=oneshot + RemainAfterExit=yes units finish without
	// deactivating or emitting a Consumed line (#782).
	return strings.HasPrefix(line, "cloud-init-main.service: consumed") ||
		strings.HasPrefix(line, "finished cloud-init-main.service")
}

func copyToHost(ctx context.Context, sshConfig *ssh.SSHConfig, sshAddress string, sshPort int, local, remote string, skipIfMissing bool) error {
	args := sshConfig.Args()
	args = append(args,
		"-p", strconv.Itoa(sshPort),
		sshAddress,
		"--",
		"env", "LANG=C", "LC_ALL=C", "cat",
		remote,
	)
	logrus.Infof("Copying config from %s to %s", remote, local)
	if err := os.MkdirAll(filepath.Dir(local), 0o700); err != nil {
		return fmt.Errorf("can't create directory for local file %#q: %w", local, err)
	}
	cmd := exec.CommandContext(ctx, sshConfig.Binary(), args...)
	out, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && strings.Contains(string(exitErr.Stderr), "Permission denied") {
			logrus.Infof("Retrying %s with sudo (permission denied)", remote)
			sudoArgs := sshConfig.Args()
			sudoArgs = append(sudoArgs,
				"-p", strconv.Itoa(sshPort),
				sshAddress,
				"--",
				"sudo", "cat",
				remote,
			)
			cmd = exec.CommandContext(ctx, sshConfig.Binary(), sudoArgs...)
			out, err = cmd.Output()
		}
		if errors.As(err, &exitErr) && strings.Contains(string(exitErr.Stderr), "No such file or directory") {
			if skipIfMissing {
				logrus.Infof("Skip missing %s (no such file or directory)", remote)
				return nil
			}
		}
		if err != nil {
			return fmt.Errorf("failed to run %v: %#q: %w", cmd.Args, string(out), err)
		}
	}
	// The destination may sit inside a writable mount, so don't follow a
	// symlink planted there by the guest.
	if err := osutil.WriteFileBeneathDir(local, out, 0o600); err != nil {
		return fmt.Errorf("can't write to local file %#q: %w", local, err)
	}
	return nil
}
