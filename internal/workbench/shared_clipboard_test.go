package workbench

import (
	"archive/tar"
	"bytes"
	"compress/zlib"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/clipboardfiles"
	"github.com/gorilla/websocket"
)

func TestLinuxClipboardCommandFitsWindowsProcessLimit(t *testing.T) {
	server := testServer(t)
	command, _, err := server.clipboardCommand(t.Context(), "stream", clipboardFileSelection{})
	if err != nil {
		t.Fatal(err)
	}
	// 给 SSH 路径、选项和 Windows 参数转义留足空间，防止脚本增长后重现启动失败。
	if len(strings.Join(command.Args, " ")) > 24<<10 {
		t.Fatal("Linux 客机剪贴板命令过长，可能超过 Windows 进程限制")
	}

	// 校验实际命令里的载荷，确保运行的是随当前后端发布的完整脚本。
	if len(command.Args) < 2 {
		t.Fatal("剪贴板启动命令缺少载荷")
	}
	fields := strings.Fields(command.Args[len(command.Args)-1])
	if len(fields) == 0 {
		t.Fatal("剪贴板启动命令缺少载荷")
	}
	compressed, err := base64.StdEncoding.DecodeString(fields[len(fields)-1])
	if err != nil {
		t.Fatal(err)
	}
	reader, err := zlib.NewReader(bytes.NewReader(compressed))
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	script, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if string(script) != cage.SharedClipboardHelper {
		t.Fatal("剪贴板脚本在压缩传输中发生变化")
	}
}

func TestDesktopClipboardCommandIsScopedAndValidatesID(t *testing.T) {
	s := testServer(t)
	id := strings.Repeat("a", 24)
	cmd, _, err := s.clipboardCommand(t.Context(), "stream", clipboardFileSelection{DesktopID: id})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(cmd.Args[len(cmd.Args)-1], " --desktop "+id) {
		t.Fatal("desktop clipboard did not select the requested instance")
	}
	importCmd, _, err := s.clipboardCommand(t.Context(), "import", clipboardFileSelection{Session: "sess-1", DesktopID: id})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(importCmd.Args[len(importCmd.Args)-1], " --import --session sess-1 --desktop "+id) {
		t.Fatalf("desktop clipboard import missing scoped flags: %s", importCmd.Args[len(importCmd.Args)-1])
	}
	exportCmd, _, err := s.clipboardCommand(t.Context(), "export", clipboardFileSelection{User: "cage", Paths: []string{"/tmp/a.txt"}, DesktopID: id})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(exportCmd.Args[len(exportCmd.Args)-1], " --export-user cage --paths-stdin --desktop "+id) {
		t.Fatalf("desktop clipboard export missing scoped flags: %s", exportCmd.Args[len(exportCmd.Args)-1])
	}
	for _, invalid := range []string{"default", "../other", id + ";echo bad"} {
		for _, op := range []string{"stream", "import", "export"} {
			if _, _, err := s.clipboardCommand(t.Context(), op, clipboardFileSelection{User: "cage", DesktopID: invalid}); err == nil {
				t.Fatalf("accepted invalid instance %q for %s", invalid, op)
			}
		}
	}
	// File selections are scoped by DesktopID so identical paths in separate PrivateTmp namespaces do not collide.
	defaultSel := s.registerClipboardFiles([]string{"/tmp/shared.txt"}, "cage")
	desktopSel := s.registerClipboardFiles([]string{"/tmp/shared.txt"}, "cage", id)
	if defaultSel == desktopSel {
		t.Fatal("file selection collided across default and isolated desktop instances")
	}
	if got := s.clipboardFileSelection(desktopSel); got.DesktopID != id {
		t.Fatalf("desktop file selection lost DesktopID: %+v", got)
	}
}

func TestClipboardSlotHandoffAcrossDesktopTargets(t *testing.T) {
	s := testServer(t)
	s.ready = true
	ctx1, _, release1, ok := s.acquireClipboardSlot(t.Context(), "")
	if !ok {
		t.Fatal("expected initial default clipboard slot")
	}
	// Duplicate connection for the same target is rejected with conflict.
	if _, _, _, dup := s.acquireClipboardSlot(t.Context(), ""); dup {
		t.Fatal("duplicate default clipboard slot should be rejected")
	}
	// Switching to an account Desktop supersedes the outgoing default slot,
	// once the outgoing connection has finished closing.
	id := strings.Repeat("a", 24)
	var closed atomic.Bool
	go func() {
		<-ctx1.Done()
		time.Sleep(200 * time.Millisecond)
		closed.Store(true)
		release1()
	}()
	ctx2, _, release2, ok := s.acquireClipboardSlot(t.Context(), id)
	if !ok {
		t.Fatal("expected account desktop clipboard slot to supersede default slot")
	}
	defer release2()
	if !closed.Load() {
		t.Fatal("the new connection got the slot before the outgoing one had closed")
	}
	if ctx2.Err() != nil {
		t.Fatalf("new slot context cancelled unexpectedly: %v", ctx2.Err())
	}
}

