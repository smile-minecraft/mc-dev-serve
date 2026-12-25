package tests

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smile-minecraft/mc-dev-serve/internal/api"
	"github.com/smile-minecraft/mc-dev-serve/internal/cli"
	"github.com/smile-minecraft/mc-dev-serve/internal/packhost"
	"github.com/smile-minecraft/mc-dev-serve/internal/world"
)

// worktree is one isolated git worktree, the unit of parallel agent work. One
// container serves all of them, so the test below proves the daemon keeps
// ports, worlds, plugins and resource packs of every worktree apart.
type worktree struct {
	name string
	dir  string
	// git reports whether the directory is a real git worktree. It is false
	// when git is unavailable and the fixture falls back to a plain directory.
	git bool
}

// worktreeSpec describes the instance one worktree builds and runs.
type worktreeSpec struct {
	name          string
	id            string
	core          string
	version       string
	memoryMB      int
	cpus          int
	packPayload   []byte
	pluginName    string
	pluginPayload []byte
}

// worktreeFixture is one prepared worktree: its pack manifest, its plugin jar
// and the instance it started on the shared daemon.
type worktreeFixture struct {
	worktree     worktree
	spec         worktreeSpec
	digest       string
	manifestPath string
	pluginPath   string
	started      cli.StartResult
}

// id is the instance id of the fixture.
func (f *worktreeFixture) id() string { return f.started.Instance.ID }

// directory is the isolated instance directory of the fixture.
func (f *worktreeFixture) directory() string { return f.started.Instance.Directory }

