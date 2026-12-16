package cage

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func parallelToolFixture(t *testing.T, server *httptest.Server) (string, []string) {
	t.Helper()
	for _, name := range []string{"curl", "python3", "bash", "shasum"} {
		if _, err := exec.LookPath(name); err != nil {
			t.Skip(name + " unavailable")
		}
	}
	dir := t.TempDir()
	ca := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sha256sum"), []byte("#!/bin/sh\nexec shasum -a 256 \"$@\"\n"), 0755); err != nil {
		t.Fatal(err)
	}
	return dir, append(os.Environ(), "HOME="+dir, "PATH="+dir+":"+os.Getenv("PATH"), "CURL_CA_BUNDLE="+ca, "NO_PROXY=127.0.0.1", "no_proxy=127.0.0.1", "CAGE_SETUP_PROGRESS=1")
}

func toolFixtureBytes() []byte {
	data := make([]byte, 8<<20+137)
	for i := range data {
		data[i] = byte((i/8191 + i) % 251)
	}
	return data
}

func TestToolParallelDownloadFallbackAndHash(t *testing.T) {
	skipGuestScriptOnWindows(t)
	data := toolFixtureBytes()
	for _, mode := range []string{"parallel", "ignored", "wrong-range", "corrupt"} {
		t.Run(mode, func(t *testing.T) {
			var active, peak, bounded, gets atomic.Int32
			ready := make(chan struct{})
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/release" {
					http.Redirect(w, r, "/asset", http.StatusFound)
					return
				}
				if r.Method == http.MethodHead {
					w.Header().Set("Content-Length", fmt.Sprint(len(data)))
					return
				}
				gets.Add(1)
				head := r.Header.Get("Range")
				if head != "" && !strings.HasSuffix(head, "-") {
					now := active.Add(1)
					defer active.Add(-1)
					for old := peak.Load(); now > old && !peak.CompareAndSwap(old, now); old = peak.Load() {
					}
					if bounded.Add(1) == 4 {
						close(ready)
					}
					// Hold every range until all four are open at once. A downloader
					// that is not concurrent never gets here and fails on peak below,
					// without a wall-clock window that a loaded host can miss.
					select {
					case <-ready:
					case <-r.Context().Done():
						return
					}
					if mode == "ignored" {
						r.Header.Del("Range")
					}
					if mode == "wrong-range" {
						w.Header().Set("Content-Range", "bytes 0-1/2")
						w.WriteHeader(206)
						io.WriteString(w, "xx")
						return
					}
				}
				body := data
				if mode == "corrupt" {
					body = bytes.Repeat([]byte{'x'}, len(data))
				}
				http.ServeContent(w, r, "package", time.Time{}, bytes.NewReader(body))
			}))
			defer server.Close()
			dir, env := parallelToolFixture(t, server)
			hash := fmt.Sprintf("%x", sha256.Sum256(data))
			script := "set -euo pipefail\n" + ToolInstallPrelude() + `cage_download_tool "$DOWNLOAD_URL" "$DOWNLOAD_HASH" "$HOME/package"
cage_download_tool "$DOWNLOAD_URL" "$DOWNLOAD_HASH" "$HOME/package"`
			command := exec.CommandContext(t.Context(), "bash", "-c", script)
			command.Env = append(env, "DOWNLOAD_URL="+server.URL+"/release", "DOWNLOAD_HASH="+hash)
			output, err := command.CombinedOutput()
			if mode == "corrupt" {
				if err == nil || !strings.Contains(string(output), "checksum mismatch") {
					t.Fatalf("bad hash accepted: %v %s", err, output)
				}
				if _, err := os.Stat(filepath.Join(dir, "package")); !os.IsNotExist(err) {
					t.Fatal("corrupt package published")
				}
			} else {
				if err != nil {
					t.Fatalf("%v %s", err, output)
				}
				got, err := os.ReadFile(filepath.Join(dir, "package"))
				if err != nil || !bytes.Equal(got, data) {
					t.Fatalf("incorrect bytes %v", err)
				}
				if mode == "parallel" && gets.Load() != 4 {
					t.Fatalf("cache fetched again: gets=%d", gets.Load())
				}
				if _, err := os.Stat(filepath.Join(dir, "package.part.ranges")); !os.IsNotExist(err) {
					t.Fatal("range cache not cleaned")
				}
			}
			if peak.Load() != 4 {
				t.Fatalf("connections=%d output=%s", peak.Load(), output)
			}
		})
	}
}