// An ended clipboard connection closes the helper's stdin and lets it
// finish, so SSH closes its guest connection itself; only a helper that
// does not exit is killed, after the grace period.
func TestClipboardStopLetsTheHelperExitBeforeKilling(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX shell as the helper")
	}
	start := func(script string) (*exec.Cmd, func()) {
		ctx, cancel := context.WithCancel(t.Context())
		cmd := exec.CommandContext(ctx, "/bin/sh", "-c", script)
		in, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		stopClipboardGently(cmd, in)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		return cmd, cancel
	}
	marker := filepath.Join(t.TempDir(), "finished")
	// Like the helper: wait for stdin's EOF, then take a moment to clean up.
	cmd, cancel := start("cat >/dev/null; sleep 0.3; echo done >" + marker)
	cancel()
	_ = cmd.Wait()
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("the helper was stopped before it finished on its own: %v", err)
	}
	if !cmd.ProcessState.Exited() || cmd.ProcessState.ExitCode() != 0 {
		t.Fatalf("the helper did not exit on its own: %v", cmd.ProcessState)
	}

	// A helper that ignores the EOF still ends, killed after the grace period.
	cmd, cancel = start("exec sleep 30")
	began := time.Now()
	cancel()
	_ = cmd.Wait()
	if elapsed := time.Since(began); elapsed < clipboardExitGrace || elapsed > clipboardExitGrace+3*time.Second {
		t.Fatalf("a helper ignoring EOF ended after %v, want about %v", elapsed, clipboardExitGrace)
	}
	if cmd.ProcessState.Exited() {
		t.Fatalf("a helper ignoring EOF exited on its own: %v", cmd.ProcessState)
	}
}

func TestClipboardFileReleaseWaitsForArchiveReader(t *testing.T) {
	s := testServer(t)
	var released [][]string
	s.clipboardSelections.setRelease(func(paths []string) { released = append(released, append([]string(nil), paths...)) })
	id := s.registerClipboardFiles([]string{"/created/fixture"}, "guest")
	selection, finish := s.acquireClipboardFiles(id)
	if len(selection.Paths) != 1 {
		t.Fatal("selection was not acquired")
	}
	s.releaseClipboardFiles(id)
	if len(s.clipboardFileSelection(id).Paths) != 0 || len(released) != 0 {
		t.Fatal("retirement interrupted an existing reader")
	}
	finish()
	if len(released) != 1 || released[0][0] != "/created/fixture" {
		t.Fatal("last reader did not release the guest copy")
	}
	s.releaseClipboardFiles(id)
	if len(released) != 1 {
		t.Fatal("selection was released twice")
	}
}

func TestClipboardFileReleaseSupportsLegacyAgents(t *testing.T) {
	s := testServer(t)
	id := s.registerClipboardFiles([]string{"/legacy/fixture"}, "guest")
	s.releaseClipboardFiles(id)
	if len(s.clipboardFileSelection(id).Paths) != 0 {
		t.Fatal("legacy selection reference remained")
	}
}

func TestClipboardReceiveRequiresProducerCompletion(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "content")
	if err := os.WriteFile(path, []byte("complete bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	if err := writeClipboardArchive(&archive, []string{path}); err != nil {
		t.Fatal(err)
	}
	for _, status := range []string{"ok", "failed", ""} {
		t.Run(status, func(t *testing.T) {
			temp := t.TempDir()
			t.Setenv("TMPDIR", temp)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Trailer", "X-Cage-Clipboard-Status")
				_, _ = w.Write(archive.Bytes())
				w.Header().Set("X-Cage-Clipboard-Status", status)
			}))
			defer server.Close()
			response, err := server.Client().Get(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			cache := clipboardfiles.CacheStore{Directory: filepath.Join(t.TempDir(), "records")}
			selection, err := receiveClipboardArchive(response, cache)
			paths := selection.Paths
			if status == "ok" {
				if err != nil || len(paths) != 1 {
					t.Fatalf("completed transfer failed: %v", err)
				}
				defer cache.Release(selection.ID)
				data, _ := os.ReadFile(paths[0])
				if string(data) != "complete bytes" {
					t.Fatal("file content changed")
				}
			} else {
				if err == nil || len(paths) != 0 {
					t.Fatal("failed guest published paths")
				}
				entries, _ := os.ReadDir(temp)
				if len(entries) != 0 {
					t.Fatal("failed transfer retained temporary files")
				}
			}
		})
	}
	// Losing the connection before all file bytes arrive must not create a file.
	response := &http.Response{Body: io.NopCloser(bytes.NewReader(archive.Bytes()[:520])), Trailer: http.Header{"X-Cage-Clipboard-Status": {"ok"}}}
	cache := clipboardfiles.CacheStore{Directory: filepath.Join(t.TempDir(), "records")}
	if selection, err := receiveClipboardArchive(response, cache); err == nil || len(selection.Paths) != 0 {
		t.Fatal("truncated archive succeeded")
	}
}