// TestPhase3ParallelWorktrees runs three git worktrees through one daemon and
// asserts that their ports, worlds, plugins and resource packs never collide:
// every worktree hosts its own pack, deploys its own plugin jar, runs console
// commands, and a reset of one instance leaves the other two untouched.
func TestPhase3ParallelWorktrees(t *testing.T) {
	d := startTestDaemon(t)
	ops := cli.NewOps(d.Client)
	ctx := context.Background()

	specs := []worktreeSpec{
		{
			name:          "wt-1",
			id:            "wt1-paper",
			core:          "paper",
			version:       "1.21.4",
			memoryMB:      1024,
			cpus:          2,
			packPayload:   []byte("PK\x03\x04wt-1-resource-pack"),
			pluginName:    "BloodCraft.jar",
			pluginPayload: []byte("PK\x03\x04wt-1-plugin"),
		},
		{
			name:          "wt-2",
			id:            "wt2-folia",
			core:          "folia",
			version:       "1.21.4",
			memoryMB:      768,
			cpus:          2,
			packPayload:   []byte("PK\x03\x04wt-2-resource-pack-with-a-longer-payload"),
			pluginName:    "BloodCraft.jar",
			pluginPayload: []byte("PK\x03\x04wt-2-plugin"),
		},
		{
			name:          "wt-3",
			id:            "wt3-pumpkin",
			core:          "pumpkin",
			version:       "1.21.4",
			memoryMB:      512,
			cpus:          1,
			packPayload:   []byte("PK\x03\x04wt-3-resource-pack"),
			pluginName:    "BloodCraft.jar",
			pluginPayload: []byte("PK\x03\x04wt-3-plugin"),
		},
	}

	worktrees := newWorktrees(t, specs)
	fixtures := make([]worktreeFixture, len(specs))
	for i, spec := range specs {
		fixtures[i] = buildWorktreeFixture(t, worktrees[i], spec)
	}

	// 1. All three worktrees start their instance on the same daemon at once.
	startInstancesConcurrently(t, ctx, ops, fixtures)
	assertIsolatedInstances(t, fixtures)
	assertHostedPacks(t, d.URL, fixtures)

	// 2. Every worktree deploys the plugin jar it built itself.
	deployPluginsConcurrently(t, ctx, ops, fixtures)

	// 3. Console commands and log summaries run concurrently as well.
	runConsoleConcurrently(t, ctx, ops, fixtures)

	// 4. A world marker per worktree proves the worlds stay private.
	markers := make([]string, len(fixtures))
	for i := range fixtures {
		markers[i] = writeWorldMarker(t, &fixtures[i])
	}
	levelFiles := make([]string, len(fixtures))
	for i := range fixtures {
		levelFiles[i] = filepath.Join(fixtures[i].directory(), world.WorldDirName, "level.dat")
	}
	before := make([]worldSnapshot, len(fixtures))
	for i := range fixtures {
		before[i] = readWorldSnapshot(t, markers[i], levelFiles[i])
	}

	// 5. Reset wt-1 while wt-2 keeps answering console commands.
	resetResults := make([]cli.ResetResult, 1)
	stepErrs := make([]error, 2)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		resetResults[0], stepErrs[0] = ops.Reset(ctx, cli.ResetParams{Instance: fixtures[0].id()})
	}()
	go func() {
		defer wg.Done()
		_, stepErrs[1] = ops.Exec(ctx, cli.ExecParams{
			Instance:  fixtures[1].id(),
			Command:   "say wt-2-during-reset",
			Transport: api.TransportStdin,
			Timeout:   "15s",
		})
	}()
	wg.Wait()
	for i, err := range stepErrs {
		if err != nil {
			t.Fatalf("reset step %d: %v", i, err)
		}
	}

	reset := resetResults[0]
	if reset.Instance.State != api.InstanceStateRunning {
		t.Fatalf("wt-1 state after reset = %s, want running", reset.Instance.State)
	}
	if reset.RestoreDurationMs <= 0 || reset.RestoreDurationMs >= 500 {
		t.Fatalf("wt-1 restore duration = %.3f ms, want a positive value below 500 ms", reset.RestoreDurationMs)
	}
	if reset.Instance.Port != fixtures[0].started.Instance.Port || reset.Instance.RconPort != fixtures[0].started.Instance.RconPort {
		t.Fatalf("wt-1 ports after reset = %d/%d, want %d/%d", reset.Instance.Port, reset.Instance.RconPort,
			fixtures[0].started.Instance.Port, fixtures[0].started.Instance.RconPort)
	}

	// The reset world of wt-1 is clean again: the dirty marker is gone and the
	// restarted server writes a fresh level into the restored world.
	if _, err := os.Stat(markers[0]); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("wt-1 world marker survived the reset (stat error %v)", err)
	}
	waitFor(t, 15*time.Second, "the wt-1 level after the reset", func() bool {
		_, err := os.Stat(levelFiles[0])
		return err == nil
	})
	if _, err := os.Stat(markers[0]); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("wt-1 world marker reappeared after the reset (stat error %v)", err)
	}

	// The other two worktrees kept their world, their process and their ports.
	for i := 1; i < len(fixtures); i++ {
		after := readWorldSnapshot(t, markers[i], levelFiles[i])
		if after != before[i] {
			t.Fatalf("%s world changed after the wt-1 reset: before %+v, after %+v", fixtures[i].id(), before[i], after)
		}
		view, err := d.Client.GetInstance(ctx, fixtures[i].id())
		if err != nil {
			t.Fatalf("get %s: %v", fixtures[i].id(), err)
		}
		if view.State != api.InstanceStateRunning {
			t.Fatalf("%s state = %s after the wt-1 reset, want running", fixtures[i].id(), view.State)
		}
		if view.PID != fixtures[i].started.Instance.PID {
			t.Fatalf("%s pid = %d after the wt-1 reset, want %d", fixtures[i].id(), view.PID, fixtures[i].started.Instance.PID)
		}
		if view.Port != fixtures[i].started.Instance.Port || view.RconPort != fixtures[i].started.Instance.RconPort {
			t.Fatalf("%s ports after the wt-1 reset = %d/%d, want %d/%d", fixtures[i].id(), view.Port, view.RconPort,
				fixtures[i].started.Instance.Port, fixtures[i].started.Instance.RconPort)
		}
	}

	// Every instance is still listed and every pack is still served.
	listed, err := ops.List(ctx)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if listed.Total != len(fixtures) {
		t.Fatalf("list total = %d, want %d", listed.Total, len(fixtures))
	}
	for _, summary := range listed.Instances {
		if summary.State != api.InstanceStateRunning {
			t.Fatalf("%s state = %s after the wt-1 reset, want running", summary.ID, summary.State)
		}
	}
	assertHostedPacks(t, d.URL, fixtures)
}

// worldSnapshot is the world state a reset of another instance must not touch.
type worldSnapshot struct {
	marker string
	level  string
}

