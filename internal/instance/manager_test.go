package instance

import (
	"bufio"
	"context"
	"encoding/base64"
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

	"github.com/smile-minecraft/mc-dev-serve/internal/api"
	"github.com/smile-minecraft/mc-dev-serve/internal/world"
)

// Environment of the stub server process. The manager never sets these: the
// stub launcher does, so the test binary can act as a lightweight game server
// without downloading a core or a JRE.
const (
	helperEnv         = "MC_DEV_SERVE_TEST_HELPER"
	helperCoreEnv     = "MC_DEV_SERVE_TEST_CORE"
	helperBehaviorEnv = "MC_DEV_SERVE_TEST_BEHAVIOR"

	behaviorServer   = "server"
	behaviorStubborn = "stubborn"
	behaviorCrash    = "crash"
)

// TestHelperServerProcess is the entry point of the stub server process. It
// does nothing unless the stub launcher started it.
func TestHelperServerProcess(t *testing.T) {
	if os.Getenv(helperEnv) != "1" {
		return
	}
	os.Exit(runHelperServer())
}

// runHelperServer behaves like a game server: it reads its port from the
// configuration the manager generated, listens on it, writes world data and
// reacts to console commands.
func runHelperServer() int {
	core := os.Getenv(helperCoreEnv)
	behavior := os.Getenv(helperBehaviorEnv)
	dir, err := os.Getwd()
	if err != nil {
		fmt.Println("helper: getwd:", err)
		return 1
	}
	port, err := helperConfiguredPort(core, dir)
	if err != nil {
		fmt.Println("helper: port:", err)
		return 1
	}
	fmt.Printf("helper: core=%s dir=%s port=%d memoryMb=%s cpus=%s\n",
		core, dir, port, os.Getenv("MC_DEV_SERVE_MEMORY_MB"), os.Getenv("MC_DEV_SERVE_CPU_QUOTA"))

	if behavior == behaviorCrash {
		fmt.Println("helper: crashing on purpose")
		return 3
	}

	// Owning the port proves the instance really runs on its allocated port.
	listener, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		fmt.Println("helper: listen:", err)
		return 1
	}
	defer func() { _ = listener.Close() }()

	regionDir := filepath.Join(dir, world.WorldDirName, "region")
	if err := os.MkdirAll(regionDir, 0o755); err != nil {
		fmt.Println("helper: mkdir world:", err)
		return 1
	}
	if err := os.WriteFile(filepath.Join(regionDir, "r.0.0.mca"), []byte("generated"), 0o644); err != nil {
		fmt.Println("helper: write world:", err)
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
		if line == "stop" && behavior != behaviorStubborn {
			fmt.Println("helper: stopping")
			return 0
		}
	}
	// A closed stdin is not a shutdown request: stay alive until killed, like
	// a server that ignores an unknown stop command.
	deadline := time.Now().Add(5 * time.Minute)
	for time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	return 0
}

// helperConfiguredPort reads the port from the configuration the manager
// generated for the core.
func helperConfiguredPort(core, dir string) (int, error) {
	if core == world.CorePumpkin {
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
	data, err := os.ReadFile(filepath.Join(dir, world.ServerPropertiesName))
	if err != nil {
		return 0, err
	}
	for _, line := range strings.Split(string(data), "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if ok && key == "server-port" {
			return strconv.Atoi(strings.TrimSpace(value))
		}
	}
	return 0, fmt.Errorf("no server-port in %s", world.ServerPropertiesName)
}

// stubLauncher starts the test binary as the instance process.
type stubLauncher struct {
	mu       sync.Mutex
	behavior string
	specs    []LaunchSpec
}

func (l *stubLauncher) Command(ctx context.Context, spec LaunchSpec) (*exec.Cmd, error) {
	// Building the real command first keeps the test honest: every spec the
	// manager produces must also satisfy the default launcher.
	if _, err := (DefaultLauncher{}).Command(ctx, spec); err != nil {
		return nil, err
	}
	l.mu.Lock()
	l.specs = append(l.specs, spec)
	behavior := l.behavior
	l.mu.Unlock()

	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=TestHelperServerProcess", "--")
	cmd.Dir = spec.Directory
	env := append(os.Environ(),
		helperEnv+"=1",
		helperCoreEnv+"="+spec.Core,
		helperBehaviorEnv+"="+behavior,
	)
	cmd.Env = append(env, spec.Quota.Env()...)
	return cmd, nil
}

