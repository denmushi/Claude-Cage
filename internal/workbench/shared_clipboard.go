package workbench

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"al.essio.dev/pkg/shellescape"
	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/clipboardfiles"
	"github.com/Lee-xeo/Claude-Cage/internal/transfermeta"
	"github.com/google/uuid"
)

const clipboardWireLimit = 30 << 20

// 保留当前后端配套的客机脚本，使已有 Linux 客机也能建立剪贴板连接。
// 将脚本压缩为单个参数，避免完整脚本经过两层转义后超出 Windows 进程命令行上限。
var linuxClipboardCommand = sync.OnceValues(func() (string, error) { return compressedClipboardCommand(cage.SharedClipboardHelper) })

func compressedClipboardCommand(script string) (string, error) {
	var compressed bytes.Buffer
	writer := zlib.NewWriter(&compressed)
	if _, err := io.WriteString(writer, script); err != nil {
		return "", err
	}
	if err := writer.Close(); err != nil {
		return "", err
	}
	// 移除载荷参数后，辅助脚本仍收到原有操作参数，stdin 也仍用于剪贴板协议。
	const bootstrap = `import base64,sys,zlib; exec(compile(zlib.decompress(base64.b64decode(sys.argv.pop(1))), '<clipboard-bridge>', 'exec'))`
	return "exec sudo -n /usr/bin/python3 -c " + shellescape.Quote(bootstrap) + " " +
		base64.StdEncoding.EncodeToString(compressed.Bytes()), nil
}

// clipboardExitGrace is how long an ended clipboard connection has to
// close on its own before its SSH process is killed.
const clipboardExitGrace = 2 * time.Second

// stopClipboardGently makes the end of cmd's context close the helper's
// stdin instead of killing SSH. The helper exits at that EOF and SSH ends
// its connection the normal way, so the guest's sshd closes it too. A
// killed SSH relies on the transport to tell the guest; vz did not pass a
// half-close on, and each guest connection then held one of sshd's limited
// connection slots. SSH is killed only if it is still running after
// clipboardExitGrace.
func stopClipboardGently(cmd *exec.Cmd, stdin io.Closer) {
	cmd.Cancel = stdin.Close
	cmd.WaitDelay = clipboardExitGrace
}

type clipboardPayload struct {
	Hello   *clipboardHello `json:"hello,omitempty"`
	Text    *string         `json:"text,omitempty"`
	PNG     string          `json:"png,omitempty"`
	Files   json.RawMessage `json:"files,omitempty"`
	Error   string          `json:"error,omitempty"`
	Source  string          `json:"source,omitempty"`
	Serial  int             `json:"serial,omitempty"`
	Ack     int             `json:"ack,omitempty"`
	Release []string        `json:"release,omitempty"`
}

type clipboardHello struct {
	Version     int      `json:"version"`
	OS          string   `json:"os"`
	Session     string   `json:"session"`
	Formats     []string `json:"formats"`
	Available   bool     `json:"available"`
	FileRelease bool     `json:"file_release,omitempty"`
}

// The profile chooses the transport. A guest file selection can never choose
// an executable, account, remote command or host path.
func (s *Server) clipboardCommand(ctx context.Context, operation string, selection clipboardFileSelection) (*exec.Cmd, string, error) {
	helper, err := s.linuxTemplate(cage.SharedClipboardHelper)
	if err != nil {
		return nil, "", err
	}
	command, err := compressedClipboardCommand(helper)
	if err != nil {
		return nil, "", err
	}
	switch operation {
	case "stream":
		if selection.DesktopID != "" {
			if !validClaudeID(selection.DesktopID) {
				return nil, "", errors.New("Desktop 标识无效")
			}
			command += " --desktop " + shellescape.Quote(selection.DesktopID)
		}
	case "import":
		session := selection.Session
		desktopID := selection.DesktopID
		if session == "" && desktopID == "" {
			s.mu.Lock()
			session = s.clipboardGuestSession
			desktopID = s.clipboardDesktop
			s.mu.Unlock()
		}
		command += " --import --session " + shellescape.Quote(session)
		if desktopID != "" {
			if !validClaudeID(desktopID) {
				return nil, "", errors.New("Desktop 标识无效")
			}
			command += " --desktop " + shellescape.Quote(desktopID)
		}
	case "export":
		if selection.User != "cage" && selection.User != "cage-browser" {
			return nil, "", errors.New("剪贴板文件来源无效")
		}
		command += " --export-user " + selection.User + " --paths-stdin"
		if selection.DesktopID != "" {
			if !validClaudeID(selection.DesktopID) {
				return nil, "", errors.New("Desktop 标识无效")
			}
			command += " --desktop " + shellescape.Quote(selection.DesktopID)
		}
	default:
		return nil, "", errors.New("剪贴板操作无效")
	}
	cmd := s.sshCommand(ctx, "-T", s.sshTarget(), "--", command)
	if operation == "export" {
		data, _ := json.Marshal(selection.Paths)
		cmd.Stdin = bytes.NewReader(data)
	}
	return cmd, "cage", nil
}