// readWorldSnapshot reads the world marker and the level of one instance.
func readWorldSnapshot(t *testing.T, markerPath, levelPath string) worldSnapshot {
	t.Helper()
	marker, err := os.ReadFile(markerPath)
	if err != nil {
		t.Fatalf("read world marker %s: %v", markerPath, err)
	}
	level, err := os.ReadFile(levelPath)
	if err != nil {
		t.Fatalf("read level %s: %v", levelPath, err)
	}
	return worldSnapshot{marker: string(marker), level: string(level)}
}

// writeWorldMarker writes a dirty file into the world of one instance and
// returns its path.
func writeWorldMarker(t *testing.T, fixture *worktreeFixture) string {
	t.Helper()
	path := filepath.Join(fixture.directory(), world.WorldDirName, "worktree-marker.txt")
	if err := os.WriteFile(path, []byte(fixture.id()+"\n"), 0o644); err != nil {
		t.Fatalf("write world marker of %s: %v", fixture.id(), err)
	}
	return path
}

// newWorktrees creates one isolated worktree per spec. It prefers real git
// worktrees created from one fixture repository and falls back to plain
// directories when git is unavailable, so the daemon assertions always run.
func newWorktrees(t *testing.T, specs []worktreeSpec) []worktree {
	t.Helper()
	root := t.TempDir()
	base := filepath.Join(root, "repo")
	if err := os.MkdirAll(base, 0o755); err != nil {
		t.Fatalf("mkdir fixture repo: %v", err)
	}
	if err := os.WriteFile(filepath.Join(base, "README.md"), []byte("# parallel worktree fixture\n"), 0o644); err != nil {
		t.Fatalf("write fixture file: %v", err)
	}
	gitReady := initGitRepo(base) == nil
	if !gitReady {
		t.Log("git worktrees unavailable; the parallel test uses plain directories")
	}

	worktrees := make([]worktree, len(specs))
	for i, spec := range specs {
		dir := filepath.Join(root, spec.name)
		isGit := false
		if gitReady {
			if err := runGit(base, "worktree", "add", "-b", spec.name, dir); err != nil {
				t.Logf("git worktree add %s failed (%v); falling back to a plain directory", spec.name, err)
				gitReady = false
			} else {
				isGit = true
			}
		}
		if isGit {
			// A linked worktree carries a .git file that points at the fixture
			// repository, which is what git worktree add writes.
			if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
				t.Fatalf("%s is not a linked git worktree: %v", spec.name, err)
			}
		}
		if !isGit {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatalf("mkdir %s: %v", spec.name, err)
			}
			if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# "+spec.name+"\n"), 0o644); err != nil {
				t.Fatalf("write %s fixture: %v", spec.name, err)
			}
		}
		worktrees[i] = worktree{name: spec.name, dir: dir, git: isGit}
	}
	return worktrees
}

// initGitRepo turns dir into a repository with one initial commit.
func initGitRepo(dir string) error {
	if err := runGit(dir, "init", "-q"); err != nil {
		return err
	}
	if err := runGit(dir, "add", "-A"); err != nil {
		return err
	}
	return runGit(dir, "commit", "-q", "-m", "test fixture: initial commit")
}

// runGit runs one git command inside dir with an identity the test owns.
func runGit(dir string, args ...string) error {
	git, err := exec.LookPath("git")
	if err != nil {
		return fmt.Errorf("git is not on PATH: %w", err)
	}
	full := append([]string{
		"-C", dir,
		"-c", "user.email=tests@mc-dev-serve.invalid",
		"-c", "user.name=mc-dev-serve tests",
		"-c", "commit.gpgsign=false",
	}, args...)
	output, err := exec.Command(git, full...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(output)))
	}
	return nil
}

