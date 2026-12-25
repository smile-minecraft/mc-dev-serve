package bench_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smile-minecraft/mc-dev-serve/internal/api"
	"github.com/smile-minecraft/mc-dev-serve/internal/bench"
	"github.com/smile-minecraft/mc-dev-serve/internal/profiler"
)

// stubLocker records the acquire and release calls of one engine run.
type stubLocker struct {
	mu       sync.Mutex
	requests []api.BenchLockRequest
	released []string
	response api.BenchLockResponse
	err      error
}

func (l *stubLocker) Acquire(_ context.Context, req api.BenchLockRequest) (api.BenchLockResponse, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.requests = append(l.requests, req)
	if l.err != nil {
		return api.BenchLockResponse{}, l.err
	}
	response := l.response
	if response.Token == "" {
		response.Token = "bench-token"
	}
	if response.Instance == "" {
		response.Instance = req.Instance
	}
	if response.ActiveInstances == nil {
		response.ActiveInstances = []string{}
	}
	return response, nil
}

func (l *stubLocker) Release(_ context.Context, token string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.released = append(l.released, token)
	return nil
}

func (l *stubLocker) acquireCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.requests)
}

func (l *stubLocker) releaseCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.released)
}

// stubFleet answers one bot fleet run without spawning a client. Like a real
// fleet it loads the instance for the whole run duration, so the sampler gets
// a series instead of one reading.
type stubFleet struct {
	mu       sync.Mutex
	requests []bench.FleetRequest
	err      error
}

func (f *stubFleet) Run(ctx context.Context, req bench.FleetRequest) (bench.BotFleetRun, error) {
	f.mu.Lock()
	f.requests = append(f.requests, req)
	err := f.err
	f.mu.Unlock()
	if err != nil {
		return bench.BotFleetRun{Bots: req.Bots}, err
	}
	select {
	case <-time.After(req.Duration):
		return bench.BotFleetRun{Bots: req.Bots, Completed: req.Bots, Output: "load done"}, nil
	case <-ctx.Done():
		return bench.BotFleetRun{Bots: req.Bots}, ctx.Err()
	}
}

// stubCollector replays a memory and MSPT series, canned profiler output and
// one log, so the engine can be tested without a server process.
type stubCollector struct {
	mu            sync.Mutex
	memoryCalls   int
	msptCalls     int
	memoryStartMB float64
	memoryStepMB  float64
	msptStart     float64
	msptStep      float64
	sparkText     string
	tpsText       string
	jfrText       string
	logText       string
	commands      []string
}

func (c *stubCollector) Memory(_ context.Context, _ string) (float64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.memoryCalls++
	return c.memoryStartMB + c.memoryStepMB*float64(c.memoryCalls-1), nil
}

func (c *stubCollector) MSPT(_ context.Context, _ string) (float64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.msptCalls++
	return c.msptStart + c.msptStep*float64(c.msptCalls-1), nil
}

func (c *stubCollector) Command(_ context.Context, _ string, command string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.commands = append(c.commands, command)
	switch command {
	case bench.SparkProfilerCommand:
		return c.sparkText, nil
	case bench.SparkTPSCommand:
		return c.tpsText, nil
	case bench.JFRPrintCommand:
		return c.jfrText, nil
	default:
		return "", nil
	}
}

func (c *stubCollector) Logs(_ context.Context, _ string, _ int) (string, error) {
	return c.logText, nil
}

