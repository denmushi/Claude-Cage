package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"al.essio.dev/pkg/shellescape"
	"github.com/lima-vm/sshocker/pkg/reversesshfs"
)

// connectProject is the shared project entry point. Callers hold the lifecycle
// lock. Consumers may reconnect an existing grant; only adding a project grants
// access to a new host directory.
func (s *Server) connectProject(path string, add bool) (string, error) {
	if path == "" {
		path = s.workspace()
	}
	if isClientMountPath(path) {
		return s.clientMountWorkspace(path)
	}
	path, err := validateWorkspace(path, s.profile)
	if err != nil {
		return "", err
	}
	if !add {
		if path, err = s.projectWorkspace(path); err != nil {
			return "", err
		}
	}
	if err = s.ensureProjectShare(path); err != nil {
		return "", err
	}
	if !add {
		folders, err := s.projectFolders(path)
		if err != nil {
			return "", err
		}
		for _, folder := range folders {
			if folder != path {
				if err := s.ensureProjectShare(folder); err != nil {
					return "", err
				}
			}
		}
	}
	if add {
		if err = s.rememberSharedProject(path); err != nil {
			return "", err
		}
	}
	return path, nil
}

func (s *Server) openProject(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Workspace string `json:"workspace"`
		Add       bool   `json:"add"`
		Activate  bool   `json:"activate"`
	}
	if !readJSON(w, r, &input) {
		return
	}
	if input.Workspace == "" {
		http.Error(w, "请选择项目文件夹", 400)
		return
	}
	if !s.lockProjectOperation(r.Context()) {
		w.Header().Set("X-Cage-Recovery", "project-operation-busy")
		http.Error(w, "另一个操作仍在进行，请稍候", 409)
		return
	}
	defer s.op.Unlock()
	s.mu.Lock()
	ready, closing, preferences := s.ready, s.closing, s.preferences
	s.mu.Unlock()
	if closing || !ready || s.busy() {
		http.Error(w, "环境尚未就绪或正在处理其他操作，请稍后重试", 409)
		return
	}
	workspace, err := s.connectProject(input.Workspace, input.Add)
	if err != nil {
		s.projectConnectionError(w, err)
		return
	}
	activateLocal := (input.Activate || preferences.Workspace == "") && !isClientMountPath(workspace)
	if input.Activate && isClientMountPath(workspace) {
		s.mu.Lock()
		if m := s.clientMounts[workspace]; m == nil || !m.live() {
			s.mu.Unlock()
			requestError(w, errClientMountGone)
			return
		}
		s.clientWorkspace = workspace
		s.mu.Unlock()
	} else if activateLocal {
		preferences.Workspace = workspace
		if err = writePrivate(filepath.Join(s.profile, "workbench.json"), preferences); err != nil {
			requestError(w, err)
			return
		}
		s.mu.Lock()
		if input.Activate {
			s.clientWorkspace = ""
		}
		s.preferences.Workspace = workspace
		s.mu.Unlock()
	}
	if input.Activate || activateLocal {
		// Only plugins taking ${PROJECT_DIR}, in the background.
		s.restartProjectPlugins()
	}
	jsonReply(w, map[string]string{"workspace": workspace})
}

type projectTransport struct {
	io.ReadCloser
	io.WriteCloser
}

func (p projectTransport) Close() error { _ = p.ReadCloser.Close(); return p.WriteCloser.Close() }

type projectShare struct {
	cmd       *exec.Cmd
	transport projectTransport
	done      chan struct{}
	once      sync.Once
	detach    func()
	stderr    *fileControlStderr
}

func (p *projectShare) stop() {
	p.once.Do(func() {
		if p.cmd != nil && p.cmd.Process != nil {
			_ = p.cmd.Process.Kill()
		}
		if p.transport.ReadCloser != nil {
			_ = p.transport.Close()
		}
	})
}

func (p *projectShare) close() {
	p.stop()
	if p.done != nil {
		<-p.done
	}
	if p.detach != nil {
		p.detach()
	}
}