// buildWorktreeFixture writes the pack manifest and the plugin jar of one
// worktree inside its own directory and records their digests.
func buildWorktreeFixture(t *testing.T, wt worktree, spec worktreeSpec) worktreeFixture {
	t.Helper()
	fixture := worktreeFixture{
		worktree: wt,
		spec:     spec,
		digest:   sha1Hex(spec.packPayload),
	}
	fixture.manifestPath = writeWorktreePack(t, wt.dir, spec.version, spec.packPayload)

	pluginDir := filepath.Join(wt.dir, "build", "libs")
	if err := os.MkdirAll(pluginDir, 0o755); err != nil {
		t.Fatalf("mkdir plugin dir of %s: %v", wt.name, err)
	}
	fixture.pluginPath = filepath.Join(pluginDir, spec.pluginName)
	if err := os.WriteFile(fixture.pluginPath, spec.pluginPayload, 0o644); err != nil {
		t.Fatalf("write plugin of %s: %v", wt.name, err)
	}
	return fixture
}

// writeWorktreePack writes the mc-asset output of one worktree: a pack archive
// plus the manifest.json that describes it, both inside the worktree.
func writeWorktreePack(t *testing.T, dir, version string, payload []byte) string {
	t.Helper()
	packDir := filepath.Join(dir, "build", "pack")
	if err := os.MkdirAll(packDir, 0o755); err != nil {
		t.Fatalf("mkdir pack dir of %s: %v", dir, err)
	}
	archive := "mc-asset-" + version + ".zip"
	if err := os.WriteFile(filepath.Join(packDir, archive), payload, 0o644); err != nil {
		t.Fatalf("write pack archive of %s: %v", dir, err)
	}
	manifest := fmt.Sprintf("{\n  \"name\": \"BloodCraft Test Pack\",\n  \"version\": %q,\n  \"format\": \"zip\",\n  \"zip\": %q,\n  \"sha1\": %q,\n  \"size\": %d\n}\n",
		version, archive, sha1Hex(payload), len(payload))
	path := filepath.Join(packDir, packhost.ManifestFileName)
	if err := os.WriteFile(path, []byte(manifest), 0o644); err != nil {
		t.Fatalf("write pack manifest of %s: %v", dir, err)
	}
	return path
}

// startInstancesConcurrently starts one instance per worktree at the same time.
func startInstancesConcurrently(t *testing.T, ctx context.Context, ops *cli.Ops, fixtures []worktreeFixture) {
	t.Helper()
	errs := make([]error, len(fixtures))
	var wg sync.WaitGroup
	for i := range fixtures {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			fixtures[i].started, errs[i] = ops.Start(ctx, cli.StartParams{
				ID:       fixtures[i].spec.id,
				Core:     fixtures[i].spec.core,
				Version:  fixtures[i].spec.version,
				MemoryMB: fixtures[i].spec.memoryMB,
				CPUs:     fixtures[i].spec.cpus,
				Pack:     fixtures[i].manifestPath,
			})
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("start %s (%s): %v", fixtures[i].spec.id, fixtures[i].worktree.name, err)
		}
	}
}

// assertIsolatedInstances checks that every worktree got its own ports, its own
// directory and its own quota.
func assertIsolatedInstances(t *testing.T, fixtures []worktreeFixture) {
	t.Helper()
	gamePorts := make(map[int]string, len(fixtures))
	rconPorts := make(map[int]string, len(fixtures))
	dirs := make(map[string]string, len(fixtures))
	for i := range fixtures {
		fixture := &fixtures[i]
		instance := fixture.started.Instance
		if instance.State != api.InstanceStateRunning {
			t.Fatalf("%s state = %s, want running", instance.ID, instance.State)
		}
		if instance.Port == 0 || instance.RconPort == 0 {
			t.Fatalf("%s ports = %d/%d, want an allocated game and RCON port", instance.ID, instance.Port, instance.RconPort)
		}
		if instance.Port == instance.RconPort {
			t.Fatalf("%s uses port %d for both the game and the RCON channel", instance.ID, instance.Port)
		}
		if other, taken := gamePorts[instance.Port]; taken {
			t.Fatalf("%s and %s share the game port %d", instance.ID, other, instance.Port)
		}
		gamePorts[instance.Port] = instance.ID
		if other, taken := rconPorts[instance.RconPort]; taken {
			t.Fatalf("%s and %s share the RCON port %d", instance.ID, other, instance.RconPort)
		}
		rconPorts[instance.RconPort] = instance.ID
		if other, taken := dirs[instance.Directory]; taken {
			t.Fatalf("%s and %s share the directory %s", instance.ID, other, instance.Directory)
		}
		dirs[instance.Directory] = instance.ID
		if !strings.HasSuffix(instance.Directory, string(filepath.Separator)+instance.ID) {
			t.Fatalf("%s directory = %s, want a directory named after the instance", instance.ID, instance.Directory)
		}
		if instance.MemoryMB != fixture.spec.memoryMB || instance.CPUs != fixture.spec.cpus {
			t.Fatalf("%s quota = %d MB / %d cpu, want %d MB / %d cpu", instance.ID,
				instance.MemoryMB, instance.CPUs, fixture.spec.memoryMB, fixture.spec.cpus)
		}
	}
}