type clipboardFileSelection struct {
	DesktopID string
	Session   string
	Paths     []string
	User      string
	lease     *clipboardFileLease
}

type clipboardFileLease struct {
	readers int
	retired bool
	release func()
}

// clipboardSelections are the file selections copied in one system and
// waiting to be pasted in the other: references to files, never their
// contents or a history. A selection stays readable while someone reads it,
// and the guest is told to drop its copy once the selection is retired and
// its last reader is done. They have a lock of their own.
type clipboardSelections struct {
	mu    sync.Mutex
	files map[string]clipboardFileSelection
	// Tells the guest to drop its copy of some paths; nil when it cannot.
	release func([]string)
}

// setRelease says how the guest is told from now on; selections registered
// earlier keep what they were given.
func (c *clipboardSelections) setRelease(release func([]string)) {
	c.mu.Lock()
	c.release = release
	c.mu.Unlock()
}

// register returns the reference of a selection, the existing one when the
// same user copied the same paths for the same desktop again.
func (c *clipboardSelections) register(paths []string, user, desktop string) string {
	c.mu.Lock()
	if c.files == nil {
		c.files = map[string]clipboardFileSelection{}
	}
	for id, previous := range c.files {
		if previous.User == user && previous.DesktopID == desktop && slices.Equal(previous.Paths, paths) {
			c.mu.Unlock()
			return id
		}
	}
	var releases []func()
	if len(c.files) >= 100 {
		releases = c.retireAllLocked()
	}
	id := uuid.NewString()
	ownedPaths := append([]string(nil), paths...)
	lease := &clipboardFileLease{}
	if release := c.release; release != nil {
		lease.release = func() { release(ownedPaths) }
	}
	c.files[id] = clipboardFileSelection{DesktopID: desktop, Paths: ownedPaths, User: user, lease: lease}
	c.mu.Unlock()
	for _, release := range releases {
		release()
	}
	return id
}

func (c *clipboardSelections) retireAllLocked() []func() {
	var releases []func()
	for id, selection := range c.files {
		delete(c.files, id)
		if selection.lease != nil {
			selection.lease.retired = true
			if selection.lease.readers == 0 && selection.lease.release != nil {
				releases = append(releases, selection.lease.release)
			}
		}
	}
	return releases
}

func (c *clipboardSelections) clear() {
	c.mu.Lock()
	releases := c.retireAllLocked()
	c.mu.Unlock()
	for _, release := range releases {
		release()
	}
}

// retire forgets one selection; a reader that already has it finishes first.
func (c *clipboardSelections) retire(id string) {
	c.mu.Lock()
	selection := c.files[id]
	delete(c.files, id)
	var release func()
	if selection.lease != nil {
		selection.lease.retired = true
		if selection.lease.readers == 0 {
			release = selection.lease.release
		}
	}
	c.mu.Unlock()
	if release != nil {
		release()
	}
}

// acquire returns a selection for reading and what to call when done.
func (c *clipboardSelections) acquire(id string) (clipboardFileSelection, func()) {
	c.mu.Lock()
	selection := c.files[id]
	if selection.lease != nil {
		selection.lease.readers++
	}
	c.mu.Unlock()
	return selection, func() {
		var release func()
		c.mu.Lock()
		if selection.lease != nil {
			selection.lease.readers--
			if selection.lease.retired && selection.lease.readers == 0 {
				release = selection.lease.release
			}
		}
		c.mu.Unlock()
		if release != nil {
			release()
		}
	}
}

func (c *clipboardSelections) selection(id string) clipboardFileSelection {
	c.mu.Lock()
	defer c.mu.Unlock()
	selection := c.files[id]
	selection.Paths = append([]string(nil), selection.Paths...)
	return selection
}

func (s *Server) registerClipboardFiles(paths []string, user string, desktopID ...string) string {
	desktop := ""
	if len(desktopID) > 0 {
		desktop = desktopID[0]
	}
	return s.clipboardSelections.register(paths, user, desktop)
}

