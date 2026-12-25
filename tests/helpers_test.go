package tests

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smile-minecraft/mc-dev-serve/internal/client"
	"github.com/smile-minecraft/mc-dev-serve/internal/daemon"
	"github.com/smile-minecraft/mc-dev-serve/internal/instance"
	"github.com/smile-minecraft/mc-dev-serve/internal/world"
)

// helperEnv marks the child process that stands in for a real game server, so
// the end-to-end tests exercise the real daemon and the real instance manager
// without downloading a core or starting a JVM.
const helperEnv = "MC_DEV_SERVE_TESTS_HELPER"

// TestHelperServerProcess acts as a lightweight game server for the e2e tests.
func TestHelperServerProcess(t *testing.T) {
	if os.Getenv(helperEnv) != "1" {
		return
	}
	os.Exit(runHelperServer())
}

// runHelperServer is the body of the stub game server process.
func runHelperServer() int {
	dir, err := os.Getwd()
	if err != nil {
		fmt.Println("helper: getwd:", err)
		return 1
	}
	port, err := helperPort(dir)
	if err != nil {
		fmt.Println("helper: port:", err)
		return 1
	}
	fmt.Printf("helper: dir=%s port=%d\n", dir, port)

	levelDir := filepath.Join(dir, world.WorldDirName)
	if err := os.MkdirAll(levelDir, 0o755); err != nil {
		fmt.Println("helper: mkdir:", err)
		return 1
	}
	if err := os.WriteFile(filepath.Join(levelDir, "level.dat"), []byte("level"), 0o644); err != nil {
		fmt.Println("helper: write level:", err)
		return 1
	}
	fmt.Println("helper: ready")

	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		fmt.Printf("helper: command %s\n", line)
		if line == "stop" {
			return 0
		}
	}
	time.Sleep(2 * time.Minute)
	return 0
}

// helperPort reads the port the manager provisioned for this instance.
func helperPort(dir string) (int, error) {
	if data, err := os.ReadFile(filepath.Join(dir, world.ServerPropertiesName)); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
			if ok && key == "server-port" {
				return strconv.Atoi(strings.TrimSpace(value))
			}
		}
		return 0, fmt.Errorf("no server-port in %s", world.ServerPropertiesName)
	}
	data, err := os.ReadFile(filepath.Join(dir, world.PumpkinConfigName))
	if err != nil {
		return 0, err
	}
	for _, line := range strings.Split(string(data), "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if ok && strings.TrimSpace(key) == "port" {
			return strconv.Atoi(strings.TrimSpace(value))
		}
	}
	return 0, fmt.Errorf("no port in %s", world.PumpkinConfigName)
}

// stubLauncher starts the test binary as the instance process.
type stubLauncher struct{}

func (stubLauncher) Command(ctx context.Context, spec instance.LaunchSpec) (*exec.Cmd, error) {
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=TestHelperServerProcess", "--")
	cmd.Dir = spec.Directory
	cmd.Env = append(os.Environ(), helperEnv+"=1")
	cmd.Env = append(cmd.Env, spec.Quota.Env()...)
	return cmd, nil
}

// stubArtifacts serves a local file as the core artifact of every instance.
type stubArtifacts struct {
	path string
}

func (s stubArtifacts) FetchCore(_ context.Context, spec instance.CoreSpec) (instance.CoreArtifact, error) {
	version := spec.Version
	if version == "" {
		version = "1.21.4"
	}
	return instance.CoreArtifact{
		Core:       spec.Core,
		Version:    version,
		Build:      "1",
		Filename:   spec.Core + "-core.bin",
		Path:       s.path,
		Executable: spec.Core == world.CorePumpkin,
	}, nil
}

// stubRuntimes resolves a fake JVM so a JVM core starts without a download.
type stubRuntimes struct{}

func (stubRuntimes) EnsureJava(_ context.Context, _ string, _ int) (instance.JavaRuntime, error) {
	return instance.JavaRuntime{JavaPath: filepath.Join(os.TempDir(), "stub-java"), Major: 21}, nil
}

// testDaemon is one running daemon with its real instance manager.
type testDaemon struct {
	URL     string
	Client  *client.Client
	Manager *instance.Manager

	cancel  context.CancelFunc
	done    chan error
	once    sync.Once
	stopErr error
}

// shutdown cancels the daemon context and waits for its graceful shutdown.
func (d *testDaemon) shutdown() error {
	d.once.Do(func() {
		d.cancel()
		select {
		case d.stopErr = <-d.done:
		case <-time.After(15 * time.Second):
			d.stopErr = errors.New("daemon did not shut down within 15s")
		}
	})
	return d.stopErr
}

// startTestDaemon boots a daemon whose instances run the stub server process.
func startTestDaemon(t *testing.T) *testDaemon {
	t.Helper()
	root := t.TempDir()
	artifact := filepath.Join(t.TempDir(), "core-artifact.bin")
	if err := os.WriteFile(artifact, []byte("core-bytes"), 0o644); err != nil {
		t.Fatalf("write core artifact: %v", err)
	}

	mgr, err := instance.New(instance.Options{
		WorkDir:     filepath.Join(root, "work"),
		CacheDir:    filepath.Join(root, "cache"),
		Artifacts:   stubArtifacts{path: artifact},
		Runtimes:    stubRuntimes{},
		Launcher:    stubLauncher{},
		StopTimeout: 3 * time.Second,
	})
	if err != nil {
		t.Fatalf("new instance manager: %v", err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve a port: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	srv := daemon.New(daemon.Config{
		Addr:      addr,
		CacheDir:  filepath.Join(root, "cache"),
		WorkDir:   filepath.Join(root, "work"),
		Version:   "e2e",
		Instances: mgr,
	})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Start(ctx) }()

	url := "http://" + addr
	cl, err := client.New(url)
	if err != nil {
		cancel()
		t.Fatalf("client.New: %v", err)
	}

	deadline := time.Now().Add(15 * time.Second)
	for {
		if _, err := cl.Health(context.Background()); err == nil {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("daemon at %s did not become healthy", url)
		}
		time.Sleep(20 * time.Millisecond)
	}

	d := &testDaemon{URL: url, Client: cl, Manager: mgr, cancel: cancel, done: done}
	t.Cleanup(func() {
		// The daemon stops every instance on shutdown; the manager shutdown is
		// the safety net for a test that failed halfway through.
		if err := d.shutdown(); err != nil {
			t.Errorf("daemon shutdown: %v", err)
		}
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer shutdownCancel()
		_ = mgr.ShutdownAll(shutdownCtx)
	})
	return d
}

// writePlugin writes a fake plugin jar into a temporary directory.
func writePlugin(t *testing.T, name string, payload []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, payload, 0o644); err != nil {
		t.Fatalf("write plugin %s: %v", name, err)
	}
	return path
}

// waitFor polls a condition until it holds or the deadline passes.
func waitFor(t *testing.T, timeout time.Duration, what string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if condition() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %s waiting for %s", timeout, what)
		}
		time.Sleep(25 * time.Millisecond)
	}
}