func TestToolParallelCancellationAndResume(t *testing.T) {
	if os.PathSeparator == '\\' {
		t.Skip("Linux tool script cancellation uses POSIX signals")
	}
	data := toolFixtureBytes()
	var interrupted atomic.Bool
	interrupted.Store(true)
	var calls atomic.Int32
	var resumed atomic.Bool
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.Header().Set("Content-Length", fmt.Sprint(len(data)))
			return
		}
		var start, end int64
		if _, err := fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-%d", &start, &end); err != nil {
			t.Error(err)
			return
		}
		if interrupted.Load() {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(data)))
			w.Header().Set("Content-Length", fmt.Sprint(end-start+1))
			w.WriteHeader(206)
			w.Write(data[start : start+4096])
			w.(http.Flusher).Flush()
			calls.Add(1)
			<-r.Context().Done()
			return
		}
		if start%int64((len(data)+3)/4) == 4096 {
			resumed.Store(true)
		}
		http.ServeContent(w, r, "package", time.Time{}, bytes.NewReader(data))
	}))
	defer server.Close()
	dir, env := parallelToolFixture(t, server)
	target := filepath.Join(dir, "package.part")
	run := func() *exec.Cmd {
		command := exec.CommandContext(t.Context(), "python3", "-c", toolDownload, target, "--proto", "=https", "--proto-redir", "=https", "--fail", "--location", "--connect-timeout", "15", "--continue-at", "-", "--write-out", "%{http_code}", server.URL, "-o", target)
		command.Env = env
		return command
	}
	first := run()
	var output bytes.Buffer
	first.Stdout = &output
	progress, err := first.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Start(); err != nil {
		t.Fatal(err)
	}
	// Cancel only after the downloader reports the first 4096 bytes of every
	// range. Its progress lines count bytes already written by curl, so this
	// does not depend on how quickly a loaded host schedules the workers.
	received := make(chan struct{})
	var stderr bytes.Buffer
	copied := make(chan struct{})
	go func() {
		defer close(copied)
		scanner := bufio.NewScanner(progress)
		signalled := false
		for scanner.Scan() {
			line := scanner.Text()
			stderr.WriteString(line + "\n")
			var count int
			if _, err := fmt.Sscanf(line, "CAGE_TOOL_BYTES package %d", &count); err == nil && count >= 4*4096 && !signalled {
				signalled = true
				close(received)
			}
		}
	}()
	select {
	case <-received:
	case <-copied:
		first.Wait()
		t.Fatalf("downloader exited before every range started: %s%s", &output, &stderr)
	}
	if calls.Load() != 4 {
		t.Fatalf("parallel requests=%d", calls.Load())
	}
	if err := first.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	<-copied
	if err := first.Wait(); err == nil {
		t.Fatal("canceled transfer succeeded")
	}
	info, err := os.Stat(target)
	if err != nil || info.Size() != 4096 {
		t.Fatalf("prefix=%v err=%v output=%s%s", info, err, &output, &stderr)
	}
	interrupted.Store(false)
	if out, err := run().CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	got, err := os.ReadFile(target)
	if err != nil || !bytes.Equal(got, data) || !resumed.Load() {
		t.Fatalf("resume=%v bytes=%v err=%v", resumed.Load(), bytes.Equal(got, data), err)
	}
}

func TestGuestServiceEntrypointsIncludeToolDownloader(t *testing.T) {
	skipGuestScriptOnWindows(t)
	for name, script := range map[string]string{"first-install": GuestSetup, "start-and-sync": DefaultConfig().StartScript()} {
		t.Run(name, func(t *testing.T) {
			functions := toolInstallFunctions()
			if !strings.Contains(script, "\n"+functions+"\n") {
				t.Fatal("service entry missing tool download functions")
			}
			dir := t.TempDir()
			curl := `#!/bin/sh
for arg in "$@"; do [ "$arg" != --head ] || exit 0; done
while [ "$#" -gt 0 ]; do
 if [ "$1" = -o ]; then shift; printf fixture > "$1"; printf 200; exit 0; fi
 shift
done
exit 99
`
			for file, body := range map[string]string{"curl": curl, "sha256sum": "#!/bin/sh\nexec shasum -a 256 \"$@\"\n"} {
				if err := os.WriteFile(filepath.Join(dir, file), []byte(body), 0755); err != nil {
					t.Fatal(err)
				}
			}
			checksum := fmt.Sprintf("%x", sha256.Sum256([]byte("fixture")))
			command := exec.CommandContext(t.Context(), "bash", "-c", "set -euo pipefail\n"+functions+`cage_download_tool https://example.invalid/archive "$CHECKSUM" "$HOME/package"`)
			command.Env = append(os.Environ(), "HOME="+dir, "PATH="+dir+":"+os.Getenv("PATH"), "CHECKSUM="+checksum)
			if out, err := command.CombinedOutput(); err != nil {
				t.Fatalf("service download missing: %v %s", err, out)
			}
			got, err := os.ReadFile(filepath.Join(dir, "package"))
			if err != nil || string(got) != "fixture" {
				t.Fatalf("service package %q %v", got, err)
			}
		})
	}
}