// assertHostedPacks checks that every worktree hosts its own resource pack and
// that no instance carries the pack URL of another one.
func assertHostedPacks(t *testing.T, daemonURL string, fixtures []worktreeFixture) {
	t.Helper()
	urls := make(map[string]string, len(fixtures))
	for i := range fixtures {
		fixture := &fixtures[i]
		instance := fixture.started.Instance
		hosted := instance.ResourcePack
		if hosted == nil {
			t.Fatalf("%s hosts no resource pack", instance.ID)
		}
		wantURL := daemonURL + packhost.Path(instance.ID, fixture.digest)
		if hosted.URL != wantURL {
			t.Fatalf("%s pack URL = %s, want %s", instance.ID, hosted.URL, wantURL)
		}
		if hosted.SHA1 != fixture.digest || hosted.Size != len(fixture.spec.packPayload) {
			t.Fatalf("%s pack view = %+v, want sha1 %s and %d bytes", instance.ID, hosted, fixture.digest, len(fixture.spec.packPayload))
		}
		if other, taken := urls[hosted.URL]; taken {
			t.Fatalf("%s and %s share the pack URL %s", instance.ID, other, hosted.URL)
		}
		urls[hosted.URL] = instance.ID
		assertHostedPack(t, hosted.URL, fixture.spec.packPayload)

		if instance.Core == world.CorePumpkin {
			// The non-JVM core keeps its configuration in pumpkin.toml.
			raw, err := os.ReadFile(filepath.Join(instance.Directory, world.PumpkinConfigName))
			if err != nil {
				t.Fatalf("read pumpkin config of %s: %v", instance.ID, err)
			}
			if !strings.Contains(string(raw), fmt.Sprintf("port = %d", instance.Port)) {
				t.Fatalf("%s pumpkin config does not carry its port %d: %s", instance.ID, instance.Port, raw)
			}
		} else {
			assertPropertiesPack(t, instance.Directory, wantURL, fixture.digest)
			raw, err := os.ReadFile(filepath.Join(instance.Directory, world.ServerPropertiesName))
			if err != nil {
				t.Fatalf("read server.properties of %s: %v", instance.ID, err)
			}
			if !strings.Contains(string(raw), fmt.Sprintf("server-port=%d", instance.Port)) {
				t.Fatalf("%s server.properties does not carry its port %d", instance.ID, instance.Port)
			}
			for j := range fixtures {
				if j == i {
					continue
				}
				foreign := packhost.Path(fixtures[j].started.Instance.ID, fixtures[j].digest)
				if strings.Contains(string(raw), foreign) {
					t.Fatalf("%s server.properties carries the pack of %s", instance.ID, fixtures[j].started.Instance.ID)
				}
			}
		}
	}
}

