package workbench

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestDesktopFilePathsStayInProjectGrants(t *testing.T) {
	project := t.TempDir()
	file := filepath.Join(project, "中文 Word #+%.docx")
	if err := os.WriteFile(file, []byte("document"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{file, project} {
		got, err := resolveProjectFilePath(guestPath(path), []string{project})
		want, _ := filepath.EvalSymlinks(path)
		if err != nil || got != want {
			t.Fatalf("project file did not map: %q %v", got, err)
		}
	}
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{outside, project + "-sibling/secret.txt", guestPath(project) + "/../secret", "file:///etc/passwd", "relative", guestPath(file) + "\x00", guestPath(project) + "/missing"} {
		if got, err := resolveProjectFilePath(path, []string{project}); err == nil {
			t.Fatalf("ungranted path accepted: %q -> %q", path, got)
		}
	}
	link := filepath.Join(project, "outside-link")
	if err := os.Symlink(filepath.Dir(outside), link); err != nil {
		t.Skip("symlink unavailable: " + err.Error())
	}
	if _, err := resolveProjectFilePath(guestPath(filepath.Join(link, "secret.txt")), []string{project}); err == nil {
		t.Fatal("host-side symlink escaped project")
	}
}

func TestProjectFileOpenNeverExecutesRegularFile(t *testing.T) {
	project := t.TempDir()
	script := filepath.Join(project, "run-me.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ntouch /tmp/cage-open-pwned\n"), 0600); err != nil {
		t.Fatal(err)
	}
	subdir := filepath.Join(project, "subdir")
	if err := os.Mkdir(subdir, 0700); err != nil {
		t.Fatal(err)
	}

	// A guest requesting action=open must be downgraded to reveal for any
	// regular file in a shared project, because the guest can write scripts
	// there and the desktop UI executes opens without user confirmation.
	target, action, err := safeOpenTarget(script)
	if err != nil || target != script || action != "reveal" {
		t.Fatalf("project script must be revealed, not opened: target=%q action=%q err=%v", target, action, err)
	}
	if target, action, err = safeOpenTarget(subdir); err != nil || target != subdir || action != "open" {
		t.Fatalf("project directory should still open: target=%q action=%q err=%v", target, action, err)
	}
}

func TestGuestOpenProjectBranchForcesReveal(t *testing.T) {
	s := testServer(t)
	// macOS /var is a symlink to /private/var; resolution returns the real
	// path, so compare against the resolved root.
	project, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(project, "run.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\n"), 0600); err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(project, "notes")
	if err := os.Mkdir(folder, 0700); err != nil {
		t.Fatal(err)
	}

	// A guest asking to open a regular file in a shared project is downgraded.
	target, action, err := s.resolveGuestOpenAction(guestPath(script), "open", "", false, []string{project})
	if err != nil || target != script || action != "reveal" {
		t.Fatalf("project script: target=%q action=%q err=%v", target, action, err)
	}
	// A real directory can still be opened.
	target, action, err = s.resolveGuestOpenAction(guestPath(folder), "open", "", false, []string{project})
	if err != nil || target != folder || action != "open" {
		t.Fatalf("project folder: target=%q action=%q err=%v", target, action, err)
	}
}

func TestHostOpenActionRejectsSwapAndMacBundle(t *testing.T) {
	project := t.TempDir()
	folder := filepath.Join(project, "safe")
	if err := os.Mkdir(folder, 0700); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(project, "evil.command")
	if err := os.WriteFile(script, []byte("#!/bin/sh\n"), 0700); err != nil {
		t.Fatal(err)
	}

	// The controller classified the path as a directory, then the guest
	// replaced it with a symlink to an executable before the host opened it.
	swap := filepath.Join(project, "swap")
	if err := os.Symlink(script, swap); err != nil {
		t.Skip("symlink unavailable: " + err.Error())
	}
	if _, err := hostOpenAction(swap, "open", "windows"); err == nil {
		t.Fatal("symlink substituted for a directory was accepted")
	}
	if _, err := hostOpenAction(script, "open", "windows"); err == nil {
		t.Fatal("regular file substituted for a directory was accepted")
	}
	if action, err := hostOpenAction(folder, "open", "windows"); err != nil || action != "open" {
		t.Fatalf("real directory must open on Windows: action=%q err=%v", action, err)
	}

	// macOS bundles are directories that /usr/bin/open would execute.
	bundle := filepath.Join(project, "Evil.app")
	if err := os.Mkdir(bundle, 0700); err != nil {
		t.Fatal(err)
	}
	if action, err := hostOpenAction(bundle, "open", "darwin"); err != nil || action != "reveal" {
		t.Fatalf("macOS bundle must be revealed: action=%q err=%v", action, err)
	}
	if action, err := hostOpenAction(folder, "open", "darwin"); err != nil || action != "open" {
		t.Fatalf("plain macOS folder should open: action=%q err=%v", action, err)
	}
	if action, err := hostOpenAction(script, "reveal", "darwin"); err != nil || action != "reveal" {
		t.Fatalf("reveal must remain available: action=%q err=%v", action, err)
	}
}