func (s *Server) clearClipboardFiles()            { s.clipboardSelections.clear() }
func (s *Server) releaseClipboardFiles(id string) { s.clipboardSelections.retire(id) }

func (s *Server) acquireClipboardFiles(id string) (clipboardFileSelection, func()) {
	return s.clipboardSelections.acquire(id)
}

func (s *Server) clipboardFileSelection(id string) clipboardFileSelection {
	return s.clipboardSelections.selection(id)
}

func (s *Server) acquireClipboardSlot(parent context.Context, desktopID string) (context.Context, context.CancelFunc, func(), bool) {
	for {
		s.mu.Lock()
		if !s.ready || s.closing {
			s.mu.Unlock()
			return nil, nil, nil, false
		}
		if s.clipboardCancel == nil {
			ctx, cancel := context.WithCancel(parent)
			done := make(chan struct{})
			s.clipboardCancel = cancel
			s.clipboardDone = done
			s.clipboardDesktop = desktopID
			s.mu.Unlock()
			release := func() {
				cancel()
				s.mu.Lock()
				if s.clipboardDone == done {
					s.clipboardCancel = nil
					s.clipboardDone = nil
					s.clipboardDesktop = ""
					s.clipboardSelections.setRelease(nil)
				}
				s.mu.Unlock()
				close(done)
			}
			return ctx, cancel, release, true
		}
		// Switching between the default workbench clipboard and an isolated
		// Desktop instance supersedes the outgoing connection without a 409
		// reconnect delay. Duplicate connections to the same target still fail.
		if s.clipboardDesktop == desktopID {
			s.mu.Unlock()
			return nil, nil, nil, false
		}
		prevCancel, prevDone := s.clipboardCancel, s.clipboardDone
		s.mu.Unlock()
		prevCancel()
		if prevDone == nil {
			return nil, nil, nil, false
		}
		// The outgoing connection is given clipboardExitGrace to end on its
		// own before it is killed, and the slot only frees once it has.
		timer := time.NewTimer(2 * clipboardExitGrace)
		select {
		case <-prevDone:
			timer.Stop()
		case <-parent.Done():
			timer.Stop()
			return nil, nil, nil, false
		case <-timer.C:
			return nil, nil, nil, false
		}
	}
}

func (s *Server) sharedClipboard(w http.ResponseWriter, r *http.Request) {
	s.sharedDesktopClipboard(w, r, "")
}

func (s *Server) sharedDesktopClipboard(w http.ResponseWriter, r *http.Request, desktopID string) {
	ctx, cancel, releaseSlot, available := s.acquireClipboardSlot(r.Context(), desktopID)
	if !available {
		http.Error(w, "剪贴板连接暂不可用", http.StatusConflict)
		return
	}
	defer releaseSlot()
	// 以当前后端配套的辅助脚本启动连接，保留 stdin/stdout 传输剪贴板数据。
	cmd, source, err := s.clipboardCommand(ctx, "stream", clipboardFileSelection{DesktopID: desktopID})
	if err != nil {
		http.Error(w, "剪贴板客机配置无效", 502)
		return
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		http.Error(w, "剪贴板连接失败", 502)
		return
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		in.Close()
		http.Error(w, "剪贴板连接失败", 502)
		return
	}
	stopClipboardGently(cmd, in)
	if err = cmd.Start(); err != nil {
		in.Close()
		out.Close()
		http.Error(w, "剪贴板连接失败", 502)
		return
	}
	defer func() { cancel(); in.Close(); out.Close(); _ = cmd.Wait() }()
	ws, err := s.upgrade(w, r)
	if err != nil {
		return
	}
	defer ws.Close()
	ws.SetReadLimit(clipboardWireLimit)
	var writeMu sync.Mutex
	writeGuest := func(payload clipboardPayload) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		timeout := time.AfterFunc(8*time.Second, func() { cancel(); in.Close() })
		defer timeout.Stop()
		return json.NewEncoder(in).Encode(payload)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer ws.Close()
		scanner := bufio.NewScanner(out)
		scanner.Buffer(make([]byte, 64<<10), clipboardWireLimit)
		for scanner.Scan() {
			var payload clipboardPayload
			if json.Unmarshal(scanner.Bytes(), &payload) != nil {
				return
			}
			if payload.Hello != nil {
				hello := payload.Hello
				expectedOS := "linux"
				if source == "guest" {
					expectedOS = "windows"
				}
				if hello.Version != 1 || hello.OS != expectedOS || len(hello.Session) == 0 || len(hello.Session) > 256 {
					return
				}
				s.mu.Lock()
				changed := s.clipboardGuestSession != "" && s.clipboardGuestSession != hello.Session
				s.mu.Unlock()
				if changed {
					s.clearClipboardFiles()
				}
				s.mu.Lock()
				s.clipboardGuestSession = hello.Session
				if hello.FileRelease {
					s.clipboardSelections.setRelease(func(paths []string) { _ = writeGuest(clipboardPayload{Release: paths}) })
				} else {
					s.clipboardSelections.setRelease(nil)
				}
				s.mu.Unlock()
			}
			if payload.Files != nil {
				var paths []string
				if json.Unmarshal(payload.Files, &paths) != nil || len(paths) == 0 || len(paths) > 100 {
					return
				}
				if payload.Source != source && !(source == "cage" && payload.Source == "cage-browser") {
					return
				}
				payload.Files, _ = json.Marshal(s.registerClipboardFiles(paths, payload.Source, desktopID))
				payload.Source = ""
			}
			_ = ws.SetWriteDeadline(time.Now().Add(15 * time.Second))
			if ws.WriteJSON(payload) != nil {
				return
			}
		}
	}()
	defer func() {
		// Read on until SSH ends: the helper's exit, or the kill after
		// clipboardExitGrace, ends its output.
		cancel()
		ws.Close()
		<-done
		s.clearClipboardFiles()
	}()
	for {
		var payload clipboardPayload
		if ws.ReadJSON(&payload) != nil {
			return
		}
		if payload.Release != nil {
			return
		}
		if payload.Files != nil {
			var id string
			if json.Unmarshal(payload.Files, &id) != nil {
				return
			}
			selection := s.clipboardFileSelection(id)
			if len(selection.Paths) == 0 || selection.DesktopID != desktopID {
				return
			}
			payload.Files, _ = json.Marshal(selection.Paths)
		}
		if writeGuest(payload) != nil {
			return
		}
	}
}