func TestEngineRunProducesCompactReport(t *testing.T) {
	locker := &stubLocker{response: api.BenchLockResponse{Exclusive: true, BenchmarkValid: true}}
	fleet := &stubFleet{}
	collector := &stubCollector{
		memoryStartMB: 512,
		memoryStepMB:  64,
		msptStart:     10,
		msptStep:      5,
		sparkText: strings.Join([]string{
			"net.minecraft.server.level.ServerLevel.tick 30.0% 50.0% (300 samples)",
			"net.minecraft.world.entity.Entity.tick 20.0% 25.0% (200 samples)",
			"io.papermc.paper.threadedregions.RegionizedServer.tick 5.0% 5.0% (50 samples)",
		}, "\n"),
		logText: strings.Join([]string{
			"[12:00:01] [Region Scheduler Thread #0/ERROR]: java.lang.IllegalStateException: Thread failed main thread check: a",
			"[12:00:02] [Region Scheduler Thread #0/ERROR]: java.lang.IllegalStateException: Thread failed main thread check: a",
			"[12:00:03] [Server thread/WARN]: java.lang.UnsupportedOperationException: Asynchronously accessing the world of another region",
			"[12:00:04] [Region Scheduler Thread #1/WARN]: Not executing on the region tick thread",
		}, "\n"),
	}
	outDir := t.TempDir()
	report, err := bench.New().Run(context.Background(), bench.Config{
		Instance:       "paper-1",
		Core:           "paper",
		Port:           25565,
		Bots:           4,
		Scenario:       "idle-load",
		Duration:       80 * time.Millisecond,
		Profiler:       bench.ProfilerSpark,
		TopN:           2,
		OutDir:         outDir,
		SampleInterval: 10 * time.Millisecond,
		Locker:         locker,
		Fleet:          fleet,
		Collector:      collector,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	if locker.acquireCount() != 1 || locker.releaseCount() != 1 {
		t.Fatalf("lock calls: acquired %d released %d, want one of each", locker.acquireCount(), locker.releaseCount())
	}
	if got := locker.requests[0]; got.Instance != "paper-1" || got.AllowShared {
		t.Fatalf("lock request = %+v, want an exclusive lock of paper-1", got)
	}
	if len(fleet.requests) != 1 || fleet.requests[0].Port != 25565 || fleet.requests[0].Bots != 4 {
		t.Fatalf("fleet requests = %+v, want one run against port 25565 with 4 bots", fleet.requests)
	}
	if fleet.requests[0].Scenario != "idle-load" || fleet.requests[0].Duration != 80*time.Millisecond {
		t.Fatalf("fleet request = %+v, want the configured scenario and duration", fleet.requests[0])
	}

	if report.Instance != "paper-1" || report.Core != "paper" || report.Bots != 4 || report.CompletedBots != 4 {
		t.Fatalf("report identity = %+v", report)
	}
	if !report.Exclusive || !report.BenchmarkValid {
		t.Fatalf("exclusive = %v benchmarkValid = %v, want both true", report.Exclusive, report.BenchmarkValid)
	}
	if report.MSPT.Samples < 2 {
		t.Fatalf("mspt samples = %d, want at least two", report.MSPT.Samples)
	}
	if report.MSPT.P50 < 10 || report.MSPT.P95 < report.MSPT.P50 || report.MSPT.Max < report.MSPT.P95 {
		t.Fatalf("mspt = %+v, want ordered percentiles from the sampled series", report.MSPT)
	}
	if report.Memory.Samples < 2 {
		t.Fatalf("memory samples = %d, want at least two", report.Memory.Samples)
	}
	if report.Memory.StartMB != 512 || report.Memory.EndMB <= report.Memory.StartMB || report.Memory.DeltaMB <= 0 {
		t.Fatalf("memory = %+v, want a growing trend from 512MB", report.Memory)
	}
	if report.Memory.PeakMB < report.Memory.EndMB {
		t.Fatalf("memory = %+v, peak must not be below end", report.Memory)
	}
	if len(report.Hotspots) != 2 {
		t.Fatalf("hotspots = %d, want the Top-2 of three", len(report.Hotspots))
	}
	if report.Hotspots[0].Method != "net.minecraft.server.level.ServerLevel.tick" || report.Hotspots[0].Source != profiler.SourceSpark {
		t.Fatalf("first hotspot = %+v", report.Hotspots[0])
	}
	if len(report.FoliaExceptions) != 2 {
		t.Fatalf("folia exceptions = %d, want the Top-2 of three", len(report.FoliaExceptions))
	}
	if report.FoliaExceptions[0].Kind != profiler.FoliaKindMainThreadCheck || report.FoliaExceptions[0].Count != 2 {
		t.Fatalf("first exception = %+v, want the repeated main-thread-check", report.FoliaExceptions[0])
	}

	if !filepath.IsAbs(report.ReportPath) {
		t.Fatalf("report path %q is not absolute", report.ReportPath)
	}
	if filepath.Dir(report.ReportPath) != outDir {
		t.Fatalf("report path %q is outside the output directory %q", report.ReportPath, outDir)
	}
	written, err := os.ReadFile(report.ReportPath)
	if err != nil {
		t.Fatalf("read report: %v", err)
	}
	var full bench.Report
	if err := json.Unmarshal(written, &full); err != nil {
		t.Fatalf("decode the report: %v", err)
	}
	if len(full.Hotspots) != 3 {
		t.Fatalf("report file hotspots = %d, want the complete list of three", len(full.Hotspots))
	}
	if len(full.FoliaExceptions) != 3 {
		t.Fatalf("report file exceptions = %d, want the complete list of three", len(full.FoliaExceptions))
	}
	if full.ReportPath != report.ReportPath || full.Instance != "paper-1" {
		t.Fatalf("report file identity = %+v, want the same report", full)
	}
}

func TestEngineFallsBackToJFRInAutoMode(t *testing.T) {
	collector := &stubCollector{
		memoryStartMB: 512,
		memoryStepMB:  32,
		msptStart:     8,
		msptStep:      2,
		sparkText:     "",
		tpsText:       "Tick durations (min/med/95%ile/max ms) from last 5s, 1m:\n * 2.5/4.25/6.5/11.5",
		jfrText: strings.Join([]string{
			"jdk.ExecutionSample {",
			"  stackTrace = [",
			"    net.minecraft.server.MinecraftServer.tickServer(MinecraftServer.java:1234)",
			"  ]",
			"}",
		}, "\n"),
	}
	report, err := bench.New().Run(context.Background(), bench.Config{
		Instance:       "paper-1",
		Core:           "paper",
		Port:           25565,
		Bots:           1,
		Duration:       40 * time.Millisecond,
		Profiler:       bench.ProfilerAuto,
		OutDir:         t.TempDir(),
		SampleInterval: 10 * time.Millisecond,
		Locker:         &stubLocker{response: api.BenchLockResponse{Exclusive: true, BenchmarkValid: true}},
		Fleet:          &stubFleet{},
		Collector:      collector,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(report.Hotspots) != 1 || report.Hotspots[0].Source != profiler.SourceJFR {
		t.Fatalf("hotspots = %+v, want the JFR fallback hotspot", report.Hotspots)
	}
	if report.Hotspots[0].Method != "net.minecraft.server.MinecraftServer.tickServer" {
		t.Fatalf("hotspot = %+v, want the top JFR frame", report.Hotspots[0])
	}
}

func TestEngineUsesSparkTPSFallbackWithoutSamples(t *testing.T) {
	collector := &stubCollector{
		memoryStartMB: 256,
		memoryStepMB:  16,
		msptStart:     0,
		msptStep:      0,
		tpsText: strings.Join([]string{
			"TPS from last 5s, 1m, 5m:",
			" * 20.0, 20.0, 20.0",
			"Tick durations (min/med/95%ile/max ms) from last 5s, 1m:",
			" * 2.5/4.25/6.5/11.5",
		}, "\n"),
		sparkText: "",
	}
	report, err := bench.New().Run(context.Background(), bench.Config{
		Instance:       "paper-1",
		Port:           25565,
		Bots:           1,
		Duration:       30 * time.Millisecond,
		Profiler:       bench.ProfilerSpark,
		OutDir:         t.TempDir(),
		SampleInterval: 10 * time.Millisecond,
		Locker:         &stubLocker{response: api.BenchLockResponse{Exclusive: true, BenchmarkValid: true}},
		Fleet:          &stubFleet{},
		Collector:      collector,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if report.MSPT.P50 != 4.25 || report.MSPT.P95 != 6.5 || report.MSPT.Max != 11.5 {
		t.Fatalf("mspt = %+v, want the tick duration of the Spark tps report", report.MSPT)
	}
}

func TestEngineReportsSharedLockAsNotBenchmarkValid(t *testing.T) {
	locker := &stubLocker{response: api.BenchLockResponse{
		Exclusive:       false,
		BenchmarkValid:  false,
		ActiveInstances: []string{"pumpkin-1"},
		Warning:         "shared benchmark: pumpkin-1 is still active",
	}}
	report, err := bench.New().Run(context.Background(), bench.Config{
		Instance:       "paper-1",
		Port:           25565,
		Bots:           1,
		Duration:       30 * time.Millisecond,
		Profiler:       bench.ProfilerNone,
		AllowShared:    true,
		OutDir:         t.TempDir(),
		SampleInterval: 10 * time.Millisecond,
		Locker:         locker,
		Fleet:          &stubFleet{},
		Collector:      &stubCollector{memoryStartMB: 300, memoryStepMB: 10, msptStart: 5, msptStep: 1},
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !locker.requests[0].AllowShared {
		t.Fatalf("lock request = %+v, want allowShared", locker.requests[0])
	}
	if report.Exclusive || report.BenchmarkValid {
		t.Fatalf("exclusive = %v benchmarkValid = %v, want both false", report.Exclusive, report.BenchmarkValid)
	}
	if report.Warning == "" {
		t.Fatal("a shared benchmark must carry the warning of the lock")
	}
	if len(report.Hotspots) != 0 {
		t.Fatalf("profiler none returned hotspots %+v", report.Hotspots)
	}
}

func TestEngineRefusesBenchmarkWithoutExclusiveLock(t *testing.T) {
	locker := &stubLocker{err: errors.New("409 Conflict: bench_not_exclusive: pumpkin-1 is still active")}
	fleet := &stubFleet{}
	_, err := bench.New().Run(context.Background(), bench.Config{
		Instance:  "paper-1",
		Port:      25565,
		Bots:      1,
		Duration:  20 * time.Millisecond,
		OutDir:    t.TempDir(),
		Locker:    locker,
		Fleet:     fleet,
		Collector: &stubCollector{memoryStartMB: 300, msptStart: 5},
	})
	if err == nil {
		t.Fatal("Run succeeded although the exclusive lock was refused")
	}
	if !strings.Contains(err.Error(), "bench_not_exclusive") {
		t.Fatalf("error = %v, want the lock refusal", err)
	}
	if len(fleet.requests) != 0 {
		t.Fatalf("fleet ran %d times without the lock", len(fleet.requests))
	}
	if locker.releaseCount() != 0 {
		t.Fatalf("released %d times although the lock was never acquired", locker.releaseCount())
	}
}

func TestEngineReleasesLockOnFleetFailureAndCancellation(t *testing.T) {
	cases := []struct {
		name     string
		fleet    *stubFleet
		cancelAt time.Duration
	}{
		{name: "fleet failure", fleet: &stubFleet{err: errors.New("bloodcraft exited 1")}},
		{name: "cancelled run", fleet: &stubFleet{}, cancelAt: 20 * time.Millisecond},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if testCase.cancelAt > 0 {
				go func() {
					time.Sleep(testCase.cancelAt)
					cancel()
				}()
			}
			locker := &stubLocker{response: api.BenchLockResponse{Exclusive: true, BenchmarkValid: true}}
			duration := 20 * time.Millisecond
			if testCase.cancelAt > 0 {
				duration = 2 * time.Second
			}
			_, err := bench.New().Run(ctx, bench.Config{
				Instance:       "paper-1",
				Port:           25565,
				Bots:           1,
				Duration:       duration,
				OutDir:         t.TempDir(),
				SampleInterval: 10 * time.Millisecond,
				Locker:         locker,
				Fleet:          testCase.fleet,
				Collector:      &stubCollector{memoryStartMB: 300, msptStart: 5},
			})
			if err == nil {
				t.Fatal("Run succeeded although the fleet failed")
			}
			if locker.acquireCount() != 1 || locker.releaseCount() != 1 {
				t.Fatalf("acquired %d released %d, want the lock given back on failure", locker.acquireCount(), locker.releaseCount())
			}
		})
	}
}

func TestEngineRejectsInvalidConfig(t *testing.T) {
	base := func() bench.Config {
		return bench.Config{
			Instance:  "paper-1",
			Port:      25565,
			Bots:      1,
			Duration:  20 * time.Millisecond,
			Locker:    &stubLocker{},
			Fleet:     &stubFleet{},
			Collector: &stubCollector{memoryStartMB: 300, msptStart: 5},
		}
	}
	cases := map[string]func(*bench.Config){
		"missing instance":  func(cfg *bench.Config) { cfg.Instance = " " },
		"missing port":      func(cfg *bench.Config) { cfg.Port = 0 },
		"negative bots":     func(cfg *bench.Config) { cfg.Bots = -1 },
		"negative top":      func(cfg *bench.Config) { cfg.TopN = -3 },
		"unknown profiler":  func(cfg *bench.Config) { cfg.Profiler = "async" },
		"missing locker":    func(cfg *bench.Config) { cfg.Locker = nil },
		"missing fleet":     func(cfg *bench.Config) { cfg.Fleet = nil },
		"missing collector": func(cfg *bench.Config) { cfg.Collector = nil },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := base()
			mutate(&cfg)
			if _, err := bench.New().Run(context.Background(), cfg); err == nil {
				t.Fatal("Run accepted an invalid configuration")
			}
		})
	}
}

func TestNormalizeProfiler(t *testing.T) {
	cases := map[string]string{
		"":        bench.ProfilerAuto,
		"auto":    bench.ProfilerAuto,
		" SPARK ": bench.ProfilerSpark,
		"jfr":     bench.ProfilerJFR,
		"none":    bench.ProfilerNone,
	}
	for input, want := range cases {
		got, err := bench.NormalizeProfiler(input)
		if err != nil {
			t.Fatalf("NormalizeProfiler(%q): %v", input, err)
		}
		if got != want {
			t.Fatalf("NormalizeProfiler(%q) = %q, want %q", input, got, want)
		}
	}
	if _, err := bench.NormalizeProfiler("async-profiler"); err == nil {
		t.Fatal("NormalizeProfiler accepted an unknown mode")
	}
}

func TestBloodCraftFleetRunnerValidatesRequest(t *testing.T) {
	runner := bench.NewBloodCraftFleetRunner("")
	if runner.Bin == "" {
		t.Fatal("the fleet runner resolved no BloodCraft CLI")
	}
	cases := map[string]bench.FleetRequest{
		"no bots":     {Port: 25565, Bots: 0, Scenario: "idle-load", Duration: time.Second},
		"no port":     {Port: 0, Bots: 1, Scenario: "idle-load", Duration: time.Second},
		"no scenario": {Port: 25565, Bots: 1, Scenario: " ", Duration: time.Second},
		"no duration": {Port: 25565, Bots: 1, Scenario: "idle-load", Duration: 0},
	}
	for name, req := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := runner.Run(context.Background(), req); err == nil {
				t.Fatal("Run accepted an invalid fleet request")
			}
		})
	}
}

func TestBloodCraftFleetRunnerSpawnsOneClientPerBot(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "bloodcraft-stub.sh")
	script := "#!/bin/sh\necho \"bot $*\"\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Skipf("cannot write an executable stub in this environment: %v", err)
	}
	runner := bench.NewBloodCraftFleetRunner(bin)
	run, err := runner.Run(context.Background(), bench.FleetRequest{
		Host:     "127.0.0.1",
		Port:     25565,
		Bots:     3,
		Scenario: "idle-load",
		Duration: time.Second,
		OutDir:   t.TempDir(),
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if run.Bots != 3 || run.Completed != 3 {
		t.Fatalf("fleet run = %+v, want three completed bots", run)
	}
	if strings.Count(run.Output, "bot run") != 3 {
		t.Fatalf("output = %q, want one run line per bot", run.Output)
	}
	if !strings.Contains(run.Output, "--bot-index 2") {
		t.Fatalf("output = %q, want the last bot index", run.Output)
	}
	if !strings.Contains(run.Output, "--duration 1s") {
		t.Fatalf("output = %q, want the run duration passed through", run.Output)
	}
}