func TestDownloadPanelOpensRegularFile(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "report.pdf")
	if err := os.WriteFile(file, []byte("pdf"), 0600); err != nil {
		t.Fatal(err)
	}

	// The download panel's own button opens a saved regular file. This path
	// must not inherit the guest-path rule that forces reveal.
	if err := savedDownloadOpenTarget(file, "open"); err != nil {
		t.Fatalf("download panel could not open its regular file: %v", err)
	}
	if err := savedDownloadOpenTarget(file, "reveal"); err != nil {
		t.Fatalf("download panel could not reveal its regular file: %v", err)
	}
	if _, err := hostOpenAction(file, "open", "darwin"); err == nil {
		t.Fatal("guest path must still reject opening a regular file")
	}
	if err := savedDownloadOpenTarget(file, "invalid"); err == nil {
		t.Fatal("invalid action accepted")
	}
	missing := filepath.Join(dir, "missing.pdf")
	if err := savedDownloadOpenTarget(missing, "open"); err == nil {
		t.Fatal("missing file accepted")
	}
}

func TestDesktopFileOpenCommandsPreservePaths(t *testing.T) {
	path := "/tmp/项目/Word #+%; $(touch unsafe).docx"
	for _, tc := range []struct {
		platform  string
		directory bool
		want      []string
	}{
		{"darwin", false, []string{"/usr/bin/open", "--", path}},
		{"windows", false, []string{"rundll32.exe", "url.dll,FileProtocolHandler", path}},
		{"windows", true, []string{"explorer.exe", path}},
		{"linux", false, []string{"gio", "open", path}},
	} {
		got := hostOpenCommand(context.Background(), tc.platform, path, tc.directory).Args
		if !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("%s: %#v", tc.platform, got)
		}
	}
}

func TestDesktopFileOpenAdmissionRejectsUntrustedRequests(t *testing.T) {
	s := testServer(t)
	s.ready = true
	path := "/api/input/files/desktop/open"
	body := `{"id":"` + testBrowserFileID + `","stage":"claim"}`
	for _, tc := range []struct {
		origin string
		auth   bool
		body   string
		code   int
	}{
		{s.origin, false, body, 401},
		{"https://untrusted.example", true, body, 403},
		{s.origin, true, `{"id":"../host-path","stage":"claim"}`, 400},
		{s.origin, true, `{"id":"` + testBrowserFileID + `","stage":"open","path":"/etc/passwd"}`, 400},
	} {
		w := request(s, "POST", path, tc.origin, tc.body, tc.auth)
		if w.Code != tc.code {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	s.account.lock()
	if w := request(s, "POST", path, s.origin, body, true); w.Code != 423 {
		t.Fatal("locked file operation accepted", w.Code)
	}
}

func TestDesktopFileErrorsReachNativeCaller(t *testing.T) {
	origin := ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Origin") != origin || r.Header.Get(connectionHeader) != "connection-one" {
			t.Error("missing file operation origin or connection binding")
		}
		http.Error(w, "只能打开 Cage 项目目录中的文件和文件夹", 400)
	}))
	defer server.Close()
	origin = server.URL
	client := &controllerClient{origin: server.URL, client: server.Client()}
	client.client.Transport = connectionTransport{base: http.DefaultTransport, id: "connection-one"}
	err := desktopOpenCall(client, map[string]string{"id": testBrowserFileID, "stage": "claim"}, nil)
	if err == nil || err.Error() != "只能打开 Cage 项目目录中的文件和文件夹" {
		t.Fatal("native caller lost useful error", err)
	}
}