func (s *Server) clipboardArchive(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodDelete {
		s.releaseClipboardFiles(r.PathValue("id"))
		jsonReply(w, map[string]bool{"ok": true})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Minute)
	defer cancel()
	if !s.vmRunning() {
		http.Error(w, "请先启动环境", 409)
		return
	}
	if r.Method == "GET" {
		selection, release := s.acquireClipboardFiles(r.PathValue("id"))
		defer release()
		paths := selection.Paths
		if len(paths) == 0 {
			http.Error(w, "剪贴板文件已过期，请重新复制", 404)
			return
		}
		// Export with the copying application's permissions. A URI written by
		// a guest application cannot grant access to root-only files.
		cmd, _, err := s.clipboardCommand(ctx, "export", selection)
		if err != nil {
			http.Error(w, "读取剪贴板文件失败", 502)
			return
		}
		out, err := cmd.StdoutPipe()
		if err != nil || cmd.Start() != nil {
			http.Error(w, "读取剪贴板文件失败", 502)
			return
		}
		defer out.Close()
		w.Header().Set("Content-Type", "application/x-tar")
		w.Header().Set("Trailer", "X-Cage-Clipboard-Status")
		_, copied := io.Copy(w, out)
		if copied != nil {
			cancel()
		}
		finished := cmd.Wait()
		status := "failed"
		if copied == nil && finished == nil {
			status = "ok"
		}
		w.Header().Set("X-Cage-Clipboard-Status", status)
		return
	}
	prepared, err := transfermeta.PrepareArchive(http.MaxBytesReader(w, r.Body, 201<<30), s.transferOptions())
	if err != nil {
		transferMetadataError(w, err)
		return
	}
	defer prepared.Close()
	if prepared.Unclean {
		w.Header().Set("X-Cage-Metadata-Warning", "metadata-may-remain")
	}
	s.mu.Lock()
	session, desktopID := s.clipboardGuestSession, s.clipboardDesktop
	s.mu.Unlock()
	cmd, source, err := s.clipboardCommand(ctx, "import", clipboardFileSelection{Session: session, DesktopID: desktopID})
	if err != nil {
		http.Error(w, "传递剪贴板文件失败", 502)
		return
	}
	cmd.Stdin = prepared.Body
	out, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		http.Error(w, "传递剪贴板文件失败", 502)
		return
	}
	data, err := io.ReadAll(io.LimitReader(out, 65537))
	out.Close()
	finished := cmd.Wait()
	var result struct {
		Paths []string `json:"paths"`
	}
	if err != nil || finished != nil || len(data) > 65536 || json.Unmarshal(data, &result) != nil || len(result.Paths) == 0 {
		http.Error(w, "传递剪贴板文件失败，请核对文件大小和名称", 502)
		return
	}
	jsonReply(w, map[string]string{"files": s.registerClipboardFiles(result.Paths, source, desktopID)})
}