func TestSharedClipboardArchivePreservesFilesFoldersAndBytes(t *testing.T) {
	root := t.TempDir()
	folder := filepath.Join(root, "资料")
	if err := os.MkdirAll(filepath.Join(folder, "empty"), 0700); err != nil {
		t.Fatal(err)
	}
	data := []byte{0, 0xff, 0x80, '\n'}
	if err := os.WriteFile(filepath.Join(folder, "中文.bin"), data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "blank.txt"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	var wire bytes.Buffer
	if err := writeClipboardArchive(&wire, []string{folder, filepath.Join(root, "blank.txt")}); err != nil {
		t.Fatal(err)
	}
	paths, err := readClipboardArchive(&wire)
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(filepath.Dir(paths[0]))
	actual, err := os.ReadFile(filepath.Join(paths[0], "中文.bin"))
	if err != nil || !bytes.Equal(actual, data) {
		t.Fatalf("binary changed: %v", err)
	}
	if info, err := os.Stat(filepath.Join(paths[0], "empty")); err != nil || !info.IsDir() {
		t.Fatal("empty folder lost")
	}
	if info, err := os.Stat(paths[1]); err != nil || info.Size() != 0 {
		t.Fatal("empty file lost")
	}
}

func TestSharedClipboardRequiresSessionAndUnlockedAccount(t *testing.T) {
	s := testServer(t)
	for _, endpoint := range []string{"/api/clipboard", "/api/clipboard/files", "/api/clipboard/files/10000000-2222-4333-8444-123456789abc"} {
		method := "GET"
		if endpoint == "/api/clipboard/files" {
			method = "POST"
		}
		if response := request(s, method, endpoint, s.origin, "", false); response.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated %s: %d", endpoint, response.Code)
		}
	}
	s.account.lock()
	if response := request(s, "GET", "/api/clipboard", s.origin, "", true); response.Code != http.StatusLocked {
		t.Fatalf("locked clipboard: %d", response.Code)
	}
}