func (l *stubLauncher) snapshot() []LaunchSpec {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]LaunchSpec, len(l.specs))
	copy(out, l.specs)
	return out
}

// stubArtifacts serves a local file instead of downloading a core.
type stubArtifacts struct {
	mu      sync.Mutex
	path    string
	fetched []CoreSpec
}

func (s *stubArtifacts) FetchCore(_ context.Context, spec CoreSpec) (CoreArtifact, error) {
	s.mu.Lock()
	s.fetched = append(s.fetched, spec)
	s.mu.Unlock()
	version := spec.Version
	if version == "" {
		version = "1.21.4"
	}
	return CoreArtifact{
		Core:       spec.Core,
		Version:    version,
		Build:      "1",
		Filename:   spec.Core + "-core.bin",
		Path:       s.path,
		Executable: spec.Core == world.CorePumpkin,
	}, nil
}

func (s *stubArtifacts) calls() []CoreSpec {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]CoreSpec, len(s.fetched))
	copy(out, s.fetched)
	return out
}

// stubRuntimes reports a JVM without downloading one.
type stubRuntimes struct {
	mu    sync.Mutex
	calls []string
}

func (s *stubRuntimes) EnsureJava(_ context.Context, mcVersion string, _ int) (JavaRuntime, error) {
	s.mu.Lock()
	s.calls = append(s.calls, mcVersion)
	s.mu.Unlock()
	return JavaRuntime{JavaPath: filepath.Join(os.TempDir(), "stub-java"), Major: 21}, nil
}

func (s *stubRuntimes) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.calls)
}

type testEnv struct {
	manager   *Manager
	launcher  *stubLauncher
	artifacts *stubArtifacts
	runtimes  *stubRuntimes
	workDir   string
}

func newTestManager(t *testing.T, behavior string) *testEnv {
	t.Helper()
	return newTestManagerWithStopTimeout(t, behavior, 3*time.Second)
}

func newTestManagerWithStopTimeout(t *testing.T, behavior string, stopTimeout time.Duration) *testEnv {
	t.Helper()
	workDir := t.TempDir()
	artifact := filepath.Join(t.TempDir(), "core-artifact.bin")
	if err := os.WriteFile(artifact, []byte("core-bytes"), 0o644); err != nil {
		t.Fatalf("write artifact: %v", err)
	}
	launcher := &stubLauncher{behavior: behavior}
	artifacts := &stubArtifacts{path: artifact}
	runtimes := &stubRuntimes{}
	mgr, err := New(Options{
		WorkDir:     workDir,
		CacheDir:    t.TempDir(),
		Artifacts:   artifacts,
		Runtimes:    runtimes,
		Launcher:    launcher,
		StopTimeout: stopTimeout,
	})
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = mgr.ShutdownAll(ctx)
	})
	return &testEnv{manager: mgr, launcher: launcher, artifacts: artifacts, runtimes: runtimes, workDir: workDir}
}