// The local SFTP server owns the host authorization boundary for the mount. The remote shell receives only that directory's byte stream.
// owner 是客机挂载呈现的属主，nil 时按未知处理，客机的 chown 照旧原样交给宿主。
func startProjectTransport(cmd *exec.Cmd, path string, owner *reversesshfs.Owner) (*projectShare, error) {
	output, childOutput, err := projectOutputPipe()
	if err != nil {
		return nil, err
	}
	// Only the child may retain the writer after Start, or SFTP never sees EOF.
	defer childOutput.Close()
	cmd.Stdout = childOutput
	input, err := cmd.StdinPipe()
	if err != nil {
		_ = output.Close()
		return nil, err
	}
	share := &projectShare{cmd: cmd, transport: projectTransport{output, input}, done: make(chan struct{})}
	if err = cmd.Start(); err != nil {
		_ = share.transport.Close()
		return nil, err
	}
	go func() {
		defer close(share.done)
		if owner != nil {
			_ = reversesshfs.ServeConfinedAs(share.transport, path, *owner, false, nil)
		} else {
			_ = reversesshfs.ServeConfined(share.transport, path, false, nil)
		}
		share.stop()
		_ = cmd.Wait()
	}()
	return share, nil
}

// Called under the lifecycle lock. Each SFTP server is rooted in exactly the
// directory the user opened; switching projects keeps existing mounts alive.
func (s *Server) ensureProjectShare(path string) (returned error) {
	s.mu.Lock()
	closing := s.closing
	s.mu.Unlock()
	if closing {
		return errJobsClosed
	}
	path, err := validateWorkspace(path, s.profile)
	if err != nil {
		return err
	}
	defer func() {
		if returned != nil {
			if _, err := s.projectWorkspace(path); err != nil {
				return
			}
		}
		s.setProjectError(path, returned)
	}()
	if path == s.environmentDir() {
		return nil
	}

	s.mu.Lock()
	current := s.projectShares[path]
	s.mu.Unlock()
	if current != nil {
		select {
		case <-current.done:
			current.close()
		default:
			return nil
		}
	}
	ctx, cancel := context.WithTimeout(s.operationContext(), 15*time.Second)
	defer cancel()
	quoted := shellescape.Quote(guestPath(path))
	// Stale FUSE mounts can remain after a control-service restart. Only reconnect
	// this explicitly authorized path, without changing other projects' mounts.
	prepared, err := s.guest(ctx, prepareProjectMountCommand(quoted))
	if err != nil {
		return errors.New("无法在 Cage 中准备项目目录")
	}
	// 挂载与 SFTP 服务使用同一组客机 UID/GID：客机工具把文件 chown 给自己时，宿主视为属主不变。
	owner := parseGuestOwner(prepared)
	probe, err := os.CreateTemp(path, ".cage-mount-probe-*")
	if err != nil {
		return fmt.Errorf("无法验证项目目录的读写权限：%w", err)
	}
	defer os.Remove(probe.Name())
	challenge := randomToken()
	if _, err = probe.WriteString(challenge); err != nil {
		_ = probe.Close()
		return err
	}
	if err = probe.Close(); err != nil {
		return err
	}
	// Present shared files as owned by the guest user. Host UID/GID values differ
	// across platforms and otherwise make Git reject an explicitly shared repo.
	s.mu.Lock()
	cache := s.preferences.ProjectFileCache
	s.mu.Unlock()
	script := "exec sshfs " + shellescape.Quote(":"+filepath.ToSlash(path)) + " " + quoted + " -o " + projectShareOptions(owner, cache)
	cmd := s.sshCommand(s.lifetimeContext(), "-T", s.sshTarget(), "--", script)
	share, err := startProjectTransport(cmd, path, owner)
	if err != nil {
		return err
	}
	for {
		if _, err = s.guest(ctx, "mountpoint -q "+quoted+" && test \"$(cat "+shellescape.Quote(guestPath(probe.Name()))+")\" = "+shellescape.Quote(challenge)); err == nil {
			break
		}
		select {
		case <-ctx.Done():
			share.close()
			return errors.New("项目文件夹连接超时，原有环境与会话保持运行")
		case <-share.done:
			share.close()
			return errors.New("项目文件夹未能连接，原有环境与会话保持运行")
		case <-time.After(100 * time.Millisecond):
		}
	}
	s.mu.Lock()
	if s.projectShares == nil {
		s.projectShares = map[string]*projectShare{}
	}
	s.projectShares[path] = share
	s.mu.Unlock()
	return nil
}