// deployPluginsConcurrently deploys the plugin jar of every worktree at once
// and checks that each instance only ever holds its own jar.
func deployPluginsConcurrently(t *testing.T, ctx context.Context, ops *cli.Ops, fixtures []worktreeFixture) {
	t.Helper()
	deployed := make([]cli.DeploySummary, len(fixtures))
	errs := make([]error, len(fixtures))
	var wg sync.WaitGroup
	for i := range fixtures {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			deployed[i], errs[i] = ops.Deploy(ctx, cli.DeployParams{
				Instance: fixtures[i].id(),
				File:     fixtures[i].pluginPath,
				Kind:     api.DeployKindPlugin,
				Strategy: api.DeployStrategyReload,
			})
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("deploy plugin of %s: %v", fixtures[i].id(), err)
		}
	}

	for i := range fixtures {
		fixture := &fixtures[i]
		summary := deployed[i]
		if summary.Instance != fixture.id() || summary.Kind != api.DeployKindPlugin {
			t.Fatalf("deploy summary of %s = %+v", fixture.id(), summary)
		}
		if summary.Filename != fixture.spec.pluginName || summary.Bytes != len(fixture.spec.pluginPayload) {
			t.Fatalf("deploy of %s = %s (%d bytes), want %s (%d bytes)", fixture.id(),
				summary.Filename, summary.Bytes, fixture.spec.pluginName, len(fixture.spec.pluginPayload))
		}
		pluginsDir := filepath.Join(fixture.directory(), "plugins")
		if !strings.HasPrefix(summary.Path, pluginsDir+string(filepath.Separator)) {
			t.Fatalf("plugin of %s installed at %s, want a file below %s", fixture.id(), summary.Path, pluginsDir)
		}
		entries, err := os.ReadDir(pluginsDir)
		if err != nil {
			t.Fatalf("read plugins dir of %s: %v", fixture.id(), err)
		}
		if len(entries) != 1 || entries[0].Name() != fixture.spec.pluginName {
			t.Fatalf("plugins of %s = %v, want only %s", fixture.id(), pluginNames(entries), fixture.spec.pluginName)
		}
		installed, err := os.ReadFile(summary.Path)
		if err != nil {
			t.Fatalf("read installed plugin of %s: %v", fixture.id(), err)
		}
		if string(installed) != string(fixture.spec.pluginPayload) {
			t.Fatalf("installed plugin of %s = %q, want %q", fixture.id(), installed, fixture.spec.pluginPayload)
		}
		for j := range fixtures {
			if j == i {
				continue
			}
			foreign := filepath.Join(fixtures[j].directory(), "plugins", fixtures[j].spec.pluginName)
			if strings.HasPrefix(summary.Path, fixtures[j].directory()+string(filepath.Separator)) {
				t.Fatalf("plugin of %s was installed into %s", fixture.id(), foreign)
			}
		}
	}
}

// pluginNames lists the file names of one plugins directory.
func pluginNames(entries []os.DirEntry) []string {
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

// runConsoleConcurrently runs one console command and one log summary per
// worktree at the same time.
func runConsoleConcurrently(t *testing.T, ctx context.Context, ops *cli.Ops, fixtures []worktreeFixture) {
	t.Helper()
	outputs := make([]string, len(fixtures))
	logs := make([]cli.LogsResult, len(fixtures))
	errs := make([]error, len(fixtures)*2)
	var wg sync.WaitGroup
	for i := range fixtures {
		wg.Add(2)
		go func(i int) {
			defer wg.Done()
			result, err := ops.Exec(ctx, cli.ExecParams{
				Instance:  fixtures[i].id(),
				Command:   "say " + fixtures[i].id(),
				Transport: api.TransportStdin,
				Timeout:   "15s",
			})
			if err != nil {
				errs[2*i] = err
				return
			}
			outputs[i] = result.Output
		}(i)
		go func(i int) {
			defer wg.Done()
			result, err := ops.Logs(ctx, cli.LogsParams{Instance: fixtures[i].id(), Tail: 5})
			if err != nil {
				errs[2*i+1] = err
				return
			}
			logs[i] = result
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("console step %d: %v", i, err)
		}
	}

	for i := range fixtures {
		want := "helper: command say " + fixtures[i].id()
		if !strings.Contains(outputs[i], want) {
			t.Fatalf("%s exec output = %q, want it to contain %q", fixtures[i].id(), outputs[i], want)
		}
		for j := range fixtures {
			if j == i {
				continue
			}
			if strings.Contains(outputs[i], fixtures[j].id()) {
				t.Fatalf("%s exec output %q carries the console of %s", fixtures[i].id(), outputs[i], fixtures[j].id())
			}
		}
		if logs[i].Instance != fixtures[i].id() {
			t.Fatalf("logs instance = %s, want %s", logs[i].Instance, fixtures[i].id())
		}
		if !strings.HasPrefix(logs[i].RawLogPath, fixtures[i].directory()+string(filepath.Separator)) {
			t.Fatalf("%s raw log path = %q, want a file below %s", fixtures[i].id(), logs[i].RawLogPath, fixtures[i].directory())
		}
	}
}