func readText(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

func wantContains(t *testing.T, body, want string) {
	t.Helper()
	if !strings.Contains(body, want) {
		t.Fatalf("expected %q in:\n%s", want, body)
	}
}

// waitFor polls until condition holds or the timeout expires.
func waitFor(t *testing.T, timeout time.Duration, what string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestManagerStartsTwoIsolatedCores(t *testing.T) {
	env := newTestManager(t, behaviorServer)
	ctx := context.Background()

	paper, err := env.manager.Start(ctx, api.StartInstanceRequest{ID: "paper-1", Core: "paper", Version: "1.21.4"})
	if err != nil {
		t.Fatalf("start paper: %v", err)
	}
	pumpkin, err := env.manager.Start(ctx, api.StartInstanceRequest{ID: "pumpkin-1", Core: "pumpkin", Version: "0.1.0"})
	if err != nil {
		t.Fatalf("start pumpkin: %v", err)
	}

	for _, view := range []api.InstanceView{paper, pumpkin} {
		if view.State != api.InstanceStateRunning {
			t.Fatalf("%s state = %q, want running", view.ID, view.State)
		}
		if view.PID <= 0 {
			t.Fatalf("%s has no pid", view.ID)
		}
		if view.Port == 0 || view.RconPort == 0 {
			t.Fatalf("%s has no ports: %+v", view.ID, view)
		}
		if view.Seed != world.DefaultSeed {
			t.Fatalf("%s seed = %q", view.ID, view.Seed)
		}
	}

	// Directories and ports are fully isolated.
	if paper.Directory == pumpkin.Directory {
		t.Fatalf("instances share the directory %s", paper.Directory)
	}
	if filepath.Dir(paper.Directory) != filepath.Dir(pumpkin.Directory) {
		t.Fatalf("instances are not below the same work dir: %s, %s", paper.Directory, pumpkin.Directory)
	}
	if paper.Port == pumpkin.Port {
		t.Fatalf("instances share the game port %d", paper.Port)
	}
	if paper.RconPort == pumpkin.RconPort {
		t.Fatalf("instances share the rcon port %d", paper.RconPort)
	}
	if paper.Port == pumpkin.RconPort || pumpkin.Port == paper.RconPort {
		t.Fatalf("game and rcon ports overlap: %+v / %+v", paper, pumpkin)
	}

	// The JVM core got a deterministic server.properties pinned to its port.
	props := readText(t, filepath.Join(paper.Directory, world.ServerPropertiesName))
	for _, want := range []string{
		"server-port=" + strconv.Itoa(paper.Port),
		"rcon.port=" + strconv.Itoa(paper.RconPort),
		"level-seed=" + world.DefaultSeed,
		"spawn-monsters=false",
		"spawn-animals=false",
		"spawn-npcs=false",
		"online-mode=false",
		"enable-rcon=true",
	} {
		wantContains(t, props, want)
	}
	wantContains(t, readText(t, filepath.Join(paper.Directory, world.EulaFileName)), "eula=true")
	wantContains(t, readText(t, filepath.Join(paper.Directory, world.ConfigDirName, world.DeterministicName)), "gamerule.doWeatherCycle=false")

	// The non-JVM core got its own configuration file and world directory.
	toml := readText(t, filepath.Join(pumpkin.Directory, world.PumpkinConfigName))
	wantContains(t, toml, "port = "+strconv.Itoa(pumpkin.Port))
	wantContains(t, toml, "directory = \"world\"")
	wantContains(t, toml, "seed = \""+world.DefaultSeed+"\"")
	if _, err := os.Stat(filepath.Join(pumpkin.Directory, world.ServerPropertiesName)); !os.IsNotExist(err) {
		t.Fatalf("pumpkin instance must not carry a server.properties (err=%v)", err)
	}

	// Both processes ran in their own directory and bound their own port.
	for _, view := range []api.InstanceView{paper, pumpkin} {
		region := filepath.Join(view.Directory, world.WorldDirName, "region", "r.0.0.mca")
		waitFor(t, 10*time.Second, view.ID+" world", func() bool {
			_, statErr := os.Stat(region)
			return statErr == nil
		})
		logPath := filepath.Join(view.Directory, LogDirName, ConsoleLogName)
		waitFor(t, 10*time.Second, view.ID+" console log", func() bool {
			data, readErr := os.ReadFile(logPath)
			return readErr == nil && strings.Contains(string(data), "helper: ready")
		})
		log := readText(t, logPath)
		wantContains(t, log, fmt.Sprintf("port=%d", view.Port))
	}

	// Every JVM instance carries its own heap and CPU quota.
	specs := env.launcher.snapshot()
	if len(specs) != 2 {
		t.Fatalf("expected 2 launches, got %d", len(specs))
	}
	for _, spec := range specs {
		args := strings.Join(spec.Quota.JVMArgs(), " ")
		if !strings.Contains(args, "-Xmx"+strconv.Itoa(DefaultMemoryMB)+"M") {
			t.Fatalf("%s launched without an enforced -Xmx: %v", spec.InstanceID, spec.Quota.JVMArgs())
		}
		if !strings.Contains(args, "-XX:ActiveProcessorCount="+strconv.Itoa(DefaultCPUs)) {
			t.Fatalf("%s launched without a CPU quota: %v", spec.InstanceID, spec.Quota.JVMArgs())
		}
		if spec.JVM != (spec.Core != world.CorePumpkin) {
			t.Fatalf("%s reported JVM=%v", spec.InstanceID, spec.JVM)
		}
	}
	if env.runtimes.count() != 1 {
		t.Fatalf("expected exactly one JVM resolution (paper only), got %d", env.runtimes.count())
	}

	listed := env.manager.List()
	if len(listed) != 2 {
		t.Fatalf("list returned %d instances", len(listed))
	}
	if listed[0].ID != "paper-1" || listed[1].ID != "pumpkin-1" {
		t.Fatalf("list is not ordered by id: %+v", listed)
	}
}

func TestManagerResetRestoresCleanWorldQuickly(t *testing.T) {
	env := newTestManager(t, behaviorServer)
	ctx := context.Background()

	started, err := env.manager.Start(ctx, api.StartInstanceRequest{ID: "paper-1", Core: "paper", Version: "1.21.4"})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	region := filepath.Join(started.Directory, world.WorldDirName, "region", "r.0.0.mca")
	waitFor(t, 10*time.Second, "world generated", func() bool {
		_, statErr := os.Stat(region)
		return statErr == nil
	})

	// Dirty the instance: modify world data, drop junk and remove a config file.
	if err := os.WriteFile(region, []byte("dirty"), 0o644); err != nil {
		t.Fatalf("dirty region: %v", err)
	}
	junk := filepath.Join(started.Directory, "world", "junk.dat")
	if err := os.WriteFile(junk, []byte("junk"), 0o644); err != nil {
		t.Fatalf("write junk: %v", err)
	}
	props := filepath.Join(started.Directory, world.ServerPropertiesName)
	if err := os.Remove(props); err != nil {
		t.Fatalf("remove properties: %v", err)
	}

	reset, err := env.manager.Reset(ctx, "paper-1")
	if err != nil {
		t.Fatalf("reset: %v", err)
	}
	if reset.RestoreDurationMs <= 0 {
		t.Fatalf("restoreDurationMs = %v", reset.RestoreDurationMs)
	}
	if reset.RestoreDurationMs >= 500 {
		t.Fatalf("restore took %.2fms, want under 500ms", reset.RestoreDurationMs)
	}
	if reset.Instance.State != api.InstanceStateRunning {
		t.Fatalf("state after reset = %q", reset.Instance.State)
	}
	if reset.Instance.Port != started.Port || reset.Instance.RconPort != started.RconPort {
		t.Fatalf("reset moved the ports: %+v -> %+v", started, reset.Instance)
	}

	if _, err := os.Stat(junk); !os.IsNotExist(err) {
		t.Fatalf("junk survived the reset (err=%v)", err)
	}
	wantContains(t, readText(t, props), "server-port="+strconv.Itoa(started.Port))
	wantContains(t, readText(t, props), "level-seed="+world.DefaultSeed)

	// The restarted server regenerated the deterministic world.
	waitFor(t, 10*time.Second, "world regenerated", func() bool {
		data, readErr := os.ReadFile(region)
		return readErr == nil && string(data) == "generated"
	})
	logPath := filepath.Join(started.Directory, LogDirName, ConsoleLogName)
	waitFor(t, 10*time.Second, "second boot in the console log", func() bool {
		data, readErr := os.ReadFile(logPath)
		return readErr == nil && strings.Count(string(data), "helper: ready") >= 2
	})
}

func TestManagerDeployPluginReloadAndCoreRestart(t *testing.T) {
	env := newTestManager(t, behaviorServer)
	ctx := context.Background()

	started, err := env.manager.Start(ctx, api.StartInstanceRequest{ID: "paper-1", Core: "paper", Version: "1.21.4"})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	logPath := filepath.Join(started.Directory, LogDirName, ConsoleLogName)
	waitFor(t, 10*time.Second, "first boot", func() bool {
		data, readErr := os.ReadFile(logPath)
		return readErr == nil && strings.Contains(string(data), "helper: ready")
	})

	plugin := []byte("plugin-bytes")
	pluginResp, err := env.manager.Deploy(ctx, "paper-1", api.DeployRequest{
		Kind:     api.DeployKindPlugin,
		Strategy: api.DeployStrategyReload,
		Filename: "test-plugin.jar",
		Content:  base64.StdEncoding.EncodeToString(plugin),
	})
	if err != nil {
		t.Fatalf("deploy plugin: %v", err)
	}
	if !pluginResp.Deployed.Reloaded {
		t.Fatal("expected the plugin deploy to reload the running server")
	}
	if pluginResp.Deployed.Command != DefaultReloadCommand {
		t.Fatalf("reload command = %q", pluginResp.Deployed.Command)
	}
	if pluginResp.Deployed.Bytes != len(plugin) || pluginResp.Deployed.SHA256 == "" {
		t.Fatalf("unexpected deploy result: %+v", pluginResp.Deployed)
	}
	if got := readText(t, filepath.Join(started.Directory, PluginsDirName, "test-plugin.jar")); got != string(plugin) {
		t.Fatalf("plugin content = %q", got)
	}
	waitFor(t, 5*time.Second, "reload command on the console", func() bool {
		data, readErr := os.ReadFile(logPath)
		return readErr == nil && strings.Contains(string(data), "helper: command "+DefaultReloadCommand)
	})
	assertNoStagingFiles(t, filepath.Join(started.Directory, PluginsDirName))

	core := []byte("new-core-bytes")
	coreResp, err := env.manager.Deploy(ctx, "paper-1", api.DeployRequest{
		Kind:     api.DeployKindCore,
		Strategy: api.DeployStrategyRestart,
		Filename: "paper.jar",
		Content:  base64.StdEncoding.EncodeToString(core),
	})
	if err != nil {
		t.Fatalf("deploy core: %v", err)
	}
	if !coreResp.Deployed.Restarted {
		t.Fatal("expected the core deploy to restart the instance")
	}
	if coreResp.Instance.State != api.InstanceStateRunning {
		t.Fatalf("state after restart = %q", coreResp.Instance.State)
	}
	if coreResp.Instance.Port != started.Port {
		t.Fatalf("restart moved the port: %d -> %d", started.Port, coreResp.Instance.Port)
	}
	if got := readText(t, filepath.Join(started.Directory, CoreDirName, "paper.jar")); got != string(core) {
		t.Fatalf("core content = %q", got)
	}
	waitFor(t, 10*time.Second, "second boot after the core deploy", func() bool {
		data, readErr := os.ReadFile(logPath)
		return readErr == nil && strings.Count(string(data), "helper: ready") >= 2
	})
	assertNoStagingFiles(t, filepath.Join(started.Directory, CoreDirName))

	// The deployed plugin survives a restart.
	if _, err := os.Stat(filepath.Join(started.Directory, PluginsDirName, "test-plugin.jar")); err != nil {
		t.Fatalf("plugin lost after restart: %v", err)
	}
}

func TestManagerDeployRejectsUnsafeRequests(t *testing.T) {
	env := newTestManager(t, behaviorServer)
	ctx := context.Background()
	if _, err := env.manager.Start(ctx, api.StartInstanceRequest{ID: "paper-1", Core: "paper"}); err != nil {
		t.Fatalf("start: %v", err)
	}

	cases := []api.DeployRequest{
		{Kind: api.DeployKindPlugin, Filename: "../escape.jar", Content: base64.StdEncoding.EncodeToString([]byte("x"))},
		{Kind: api.DeployKindPlugin, Filename: "sub/dir.jar", Content: base64.StdEncoding.EncodeToString([]byte("x"))},
		{Kind: api.DeployKindPlugin, Filename: "", Content: base64.StdEncoding.EncodeToString([]byte("x"))},
		{Kind: "unknown", Filename: "a.jar", Content: base64.StdEncoding.EncodeToString([]byte("x"))},
		{Kind: api.DeployKindPlugin, Strategy: "explode", Filename: "a.jar", Content: base64.StdEncoding.EncodeToString([]byte("x"))},
		{Kind: api.DeployKindPlugin, Filename: "a.jar"},
		{Kind: api.DeployKindPlugin, Filename: "a.jar", Content: "not-base64!"},
		{Kind: api.DeployKindPlugin, Filename: "a.jar", Path: "/etc/hosts"},
	}
	for i, req := range cases {
		if _, err := env.manager.Deploy(ctx, "paper-1", req); err == nil {
			t.Fatalf("case %d was accepted: %+v", i, req)
		}
	}
}

func TestManagerDeployFromPathInsideWorkDir(t *testing.T) {
	env := newTestManager(t, behaviorServer)
	ctx := context.Background()
	started, err := env.manager.Start(ctx, api.StartInstanceRequest{ID: "paper-1", Core: "paper"})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	source := filepath.Join(env.workDir, "built-plugin.jar")
	if err := os.WriteFile(source, []byte("built"), 0o644); err != nil {
		t.Fatalf("write source: %v", err)
	}
	resp, err := env.manager.Deploy(ctx, "paper-1", api.DeployRequest{
		Kind:     api.DeployKindPlugin,
		Strategy: api.DeployStrategyRestart,
		Filename: "built.jar",
		Path:     source,
	})
	if err != nil {
		t.Fatalf("deploy from path: %v", err)
	}
	if !resp.Deployed.Restarted {
		t.Fatal("expected a restart")
	}
	if got := readText(t, filepath.Join(started.Directory, PluginsDirName, "built.jar")); got != "built" {
		t.Fatalf("plugin content = %q", got)
	}
}

func TestManagerStopReleasesPortsAndDeleteRemovesDirectory(t *testing.T) {
	env := newTestManager(t, behaviorServer)
	ctx := context.Background()

	started, err := env.manager.Start(ctx, api.StartInstanceRequest{ID: "paper-1", Core: "paper"})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	if _, ok := env.manager.ports.Owner(started.Port); !ok {
		t.Fatalf("port %d is not owned while running", started.Port)
	}

	stopped, err := env.manager.Stop(ctx, "paper-1")
	if err != nil {
		t.Fatalf("stop: %v", err)
	}
	if stopped.State != api.InstanceStateStopped {
		t.Fatalf("state after stop = %q", stopped.State)
	}
	if _, ok := env.manager.ports.Owner(started.Port); ok {
		t.Fatalf("port %d still owned after stop", started.Port)
	}
	if _, ok := env.manager.ports.Owner(started.RconPort); ok {
		t.Fatalf("rcon port %d still owned after stop", started.RconPort)
	}

	// A stopped instance can be started again on the same ports.
	restarted, err := env.manager.Start(ctx, api.StartInstanceRequest{ID: "paper-1", Core: "paper"})
	if err != nil {
		t.Fatalf("relaunch: %v", err)
	}
	if restarted.State != api.InstanceStateRunning || restarted.Port != started.Port {
		t.Fatalf("unexpected relaunch: %+v", restarted)
	}

	if _, err := env.manager.Delete(ctx, "paper-1"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := os.Stat(started.Directory); !os.IsNotExist(err) {
		t.Fatalf("instance directory survived delete (err=%v)", err)
	}
	if len(env.manager.List()) != 0 {
		t.Fatalf("delete left instances behind: %+v", env.manager.List())
	}
	if _, err := env.manager.Get("paper-1"); err == nil {
		t.Fatal("expected an error for a deleted instance")
	}
}

func TestManagerKillsProcessThatIgnoresStop(t *testing.T) {
	env := newTestManagerWithStopTimeout(t, behaviorStubborn, 150*time.Millisecond)
	ctx := context.Background()
	mgr := env.manager

	started, err := mgr.Start(ctx, api.StartInstanceRequest{ID: "paper-1", Core: "paper"})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	waitFor(t, 10*time.Second, "stubborn server ready", func() bool {
		data, readErr := os.ReadFile(filepath.Join(started.Directory, LogDirName, ConsoleLogName))
		return readErr == nil && strings.Contains(string(data), "helper: ready")
	})

	begin := time.Now()
	stopped, err := mgr.Stop(ctx, "paper-1")
	if err != nil {
		t.Fatalf("stop: %v", err)
	}
	if stopped.State != api.InstanceStateStopped {
		t.Fatalf("state = %q", stopped.State)
	}
	if elapsed := time.Since(begin); elapsed > 5*time.Second {
		t.Fatalf("stop took %v", elapsed)
	}
}

func TestManagerReportsProcessFailure(t *testing.T) {
	env := newTestManager(t, behaviorCrash)
	ctx := context.Background()

	started, err := env.manager.Start(ctx, api.StartInstanceRequest{ID: "paper-1", Core: "paper"})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	waitFor(t, 10*time.Second, "failed state", func() bool {
		view, getErr := env.manager.Get(started.ID)
		return getErr == nil && view.State == api.InstanceStateFailed
	})
	view, err := env.manager.Get("paper-1")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if view.Error == "" {
		t.Fatal("expected the failure reason to be recorded")
	}
}

func TestManagerRejectsInvalidStarts(t *testing.T) {
	env := newTestManager(t, behaviorServer)
	ctx := context.Background()

	if _, err := env.manager.Start(ctx, api.StartInstanceRequest{Core: ""}); err == nil {
		t.Fatal("expected an error for a missing core")
	}
	if _, err := env.manager.Start(ctx, api.StartInstanceRequest{ID: "../escape", Core: "paper"}); err == nil {
		t.Fatal("expected an error for a traversal id")
	}
	if _, err := env.manager.Start(ctx, api.StartInstanceRequest{ID: "paper-1", Core: "paper", MemoryMB: -1}); err == nil {
		t.Fatal("expected an error for a negative memory quota")
	}
	if _, err := env.manager.Start(ctx, api.StartInstanceRequest{ID: "paper-1", Core: "paper"}); err != nil {
		t.Fatalf("start: %v", err)
	}
	if _, err := env.manager.Start(ctx, api.StartInstanceRequest{ID: "paper-1", Core: "paper"}); err == nil {
		t.Fatal("expected an error when starting a running instance again")
	}
}

func TestManagerGeneratesInstanceID(t *testing.T) {
	env := newTestManager(t, behaviorServer)
	ctx := context.Background()

	view, err := env.manager.Start(ctx, api.StartInstanceRequest{Core: "paper", MemoryMB: 512, CPUs: 1})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	if !strings.HasPrefix(view.ID, "paper-") {
		t.Fatalf("generated id = %q", view.ID)
	}
	if view.Quota.MemoryMB != 512 || view.Quota.CPUs != 1 {
		t.Fatalf("quota = %+v", view.Quota)
	}
	if view.Directory != filepath.Join(env.workDir, view.ID) {
		t.Fatalf("directory = %q", view.Directory)
	}
}

func TestManagerShutdownAllStopsEveryInstance(t *testing.T) {
	env := newTestManager(t, behaviorServer)
	ctx := context.Background()

	first, err := env.manager.Start(ctx, api.StartInstanceRequest{ID: "paper-1", Core: "paper"})
	if err != nil {
		t.Fatalf("start paper: %v", err)
	}
	second, err := env.manager.Start(ctx, api.StartInstanceRequest{ID: "pumpkin-1", Core: "pumpkin"})
	if err != nil {
		t.Fatalf("start pumpkin: %v", err)
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := env.manager.ShutdownAll(shutdownCtx); err != nil {
		t.Fatalf("shutdown all: %v", err)
	}

	for _, view := range env.manager.List() {
		if view.State != api.InstanceStateStopped {
			t.Fatalf("%s state after shutdown = %q", view.ID, view.State)
		}
	}
	if len(env.manager.ports.Used()) != 0 {
		t.Fatalf("ports still allocated after shutdown: %v", env.manager.ports.Used())
	}
	if _, err := env.manager.Start(ctx, api.StartInstanceRequest{Core: "paper"}); err == nil {
		t.Fatal("expected a closed manager to refuse new instances")
	}
	for _, dir := range []string{first.Directory, second.Directory} {
		if _, err := os.Stat(filepath.Join(dir, LogDirName, ConsoleLogName)); err != nil {
			t.Fatalf("console log missing for %s: %v", dir, err)
		}
	}
}

func TestManagerSendCommandRequiresRunningInstance(t *testing.T) {
	env := newTestManager(t, behaviorServer)
	ctx := context.Background()

	if err := env.manager.SendCommand("missing", "list"); err == nil {
		t.Fatal("expected an error for an unknown instance")
	}
	started, err := env.manager.Start(ctx, api.StartInstanceRequest{ID: "paper-1", Core: "paper"})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	logPath := filepath.Join(started.Directory, LogDirName, ConsoleLogName)
	waitFor(t, 10*time.Second, "first boot", func() bool {
		data, readErr := os.ReadFile(logPath)
		return readErr == nil && strings.Contains(string(data), "helper: ready")
	})
	if err := env.manager.SendCommand("paper-1", "list"); err != nil {
		t.Fatalf("send command: %v", err)
	}
	waitFor(t, 5*time.Second, "command in the console log", func() bool {
		data, readErr := os.ReadFile(logPath)
		return readErr == nil && strings.Contains(string(data), "helper: command list")
	})
	if _, err := env.manager.LogPath("paper-1"); err != nil {
		t.Fatalf("log path: %v", err)
	}
	if _, err := env.manager.Stop(ctx, "paper-1"); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if err := env.manager.SendCommand("paper-1", "list"); err == nil {
		t.Fatal("expected an error once the instance stopped")
	}
}

func assertNoStagingFiles(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("readdir %s: %v", dir, err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".deploy-") {
			t.Fatalf("staging file %q left in %s", entry.Name(), dir)
		}
	}
}