// projectFileCacheSeconds is how long the guest may answer from what it
// already knows about a shared file before asking the host again.
const projectFileCacheSeconds = 20

// prepareProjectMountCommand clears any live or stale FUSE mount at quoted
// before creating the mount directory. mountpoint -q calls stat(2) and fails
// with ENOTCONN/EIO on a stale FUSE mount, so inspect /proc/self/mountinfo
// first via findmnt --nocanonicalize and fall back to sudo umount -l when
// fusermount3 cannot detach the stale entry.
func prepareProjectMountCommand(quoted string) string {
	mounted := "findmnt -rn --nocanonicalize --mountpoint " + quoted + " >/dev/null 2>&1"
	return "if " + mounted + " || mountpoint -q -- " + quoted + " 2>/dev/null; then " +
		"fusermount3 -uz " + quoted + " 2>/dev/null || sudo -n umount -l -- " + quoted + " 2>/dev/null || ! " + mounted + "; " +
		"fi && sudo mkdir -p -- " + quoted + " && sudo chown \"$(id -u):$(id -g)\" -- " + quoted + " && id -u && id -g"
}

// parseGuestOwner 从 prepareProjectMountCommand 的输出末尾读出客机用户的 UID 与 GID，读不出时返回 nil。
func parseGuestOwner(output []byte) *reversesshfs.Owner {
	fields := strings.Fields(string(output))
	if len(fields) < 2 {
		return nil
	}
	uid, err := strconv.ParseUint(fields[len(fields)-2], 10, 32)
	if err != nil {
		return nil
	}
	gid, err := strconv.ParseUint(fields[len(fields)-1], 10, 32)
	if err != nil {
		return nil
	}
	return &reversesshfs.Owner{UID: uint32(uid), GID: uint32(gid)}
}

// projectShareOptions are the sshfs options of a project folder in a Linux
// guest. Every lookup and attribute read is otherwise a round trip to the
// host, and tools repeat them constantly: a status check of a repository
// asks about each of its files and probes missing files such as .gitignore in
// every folder. With the cache the guest kernel keeps names, negative lookups
// and attributes for projectFileCacheSeconds, so a file the host changes,
// deletes or extends can show as it was for that long; directory listings
// are always read from the host. The cache is the kernel's rather than
// sshfs's own because only the kernel's can be dropped on request
// (refreshProjectFiles).
func projectShareOptions(owner *reversesshfs.Owner, cache bool) string {
	ids := `uid="$(id -u)",gid="$(id -g)"`
	if owner != nil {
		ids = fmt.Sprintf("uid=%d,gid=%d", owner.UID, owner.GID)
	}
	options := `slave,allow_other,cache=no,nodev,nosuid,` + ids
	if cache {
		options += fmt.Sprintf(",entry_timeout=%d,attr_timeout=%d,negative_timeout=%d", projectFileCacheSeconds, projectFileCacheSeconds, projectFileCacheSeconds)
	}
	return options
}

