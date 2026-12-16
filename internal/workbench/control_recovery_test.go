package workbench

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Reusing a dead controller's port must not turn an old token into a
// permanently unopenable profile, including when its PID has been reused.
func TestDesktopRecoversStaleRecordOnReusedPort(t *testing.T) {
	for _, held := range []bool{false, true} {
		t.Run(strconv.FormatBool(held), func(t *testing.T) {
			profile := t.TempDir()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Error(w, "old token", http.StatusUnauthorized)
			}))
			defer server.Close()
			_, portText, _ := net.SplitHostPort(server.Listener.Addr().String())
			port, _ := strconv.Atoi(portText)
			if err := writePrivate(filepath.Join(profile, "control.json"), controlFile{Port: port, PID: os.Getpid(), Token: strings.Repeat("a", 64)}); err != nil {
				t.Fatal(err)
			}
			lock, err := os.OpenFile(filepath.Join(profile, "control.lock"), os.O_CREATE|os.O_RDWR, 0600)
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Close()
			if held {
				if err := lockController(lock); err != nil {
					t.Fatal(err)
				}
				defer unlockController(lock)
				if c, err := connectController(profile); c != nil || err == nil || errors.Is(err, errControllerUnavailable) {
					t.Fatalf("an unchanged unauthenticated owner was accepted or queued for retry: %v", err)
				}
			}
			started := errors.New("replacement started")
			_, err = desktopLaunch(profile, false, DesktopOptions{}, func() error { return started })
			if held && (err == nil || errors.Is(err, started)) {
				t.Fatalf("replaced a locked unauthenticated controller: %v", err)
			}
			if !held && !errors.Is(err, started) {
				t.Fatalf("stale record prevented restart: %v", err)
			}
			if !held {
				exe, _ := os.Executable()
				st, err := NewDesktopLocalController(filepath.Join(profile, "config.json"), exe).Status(context.Background())
				if err != nil || !st.Known || st.ServiceRunning {
					t.Fatalf("stale port/PID reported as a live controller: %+v %v", st, err)
				}
			}
		})
	}
}

func TestControllerRestartAfterGracefulAndForcedExit(t *testing.T) {
	for _, forced := range []bool{false, true} {
		t.Run(strconv.FormatBool(forced), func(t *testing.T) {
			profile := t.TempDir()
			config := filepath.Join(profile, "config.json")
			keep := filepath.Join(profile, "personal-data-sentinel")
			if err := os.WriteFile(keep, []byte("preserve projects and account data"), 0600); err != nil {
				t.Fatal(err)
			}
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			start := func() *exec.Cmd {
				cmd := exec.Command(exe, "-test.run=^TestServeShutdownHandoff$", "-test.timeout=30s")
				cmd.Env = append(os.Environ(), "CAGE_TEST_SHUTDOWN_CONFIG="+config)
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
				return cmd
			}
			waitReady := func() *controllerClient {
				deadline := time.Now().Add(10 * time.Second)
				for time.Now().Before(deadline) {
					c, err := connectController(profile)
					if err == nil {
						return c
					}
					time.Sleep(25 * time.Millisecond)
				}
				t.Fatal("controller never became ready")
				return nil
			}
			stop := func(c *controllerClient) {
				deadline := time.Now().Add(3 * time.Second)
				for {
					status, err := c.call("POST", "/api/handoff", map[string]string{"token": c.record.Token}, nil)
					if err != nil {
						t.Fatal(err)
					}
					if status == http.StatusOK {
						break
					}
					if status != http.StatusConflict || time.Now().After(deadline) {
						t.Fatalf("idle handoff returned HTTP %d", status)
					}
					time.Sleep(25 * time.Millisecond)
				}
				if err := c.waitForExit(); err != nil {
					t.Fatal(err)
				}
			}
			cmd := start()
			c := waitReady()
			old := c.record
			if forced {
				if err := cmd.Process.Kill(); err != nil {
					t.Fatal(err)
				}
				_ = cmd.Wait()
				if _, err := os.Stat(filepath.Join(profile, "control.json")); err != nil {
					t.Fatalf("forced exit did not leave the expected stale record: %v", err)
				}
			} else {
				stop(c)
				if err := cmd.Wait(); err != nil {
					t.Fatal(err)
				}
				if _, err := os.Stat(filepath.Join(profile, "control.json")); !os.IsNotExist(err) {
					t.Fatalf("normal exit left a connection record: %v", err)
				}
			}
			c.close()
			if !controllerLockFree(profile) {
				t.Fatal("exited process left the OS lock held")
			}
			// Occupy the old port with a different service while reopening Cage.
			listener, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(old.Port)))
			if err != nil {
				t.Fatal(err)
			}
			foreign := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "different service", 401) }))
			foreign.Listener.Close()
			foreign.Listener = listener
			foreign.Start()
			defer foreign.Close()
			_, err = desktopLaunch(profile, false, DesktopOptions{}, func() error { cmd = start(); return nil })
			if err != nil {
				t.Fatalf("reopen failed: %v", err)
			}
			c = waitReady()
			defer c.close()
			if c.record.PID == old.PID || c.record.Token == old.Token {
				t.Fatal("reopen reused a dead controller's identity")
			}
			stop(c)
			if err := cmd.Wait(); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(profile, "control.json")); !os.IsNotExist(err) {
				t.Fatalf("reopened controller left a record: %v", err)
			}
			if b, err := os.ReadFile(keep); err != nil || string(b) != "preserve projects and account data" {
				t.Fatalf("personal data changed: %v", err)
			}
		})
	}
}