func TestToolDownloadRecoversFromSustainedLowSpeed(t *testing.T) {
	skipGuestScriptOnWindows(t)
	for _, mode := range []string{"single", "parallel"} {
		t.Run(mode, func(t *testing.T) {
			data := toolFixtureBytes()
			if mode == "single" {
				data = data[:32768]
			}
			var recovered atomic.Bool
			var bounded, resumed atomic.Int32
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodHead {
					w.Header().Set("Content-Length", fmt.Sprint(len(data)))
					return
				}
				start, end := 0, len(data)-1
				if value := r.Header.Get("Range"); value != "" {
					if strings.HasSuffix(value, "-") {
						fmt.Sscanf(value, "bytes=%d-", &start)
					} else {
						fmt.Sscanf(value, "bytes=%d-%d", &start, &end)
						bounded.Add(1)
					}
					if recovered.Load() && start > 0 {
						resumed.Add(1)
					}
					w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(data)))
				}
				w.Header().Set("Content-Length", fmt.Sprint(end-start+1))
				if r.Header.Get("Range") != "" {
					w.WriteHeader(http.StatusPartialContent)
				}
				if recovered.Load() {
					w.Write(data[start : end+1])
					return
				}
				// Keep sending data so the inactivity watchdog cannot end this transfer.
				for i := start; i <= end; i++ {
					if _, err := w.Write(data[i : i+1]); err != nil {
						return
					}
					w.(http.Flusher).Flush()
					select {
					case <-r.Context().Done():
						return
					case <-time.After(50 * time.Millisecond):
					}
				}
			}))
			defer server.Close()
			dir, env := parallelToolFixture(t, server)
			target := filepath.Join(dir, "package.part")
			// Shorten only the low-speed window; keep the real curl and idle monitor.
			source := strings.Replace(toolDownload, "low_speed_time = 60", "low_speed_time = 1", 1)
			command := exec.CommandContext(t.Context(), "python3", "-c", source, target, "--fail", "--location", "--continue-at", "-", "--write-out", "%{http_code}", server.URL, "-o", target)
			command.Env = env
			var output bytes.Buffer
			command.Stdout, command.Stderr = &output, &output
			if err := command.Start(); err != nil {
				t.Fatal(err)
			}
			// curl's one-second speed window ends each attempt; the go test
			// deadline is the only guard against a hang.
			err := command.Wait()
			if err == nil || command.ProcessState.ExitCode() != 28 {
				t.Fatalf("low-speed transfer did not time out: %v %s", err, &output)
			}
			info, err := os.Stat(target)
			if err != nil || info.Size() == 0 || info.Size() >= int64(len(data)) {
				t.Fatalf("partial data not retained: %v %v", info, err)
			}
			// Each slow range gets three connections before the single fallback.
			if mode == "parallel" && bounded.Load() < 12 {
				t.Fatalf("parallel low-speed ranges were not retried: %d requests", bounded.Load())
			}
			recovered.Store(true)
			command = exec.CommandContext(t.Context(), "bash", "-c", ToolInstallPrelude()+`cage_download_tool "$DOWNLOAD_URL" "$DOWNLOAD_HASH" "$HOME/package"`)
			command.Env = append(env, "DOWNLOAD_URL="+server.URL, fmt.Sprintf("DOWNLOAD_HASH=%x", sha256.Sum256(data)))
			if out, err := command.CombinedOutput(); err != nil {
				t.Fatalf("continuation failed: %v %s", err, out)
			}
			got, err := os.ReadFile(filepath.Join(dir, "package"))
			if err != nil || !bytes.Equal(got, data) || resumed.Load() == 0 {
				t.Fatalf("download not resumed and verified: resumed=%d err=%v", resumed.Load(), err)
			}
		})
	}
}