// refreshProjectFiles makes the guest forget what it cached about shared
// files, so that changes made on the host are visible at once. A file some
// process holds open keeps its cached attributes until they expire.
func (s *Server) refreshProjectFiles(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	ready, closing := s.ready, s.closing
	s.mu.Unlock()
	if closing || !ready {
		http.Error(w, "环境尚未就绪，请稍后重试", 409)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	// Unused directory entries and inodes of every filesystem; nothing is lost.
	if _, err := s.guest(ctx, "echo 2 | sudo -n tee /proc/sys/vm/drop_caches >/dev/null"); err != nil {
		http.Error(w, "项目文件未能刷新，请稍后重试", 502)
		return
	}
	jsonReply(w, map[string]bool{"refreshed": true})
}

type sharedProjects struct {
	Paths  []string       `json:"paths"`
	Groups []projectGroup `json:"groups,omitempty"`
}

type projectShareError struct {
	Path     string `json:"path"`
	Message  string `json:"message"`
	Recovery string `json:"recovery,omitempty"`
}

func (e *projectShareError) Error() string { return e.Message }

func projectShareFailure(path string, err error) projectShareError {
	value := projectShareError{Path: path, Message: err.Error()}
	var failure *projectShareError
	if errors.As(err, &failure) {
		value.Recovery = failure.Recovery
	}
	return value
}

func (s *Server) setProjectError(path string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, failure := range s.projectErrors {
		if failure.Path == path {
			if err == nil {
				s.projectErrors = append(s.projectErrors[:i], s.projectErrors[i+1:]...)
			} else {
				s.projectErrors[i] = projectShareFailure(path, err)
			}
			return
		}
	}
	if err != nil {
		s.projectErrors = append(s.projectErrors, projectShareFailure(path, err))
	}
}

// The saved directory grants are the project list. Retain a legacy current
// selection as an ordinary project, without granting the transfer directory.
func (s *Server) projectPaths() ([]string, error) {
	var saved sharedProjects
	if b, err := os.ReadFile(filepath.Join(s.profile, "projects.json")); err == nil {
		if err = json.Unmarshal(b, &saved); err != nil {
			return nil, err
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	paths := []string{}
	s.mu.Lock()
	current := s.preferences.Workspace
	s.mu.Unlock()
	for _, path := range append(saved.Paths, current) {
		found := path == ""
		for _, existing := range paths {
			found = found || path == existing
		}
		if !found {
			paths = append(paths, path)
		}
	}
	return s.appendClientMounts(paths), nil
}

func (s *Server) projectWorkspace(path string) (string, error) {
	if path == "" {
		path = s.workspace()
	}
	if isClientMountPath(path) {
		return s.clientMountWorkspace(path)
	}
	paths, err := s.projectPaths()
	if err != nil {
		return "", errors.New("无法读取项目列表，请检查项目配置")
	}
	for _, authorized := range paths {
		if path == authorized {
			return validateWorkspace(path, s.profile)
		}
	}
	return "", errors.New("请先通过打开项目添加该文件夹")
}

func (s *Server) rememberSharedProject(path string) error {
	var saved sharedProjects
	if b, err := os.ReadFile(filepath.Join(s.profile, "projects.json")); err == nil {
		if err = json.Unmarshal(b, &saved); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	for _, p := range saved.Paths {
		if p == path {
			return nil
		}
	}
	saved.Paths = append(saved.Paths, path)
	return writePrivate(filepath.Join(s.profile, "projects.json"), saved)
}
func (s *Server) restoreProjectShares() {
	var saved sharedProjects
	if b, err := os.ReadFile(filepath.Join(s.profile, "projects.json")); err == nil {
		_ = json.Unmarshal(b, &saved)
	}
	s.mu.Lock()
	current := s.preferences.Workspace
	s.mu.Unlock()
	if current != "" {
		found := false
		for _, p := range saved.Paths {
			found = found || p == current
		}
		if !found {
			saved.Paths = append(saved.Paths, current)
		}
	}
	var failures []projectShareError
	firstRestored := ""
	for _, path := range saved.Paths {
		if err := s.ensureProjectShare(path); err != nil {
			failures = append(failures, projectShareFailure(path, err))
		} else {
			if firstRestored == "" {
				firstRestored = path
			}
			if err := s.rememberSharedProject(path); err != nil {
				failures = append(failures, projectShareError{Path: path, Message: "项目已连接，但未能保存项目记录：" + err.Error()})
			}
		}
	}
	if current == "" && firstRestored != "" {
		s.mu.Lock()
		next := s.preferences
		s.mu.Unlock()
		if next.Workspace == "" {
			next.Workspace = firstRestored
			if err := writePrivate(filepath.Join(s.profile, "workbench.json"), next); err == nil {
				s.mu.Lock()
				if s.preferences.Workspace == "" {
					s.preferences.Workspace = firstRestored
				}
				s.mu.Unlock()
			}
		}
	}
	s.mu.Lock()
	s.projectErrors = failures
	s.mu.Unlock()
}
func (s *Server) closeProjectShares() {
	s.closeClientMounts()
	s.mu.Lock()
	shares := s.projectShares
	s.projectShares = nil
	s.mu.Unlock()
	for _, share := range shares {
		share.stop()
	}
	for _, share := range shares {
		share.close()
	}
}