// Opt-in integration: uses disposable real X11 displays in the supplied QA VM.
func TestSharedClipboardGuestWebSocketAndFileStream(t *testing.T) {
	config := os.Getenv("CAGE_CLIPBOARD_QA_SSH_CONFIG")
	if config == "" {
		t.Skip("isolated clipboard guest not configured")
	}
	s := testServer(t)
	s.ready = true
	if err := os.MkdirAll(s.instanceDir(), 0700); err != nil {
		t.Fatal(err)
	}
	ssh, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	// Replace only the QA Host selector; all credentials remain in its file.
	lines := strings.Split(string(ssh), "\n")
	for index, line := range lines {
		if strings.HasPrefix(line, "Host ") {
			lines[index] = "Host *"
		}
	}
	if err := os.WriteFile(filepath.Join(s.instanceDir(), "ssh.config"), []byte(strings.Join(lines, "\n")), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.instanceDir(), "cage-running.json"), []byte(fmt.Sprintf(`{"pid":%d}`, os.Getpid())), 0600); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(s.handler())
	defer server.Close()
	s.origin = server.URL
	headers := http.Header{"Origin": {s.origin}, "Cookie": {s.cookieName() + "=" + s.session}}
	ws, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http")+"/api/clipboard", headers)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	_ = ws.SetReadDeadline(time.Now().Add(12 * time.Second))
	if err := ws.WriteJSON(map[string]any{"text": "production wire 中文🙂", "serial": 1}); err != nil {
		t.Fatal(err)
	}
	for {
		var event map[string]any
		if err := ws.ReadJSON(&event); err != nil {
			t.Fatal(err)
		}
		if event["ack"] == float64(1) {
			break
		}
	}
	root := t.TempDir()
	folder := filepath.Join(root, "复制目录")
	if err := os.Mkdir(folder, 0700); err != nil {
		t.Fatal(err)
	}
	data := []byte{0, 255, 128, 1, 2, 3}
	if err := os.WriteFile(filepath.Join(folder, "binary.bin"), data, 0600); err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	if err := writeClipboardArchive(&archive, []string{folder}); err != nil {
		t.Fatal(err)
	}
	request, _ := http.NewRequest("POST", s.origin+"/api/clipboard/files", &archive)
	request.Header = headers.Clone()
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	var uploaded struct {
		Files string `json:"files"`
	}
	decodeErr := json.NewDecoder(response.Body).Decode(&uploaded)
	response.Body.Close()
	if response.StatusCode != 200 || decodeErr != nil || uploaded.Files == "" {
		t.Fatalf("file upload: %d %v", response.StatusCode, decodeErr)
	}
	if err := ws.WriteJSON(map[string]any{"files": uploaded.Files, "serial": 2}); err != nil {
		t.Fatal(err)
	}
	for {
		var event map[string]any
		if err := ws.ReadJSON(&event); err != nil {
			t.Fatal(err)
		}
		if event["ack"] == float64(2) {
			break
		}
	}
	request, _ = http.NewRequest("GET", s.origin+"/api/clipboard/files/"+uploaded.Files, nil)
	request.Header = headers.Clone()
	response, err = server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	paths, err := readClipboardArchive(response.Body)
	response.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(filepath.Dir(paths[0]))
	actual, err := os.ReadFile(filepath.Join(paths[0], "binary.bin"))
	if err != nil || !bytes.Equal(actual, data) {
		t.Fatal("real guest stream changed file bytes")
	}
}

func TestSharedClipboardArchiveRejectsTraversalAndLinks(t *testing.T) {
	for _, header := range []tar.Header{
		{Name: "../escape", Typeflag: tar.TypeReg}, {Name: "/absolute", Typeflag: tar.TypeReg},
		{Name: "folder/../escape", Typeflag: tar.TypeReg}, {Name: "file:stream", Typeflag: tar.TypeReg},
		{Name: "link", Typeflag: tar.TypeSymlink, Linkname: "/secret"}, {Name: "hard", Typeflag: tar.TypeLink, Linkname: "other"},
		{Name: "large", Typeflag: tar.TypeReg, Size: browserFileLimit + 1},
	} {
		t.Run(header.Name, func(t *testing.T) {
			var wire bytes.Buffer
			writer := tar.NewWriter(&wire)
			if err := writer.WriteHeader(&header); err != nil {
				t.Fatal(err)
			}
			_ = writer.Close()
			if _, err := readClipboardArchive(&wire); err == nil {
				t.Fatal("invalid archive accepted")
			}
		})
	}
}

func TestSharedClipboardArchiveRejectsSelectedSymlinks(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "source"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "source"), filepath.Join(root, "link")); err != nil {
		t.Skip(err)
	}
	var wire bytes.Buffer
	if err := writeClipboardArchive(&wire, []string{filepath.Join(root, "link")}); err == nil {
		t.Fatal("selected symlink accepted")
	}
}

// The selections need no Server.
func TestClipboardSelectionsKeepOneReferencePerCopyAndReleaseOnce(t *testing.T) {
	var selections clipboardSelections
	var released [][]string
	selections.setRelease(func(paths []string) { released = append(released, paths) })

	first := selections.register([]string{"/a", "/b"}, "guest", "")
	if again := selections.register([]string{"/a", "/b"}, "guest", ""); again != first {
		t.Fatal("the same copy got a second reference")
	}
	if other := selections.register([]string{"/a", "/b"}, "guest", "desktop-1"); other == first {
		t.Fatal("another desktop shares the reference")
	}
	// A reader keeps a retired selection alive; the guest hears once.
	_, done := selections.acquire(first)
	selections.retire(first)
	if len(selections.selection(first).Paths) != 0 || len(released) != 0 {
		t.Fatal("retiring interrupted a reader or released early")
	}
	done()
	selections.retire(first)
	if len(released) != 1 || len(released[0]) != 2 {
		t.Fatalf("released = %v", released)
	}
	// Later selections are told the way that is current when they are made.
	selections.setRelease(nil)
	silent := selections.register([]string{"/c"}, "guest", "")
	selections.clear()
	if len(released) != 2 || len(selections.selection(silent).Paths) != 0 {
		t.Fatalf("clear: released = %v", released)
	}
}