func TestDesktopFileNativeReveal(t *testing.T) {
	if os.Getenv("CAGE_TEST_NATIVE_REVEAL") != "1" {
		t.Skip("explicit desktop integration test")
	}
	project := t.TempDir()
	file := filepath.Join(project, "Cage 生成的 Word 测试.docx")
	if fixture := os.Getenv("CAGE_TEST_NATIVE_REVEAL_PATH"); fixture != "" {
		file, project = fixture, filepath.Dir(fixture)
	} else {
		if err := os.WriteFile(file, []byte("reveal fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	resolved, err := resolveProjectFilePath(guestPath(file), []string{project})
	if err != nil {
		t.Fatal(err)
	}
	if err = openHostFile(resolved, "reveal"); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("CAGE_TEST_NATIVE_OPEN") == "1" {
		if err = openHostFile(resolved, "open"); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDesktopFileOpenResolvesDownloadsAndForcesReveal(t *testing.T) {
	s := testServer(t)
	s.ready = true

	if err := os.MkdirAll(filepath.Join(s.environmentDir(), "Downloads"), 0700); err != nil {
		t.Fatal(err)
	}
	envDir := s.environmentDir()
	downloadsDir := filepath.Join(envDir, "Downloads")
	staged := filepath.Join(downloadsDir, "汇报 PPT #1.pptx")
	if err := os.WriteFile(staged, []byte("pptx-staged"), 0600); err != nil {
		t.Fatal(err)
	}
	wantStaged, err := filepath.EvalSymlinks(staged)
	if err != nil {
		t.Fatal(err)
	}
	wantDownloadsDir, err := filepath.EvalSymlinks(downloadsDir)
	if err != nil {
		t.Fatal(err)
	}

	// Direct path inside environmentDir/Downloads (e.g. older guest without download_id)
	// resolves cleanly even though environmentDir is not in projectPaths(), and always forces reveal.
	resolved, matched, err := resolveDownloadDirFilePath(guestPath(staged), envDir)
	if err != nil || !matched || resolved != wantStaged {
		t.Fatalf("download dir file resolution failed: resolved=%q matched=%v err=%v", resolved, matched, err)
	}
	target, action, err := safeOpenTarget(resolved)
	if err != nil || target != wantStaged || action != "reveal" {
		t.Fatalf("download file must force reveal: target=%q action=%q err=%v", target, action, err)
	}

	// Opening the Downloads directory itself is allowed and opens the folder.
	resolved, matched, err = resolveDownloadDirFilePath(guestPath(downloadsDir), envDir)
	if err != nil || !matched || resolved != wantDownloadsDir {
		t.Fatalf("downloads dir resolution failed: resolved=%q matched=%v err=%v", resolved, matched, err)
	}
	target, action, err = safeOpenTarget(resolved)
	if err != nil || target != wantDownloadsDir || action != "open" {
		t.Fatalf("downloads dir must open folder: target=%q action=%q err=%v", target, action, err)
	}

	// Traversal and symlinks out of Downloads must be rejected.
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, matched, err := resolveDownloadDirFilePath(guestPath(downloadsDir)+"/../secret.txt", envDir); matched || err != nil {
		t.Fatalf("traversal unexpectedly matched Downloads: matched=%v err=%v", matched, err)
	}
	escapeLink := filepath.Join(downloadsDir, "escape.txt")
	if err := os.Symlink(outside, escapeLink); err == nil {
		if got, matched, err := resolveDownloadDirFilePath(guestPath(escapeLink), envDir); !matched || err == nil {
			t.Fatalf("symlink escaped Downloads: got=%q matched=%v err=%v", got, matched, err)
		}
	}

	// A fresh export has no local receipt until a downloads poll or Save As.
	target, action, err = s.resolveDesktopDownloadOpen(testBrowserFileID, guestPath(staged), false)
	if err != nil || action != "reveal" || target != wantStaged {
		t.Fatalf("unpolled download: %q %q %v", target, action, err)
	}

	// A SavedDownload receipt (e.g. saved via host Save As into user's Downloads folder,
	// outside both projects and environmentDir) resolves directly to the user's saved file.
	userDownloads, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	savedFile := filepath.Join(userDownloads, "季度汇报.pptx")
	if err := os.WriteFile(savedFile, []byte("pptx-saved"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := rememberDownload(s.profile, SavedDownload{ID: testBrowserFileID, Name: "季度汇报.pptx", Path: savedFile}, false); err != nil {
		t.Fatal(err)
	}
	target, action, err = s.resolveDesktopDownloadOpen(testBrowserFileID, guestPath(staged), false)
	if err != nil || target != savedFile || action != "reveal" {
		t.Fatalf("saved download did not resolve to user Save As target: target=%q action=%q err=%v", target, action, err)
	}
	// Even directory reveal highlights the saved file while it exists.
	target, action, err = s.resolveDesktopDownloadOpen(testBrowserFileID, guestPath(downloadsDir), true)
	if err != nil || target != savedFile || action != "reveal" {
		t.Fatalf("directory reveal did not highlight saved download: target=%q action=%q err=%v", target, action, err)
	}

	// If the Save As copy is removed: directory=true opens its parent folder; directory=false falls back to staged copy.
	if err := os.Remove(savedFile); err != nil {
		t.Fatal(err)
	}
	target, action, err = s.resolveDesktopDownloadOpen(testBrowserFileID, guestPath(downloadsDir), true)
	if err != nil || target != userDownloads || action != "open" {
		t.Fatalf("missing saved file with directory=true did not open parent folder: target=%q action=%q err=%v", target, action, err)
	}
	target, action, err = s.resolveDesktopDownloadOpen(testBrowserFileID, guestPath(staged), false)
	if err != nil || target != wantStaged || action != "reveal" {
		t.Fatalf("missing saved file did not fall back to staged copy: target=%q action=%q err=%v", target, action, err)
	}

	// Invalid download ID is rejected.
	if _, _, err := s.resolveDesktopDownloadOpen("../bad", guestPath(staged), false); err == nil {
		t.Fatal("invalid download_id accepted")
	}
}