func writeClipboardArchive(output io.Writer, paths []string, options ...transfermeta.Options) error {
	reader, writer := io.Pipe()
	defer reader.Close()
	done := make(chan error, 1)
	go func() {
		err := clipboardfiles.Write(writer, paths)
		_ = writer.CloseWithError(err)
		done <- err
	}()
	err := transfermeta.SanitizeArchive(output, reader, options...)
	_ = reader.CloseWithError(err)
	return errors.Join(err, <-done)
}

func readClipboardArchive(input io.Reader) ([]string, error) {
	return clipboardfiles.Read(input)
}

// A tar EOF only ends the archive, not the guest process. Drain the HTTP body
// before checking the producer's completion trailer or publishing local paths.
func receiveClipboardArchive(response *http.Response, cache clipboardfiles.CacheStore) (clipboardfiles.CachedSelection, error) {
	selection, err := cache.Read(response.Body)
	if err == nil {
		_, err = io.Copy(io.Discard, response.Body)
	}
	if err == nil && response.Trailer.Get("X-Cage-Clipboard-Status") != "ok" {
		err = errors.New("剪贴板文件传递中断，请重新复制")
	}
	if err != nil {
		if selection.ID != "" {
			_ = cache.Release(selection.ID)
		}
		return clipboardfiles.CachedSelection{}, err
	}
	return selection, nil
}

// Native helpers stream bytes directly, keeping host paths out of the WebView.
func ClipboardFilesForConnection(configPath, connectionID, operation string, args []string) (map[string]any, error) {
	cache, err := clipboardfiles.UserCacheStore()
	if err != nil {
		return nil, err
	}
	if operation == "cache" && len(args) == 1 {
		var request clipboardfiles.CacheRequest
		if json.Unmarshal([]byte(args[0]), &request) != nil {
			return nil, errors.New("剪贴板缓存请求无效")
		}
		return cache.Control(request)
	}
	client, err := connectController(filepath.Dir(configPath))
	if err != nil {
		return nil, err
	}
	defer client.close()
	entry, _ := url.Parse(client.launch.URL)
	status, err := client.call("POST", "/api/session", map[string]string{"token": entry.Fragment}, nil)
	if err != nil || status != http.StatusOK {
		return nil, errors.New("无法连接剪贴板会话")
	}
	if _, err = client.bindConnection(connectionID); err != nil {
		return nil, err
	}
	client.client.Timeout = 30 * time.Minute
	path := client.origin + "/api/clipboard/files"
	var body io.Reader
	method := "POST"
	if (operation == "receive" || operation == "release") && len(args) == 1 && browserFileID.MatchString(args[0]) {
		path += "/" + args[0]
		method = "GET"
		if operation == "release" {
			method = http.MethodDelete
			client.client.Timeout = 5 * time.Second
		}
	} else if operation == "send" {
		var settings struct {
			Allow bool `json:"transfer_allow_unclean"`
		}
		code, err := client.call("GET", "/api/settings", nil, &settings)
		if err != nil || code != http.StatusOK {
			return nil, errors.New("无法确认文件元数据传递设置")
		}
		reader, writer := io.Pipe()
		defer reader.Close()
		body = reader
		go func() {
			writer.CloseWithError(writeClipboardArchive(writer, args, transfermeta.Options{AllowUnclean: settings.Allow}))
		}()
	} else {
		return nil, errors.New("剪贴板文件操作无效")
	}
	request, err := http.NewRequest(method, path, body)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Origin", client.origin)
	request.Header.Set("Content-Type", "application/x-tar")
	response, err := client.client.Do(request)
	if err != nil {
		return nil, errors.New("剪贴板文件传递中断，请重新复制")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, errors.New("剪贴板文件传递失败，请重新复制")
	}
	if method == "GET" {
		selection, err := receiveClipboardArchive(response, cache)
		if err != nil {
			return nil, err
		}
		return map[string]any{"paths": selection.Paths, "cache_id": selection.ID}, nil
	}
	var result map[string]any
	err = json.NewDecoder(io.LimitReader(response.Body, 65537)).Decode(&result)
	return result, err
}