func TestToolMirrorFallbackPreservesOfficialProgress(t *testing.T) {
	skipGuestScriptOnWindows(t)
	for _, mode := range []string{"complete", "corrupt", "missing", "interrupted"} {
		t.Run(mode, func(t *testing.T) {
			const data = "verified package contents"
			var official, mirror atomic.Int32
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodHead {
					w.Header().Set("Content-Length", fmt.Sprint(len(data)))
					return
				}
				if r.URL.Path == "/mirror" {
					mirror.Add(1)
					if r.Header.Get("Range") != "" {
						t.Error("mirror reused official partial")
					}
					switch mode {
					case "missing":
						w.WriteHeader(404)
					case "corrupt":
						io.WriteString(w, "invalid package contents")
					case "interrupted":
						w.Header().Set("Content-Length", fmt.Sprint(len(data)))
						io.WriteString(w, data[:3])
					default:
						io.WriteString(w, data)
					}
					return
				}
				call := official.Add(1)
				if call == 1 {
					w.Header().Set("Content-Length", fmt.Sprint(len(data)))
					io.WriteString(w, data[:5])
					return
				}
				if r.Header.Get("Range") != "bytes=5-" {
					t.Errorf("official progress lost: Range=%q", r.Header.Get("Range"))
				}
				if mirror.Load() == 0 {
					w.WriteHeader(503)
					return
				}
				http.ServeContent(w, r, "package", time.Time{}, strings.NewReader(data))
			}))
			defer server.Close()
			dir, env := parallelToolFixture(t, server)
			if err := os.WriteFile(filepath.Join(dir, "sleep"), []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
				t.Fatal(err)
			}
			command := exec.CommandContext(t.Context(), "bash", "-c", ToolInstallPrelude()+`cage_download_tool "$DOWNLOAD_URL/official" "$DOWNLOAD_HASH" "$HOME/package" sha256sum "$DOWNLOAD_URL/mirror"`)
			command.Env = append(env, "DOWNLOAD_URL="+server.URL, fmt.Sprintf("DOWNLOAD_HASH=%x", sha256.Sum256([]byte(data))))
			if out, err := command.CombinedOutput(); err != nil {
				t.Fatalf("fallback failed: %v %s", err, out)
			}
			wantOfficial := int32(2)
			if mode == "complete" {
				wantOfficial = 1
			}
			got, err := os.ReadFile(filepath.Join(dir, "package"))
			if err != nil || string(got) != data || mirror.Load() != 1 || official.Load() != wantOfficial {
				t.Fatalf("package=%q err=%v official=%d mirror=%d", got, err, official.Load(), mirror.Load())
			}
			for _, suffix := range []string{".part", ".mirror.part", ".part.ranges", ".mirror.part.ranges"} {
				if _, err := os.Stat(filepath.Join(dir, "package"+suffix)); !os.IsNotExist(err) {
					t.Errorf("verified download left cache %s: %v", suffix, err)
				}
			}
		})
	}
}

func TestToolParallelRetriesOneDroppedRange(t *testing.T) {
	skipGuestScriptOnWindows(t)
	data := toolFixtureBytes()
	width := (len(data) + 3) / 4
	var dropped atomic.Bool
	var fallback atomic.Int32
	var resumedAt atomic.Int64
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.Header().Set("Content-Length", fmt.Sprint(len(data)))
			return
		}
		var start, end int
		if _, err := fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-%d", &start, &end); err != nil {
			fallback.Add(1)
			http.ServeContent(w, r, "package", time.Time{}, bytes.NewReader(data))
			return
		}
		if start > 2*width && start < 3*width {
			resumedAt.Store(int64(start))
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(data)))
		w.Header().Set("Content-Length", fmt.Sprint(end-start+1))
		w.WriteHeader(http.StatusPartialContent)
		if start == 2*width && dropped.CompareAndSwap(false, true) {
			// Send part of the third range, then drop the connection.
			w.Write(data[start : start+5000])
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		}
		w.Write(data[start : end+1])
	}))
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	defer server.Close()
	dir, env := parallelToolFixture(t, server)
	command := exec.CommandContext(t.Context(), "bash", "-c", "set -euo pipefail\n"+ToolInstallPrelude()+`cage_download_tool "$DOWNLOAD_URL" "$DOWNLOAD_HASH" "$HOME/package"`)
	command.Env = append(env, "DOWNLOAD_URL="+server.URL, fmt.Sprintf("DOWNLOAD_HASH=%x", sha256.Sum256(data)))
	if out, err := command.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	got, err := os.ReadFile(filepath.Join(dir, "package"))
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("incorrect bytes %v", err)
	}
	if fallback.Load() != 0 || resumedAt.Load() != int64(2*width+5000) {
		t.Fatalf("dropped range was not resumed on its own: fallback=%d resumed at %d", fallback.Load(), resumedAt.Load())
	}
}