func TestDesktopRecoveryRejectsNonRegularLock(t *testing.T) {
	profile := t.TempDir()
	if err := os.Mkdir(filepath.Join(profile, "control.lock"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profile, "control.json"), []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	_, err := desktopLaunch(profile, false, DesktopOptions{}, func() error {
		t.Fatal("started with an unusable lock")
		return nil
	})
	if err == nil {
		t.Fatal("unusable lock accepted")
	}
}

func TestDesktopWaitsForRetiringController(t *testing.T) {
	profile := t.TempDir()
	lock, err := openControllerLock(profile, os.O_CREATE|os.O_RDWR)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := lockController(lock); err != nil {
		t.Fatal(err)
	}
	released := make(chan struct{})
	go func() { time.Sleep(100 * time.Millisecond); _ = unlockController(lock); close(released) }()
	defer func() { <-released }()
	started := errors.New("new controller started")
	_, err = desktopLaunch(profile, false, DesktopOptions{}, func() error {
		if !controllerLockFree(profile) {
			t.Error("started before the retiring controller released its lock")
		}
		return started
	})
	if !errors.Is(err, started) {
		t.Fatalf("did not resume after shutdown: %v", err)
	}
}

func TestPrepareUpdateWaitsForRetiringController(t *testing.T) {
	profile := t.TempDir()
	lock, err := openControllerLock(profile, os.O_CREATE|os.O_RDWR)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := lockController(lock); err != nil {
		t.Fatal(err)
	}
	// Shutdown has removed control.json but has not released the profile yet.
	released := make(chan struct{})
	go func() { time.Sleep(100 * time.Millisecond); _ = unlockController(lock); close(released) }()
	defer func() { <-released }()
	result, err := PrepareUpdate(filepath.Join(profile, "config.json"), false)
	if err != nil || result.Status != "prepared" {
		t.Fatalf("retiring controller prevented update: %+v %v", result, err)
	}
	if !controllerLockFree(profile) {
		t.Fatal("update accepted before the controller released its lock")
	}
}

// A record left by an unclean exit must not reach the replacement controller
// while it is still starting. Otherwise a caller polling the profile sends the
// dead controller's token to the new listener, gets 401 and gives up.
func TestControllerStartIgnoresStaleRecordOnFreedPort(t *testing.T) {
	profile := t.TempDir()
	port := 0
	for p := controllerFirstPort; p < controllerFirstPort+controllerPortCount; p++ {
		if listener, err := listenLoopback(p); err == nil {
			listener.Close()
			port = p
			break
		}
	}
	if port == 0 {
		t.Skip("no preferred controller port is free")
	}
	stale := controlFile{Port: port, PID: os.Getpid(), Token: strings.Repeat("a", 64)}
	if err := writePrivate(filepath.Join(profile, "control.json"), stale); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^TestServeShutdownHandoff$", "-test.timeout=30s")
	cmd.Env = append(os.Environ(), "CAGE_TEST_SHUTDOWN_CONFIG="+filepath.Join(profile, "config.json"))
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		if t.Failed() {
			t.Log(output.String())
		}
	})
	deadline := time.Now().Add(10 * time.Second)
	for {
		c, err := connectController(profile)
		if err == nil {
			defer c.close()
			if c.record.Token == stale.Token {
				t.Fatal("connected with the dead controller's record")
			}
			return
		}
		if !errors.Is(err, errControllerUnavailable) {
			t.Fatalf("starting controller was treated as an unauthenticated owner: %v", err)
		}
		if time.Now().After(deadline) {
			t.Fatal("controller never became ready")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// The next controller can publish its record after the desktop has opened
// the previous one but before the in-flight launch request gets its reply.
func TestControllerRecordReplacedDuringLaunch(t *testing.T) {
	s := testServer(t)
	profile := s.profile
	lock, err := openControllerLock(profile, os.O_CREATE|os.O_RDWR)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := lockController(lock); err != nil {
		t.Fatal(err)
	}
	defer unlockController(lock)

	s.identity = ControllerIdentity{PID: os.Getpid(), Protocol: controlProtocol}
	next := controlFile{PID: os.Getpid(), Token: s.token, Controller: s.identity}
	handler := s.handler()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := writePrivate(filepath.Join(profile, "control.json"), next); err != nil {
			t.Error(err)
		}
		handler.ServeHTTP(w, r)
	}))
	defer server.Close()
	next.Port = server.Listener.Addr().(*net.TCPAddr).Port
	s.origin = "http://localhost:" + strconv.Itoa(next.Port)
	old := next
	old.Token = strings.Repeat("c", 64)
	if err := writePrivate(filepath.Join(profile, "control.json"), old); err != nil {
		t.Fatal(err)
	}
	c, err := connectController(profile)
	if c != nil {
		c.close()
		t.Fatal("launch was not authenticated")
	}
	if !errors.Is(err, errControllerUnavailable) {
		t.Fatalf("changed record should be retried: %v", err)
	}
	c, err = connectController(profile)
	if err != nil {
		t.Fatalf("new private record did not authenticate: %v", err)
	}
	defer c.close()
	if c.record.Token != next.Token || c.launch.Controller != next.Controller {
		t.Fatal("did not authenticate the replacement controller")
	}

}
