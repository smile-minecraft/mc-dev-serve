package tests

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/smile-minecraft/mc-dev-serve/internal/bench"
	"github.com/smile-minecraft/mc-dev-serve/internal/cli"
	"github.com/smile-minecraft/mc-dev-serve/internal/client"
)

// benchFleetHelperEnv marks the child process that stands in for the
// BloodCraft CLI of the benchmark fleet.
const benchFleetHelperEnv = "MC_DEV_SERVE_TESTS_BENCH_FLEET"

// benchBotLoadCap keeps the stub bot load short, so the integration test stays
// fast while still loading the instance for a measurable part of the run.
const benchBotLoadCap = time.Second

// TestHelperBenchBloodCraftProcess acts as the BloodCraft CLI of the benchmark
// integration test: it loads the instance for half of the run duration and
// reports the bot it drove.
func TestHelperBenchBloodCraftProcess(t *testing.T) {
	if os.Getenv(benchFleetHelperEnv) != "1" {
		return
	}
	os.Exit(runStubBenchBloodCraft())
}

// runStubBenchBloodCraft is the body of the stub benchmark bot.
func runStubBenchBloodCraft() int {
	values := stubBloodCraftFlags(os.Args)
	index := values["--bot-index"]
	port := values["--port"]
	scenario := values["--scenario"]
	duration, err := time.ParseDuration(values["--duration"])
	if err != nil || index == "" || port == "" || scenario == "" {
		fmt.Println("stub bench bot: --port, --scenario, --duration and --bot-index are required")
		return 2
	}
	load := duration / 2
	if load > benchBotLoadCap {
		load = benchBotLoadCap
	}
	time.Sleep(load)
	fmt.Printf("stub bench bot: bot=%s port=%s scenario=%s duration=%s\n", index, port, scenario, values["--duration"])
	return 0
}

// writeStubBenchBloodCraft writes the BloodCraft CLI the benchmark fleet runs.
func writeStubBenchBloodCraft(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "bloodcraft-bench")
	body := strings.Join([]string{
		"#!/bin/sh",
		"export " + benchFleetHelperEnv + "=1",
		fmt.Sprintf("exec %q -test.run=TestHelperBenchBloodCraftProcess -- \"$@\"", os.Args[0]),
		"",
	}, "\n")
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatalf("write stub benchmark bloodcraft: %v", err)
	}
	return path
}

// TestPhase3BenchExclusiveLockAndReport drives the benchmark of one running
// instance: it must run exclusively, refuse to measure while another instance
// competes for the container, report a shared run as not benchmark valid and
// return the compact MSPT, memory, hotspot and Folia exception summary.
func TestPhase3BenchExclusiveLockAndReport(t *testing.T) {
	t.Setenv(helperBenchLogEnv, "1")
	daemon := startTestDaemon(t)
	ops := cli.NewOps(daemon.Client)
	ctx := context.Background()
	if _, err := ops.Start(ctx, cli.StartParams{ID: "paper-1", Core: "paper", MemoryMB: 1024, CPUs: 2}); err != nil {
		t.Fatalf("start paper-1: %v", err)
	}
	script := writeStubBenchBloodCraft(t)

	params := cli.BenchParams{
		Instance:      "paper-1",
		Bots:          3,
		Scenario:      "idle-load",
		Duration:      "2s",
		Profiler:      bench.ProfilerSpark,
		Top:           2,
		Out:           t.TempDir(),
		BloodCraftBin: script,
	}

	result, err := ops.Bench(ctx, params)
	if err != nil {
		t.Fatalf("exclusive bench: %v", err)
	}
	if !result.Exclusive || !result.BenchmarkValid {
		t.Fatalf("exclusive = %v benchmarkValid = %v, want an exclusive valid benchmark", result.Exclusive, result.BenchmarkValid)
	}
	if result.Warning != "" {
		t.Fatalf("an exclusive benchmark reported the warning %q", result.Warning)
	}
	if result.Instance != "paper-1" || result.Core != "paper" {
		t.Fatalf("result instance = %s (%s), want paper-1 (paper)", result.Instance, result.Core)
	}
	if result.Bots != 3 || result.CompletedBots != 3 || result.Scenario != "idle-load" {
		t.Fatalf("result = %+v, want three completed bots of idle-load", result)
	}
	if result.Profiler != bench.ProfilerSpark || result.DurationMs <= 0 {
		t.Fatalf("result profiler = %q durationMs = %v", result.Profiler, result.DurationMs)
	}
	if result.MSPT.P50 <= 0 || result.MSPT.Samples < 1 {
		t.Fatalf("mspt = %+v, want a sampled tick duration", result.MSPT)
	}
	if result.MSPT.P95 < result.MSPT.P50 || result.MSPT.P99 < result.MSPT.P95 || result.MSPT.Max < result.MSPT.P99 {
		t.Fatalf("mspt = %+v, want ordered p50 <= p95 <= p99 <= max", result.MSPT)
	}
	// The daemon reads the resident memory of an instance from procfs, so a
	// platform without procfs reports a neutral zero reading. The trend itself
	// is covered by the unit tests of internal/bench.
	if runtime.GOOS == "linux" && (result.Memory.StartMB <= 0 || result.Memory.Samples < 1) {
		t.Fatalf("memory = %+v, want at least one reading", result.Memory)
	}
	if result.Memory.PeakMB < result.Memory.EndMB || result.Memory.PeakMB < result.Memory.StartMB {
		t.Fatalf("memory = %+v, want peak above start and end", result.Memory)
	}
	if len(result.Hotspots) != 2 {
		t.Fatalf("hotspots = %d, want the Top-2 of the Spark report", len(result.Hotspots))
	}
	if result.Hotspots[0].Method != "net.minecraft.server.level.ServerLevel.tick" {
		t.Fatalf("hottest method = %q, want the Spark flame summary top", result.Hotspots[0].Method)
	}
	if result.Hotspots[0].Source != "spark" || result.Hotspots[0].SelfPercent != 30 || result.Hotspots[0].Samples != 300 {
		t.Fatalf("hottest hotspot = %+v, want the Spark top entry", result.Hotspots[0])
	}
	if len(result.FoliaExceptions) != 2 {
		t.Fatalf("folia exceptions = %+v, want the Top-2 families", result.FoliaExceptions)
	}
	if result.FoliaExceptions[0].Kind != "main-thread-check" || result.FoliaExceptions[0].Count != 2 {
		t.Fatalf("first exception = %+v, want the repeated main thread check", result.FoliaExceptions[0])
	}
	if result.FoliaExceptions[0].File != "RegionizedServer.java" || result.FoliaExceptions[0].Line != 147 {
		t.Fatalf("first exception location = %s:%d, want RegionizedServer.java:147",
			result.FoliaExceptions[0].File, result.FoliaExceptions[0].Line)
	}
	if !filepath.IsAbs(result.ReportPath) {
		t.Fatalf("report path %q is not absolute", result.ReportPath)
	}
	written, err := os.ReadFile(result.ReportPath)
	if err != nil {
		t.Fatalf("read the report file: %v", err)
	}
	var full bench.Report
	if err := json.Unmarshal(written, &full); err != nil {
		t.Fatalf("decode the report file: %v", err)
	}
	if len(full.Hotspots) != len(helperSparkHotspotLines) {
		t.Fatalf("report file hotspots = %d, want the complete list of %d", len(full.Hotspots), len(helperSparkHotspotLines))
	}
	if len(full.FoliaExceptions) != 3 {
		t.Fatalf("report file exceptions = %d, want the complete list of three families", len(full.FoliaExceptions))
	}
	if full.Instance != result.Instance || full.ReportPath != result.ReportPath {
		t.Fatalf("report file = %+v, want the same run as the compact result", full)
	}

	// A second instance sharing the container makes the benchmark invalid.
	if _, err := ops.Start(ctx, cli.StartParams{ID: "pumpkin-1", Core: "pumpkin", MemoryMB: 512, CPUs: 1}); err != nil {
		t.Fatalf("start pumpkin-1: %v", err)
	}
	refused := params
	refused.Out = t.TempDir()
	if _, err := ops.Bench(ctx, refused); err == nil {
		t.Fatal("the benchmark ran while pumpkin-1 competed for the container")
	} else {
		var apiErr *client.Error
		if !errors.As(err, &apiErr) {
			t.Fatalf("bench error = %v, want a daemon conflict", err)
		}
		if apiErr.StatusCode != http.StatusConflict || apiErr.Code != "bench_not_exclusive" {
			t.Fatalf("bench error = %d %s, want 409 bench_not_exclusive", apiErr.StatusCode, apiErr.Code)
		}
		if !strings.Contains(apiErr.Message, "pumpkin-1") {
			t.Fatalf("conflict message %q does not name the competing instance", apiErr.Message)
		}
	}

	shared := params
	shared.Out = t.TempDir()
	shared.AllowShared = true
	sharedResult, err := ops.Bench(ctx, shared)
	if err != nil {
		t.Fatalf("shared bench: %v", err)
	}
	if sharedResult.Exclusive || sharedResult.BenchmarkValid {
		t.Fatalf("shared result exclusive = %v benchmarkValid = %v, want both false",
			sharedResult.Exclusive, sharedResult.BenchmarkValid)
	}
	if !strings.Contains(sharedResult.Warning, "pumpkin-1") {
		t.Fatalf("shared warning = %q, want the competing instance named", sharedResult.Warning)
	}
	if sharedResult.MSPT.P50 <= 0 {
		t.Fatalf("shared mspt = %+v, want the sample it measured", sharedResult.MSPT)
	}

	if _, err := ops.Stop(ctx, cli.StopParams{Instance: "pumpkin-1"}); err != nil {
		t.Fatalf("stop pumpkin-1: %v", err)
	}
	again := params
	again.Out = t.TempDir()
	againResult, err := ops.Bench(ctx, again)
	if err != nil {
		t.Fatalf("exclusive bench after stopping pumpkin-1: %v", err)
	}
	if !againResult.Exclusive || !againResult.BenchmarkValid {
		t.Fatalf("after stopping pumpkin-1 exclusive = %v benchmarkValid = %v, want both true",
			againResult.Exclusive, againResult.BenchmarkValid)
	}
}

// TestPhase3BenchRefusesConcurrentRuns probes the exclusive benchmark lock
// under concurrency: a second benchmark of the same container is refused while
// the first one holds the lock, and the lock is released when it finishes.
func TestPhase3BenchRefusesConcurrentRuns(t *testing.T) {
	t.Setenv(helperBenchLogEnv, "0")
	daemon := startTestDaemon(t)
	ops := cli.NewOps(daemon.Client)
	ctx := context.Background()
	if _, err := ops.Start(ctx, cli.StartParams{ID: "paper-1", Core: "paper", MemoryMB: 1024, CPUs: 2}); err != nil {
		t.Fatalf("start paper-1: %v", err)
	}
	script := writeStubBenchBloodCraft(t)

	params := func() cli.BenchParams {
		return cli.BenchParams{
			Instance:      "paper-1",
			Bots:          1,
			Scenario:      "idle-load",
			Duration:      "2s",
			Profiler:      bench.ProfilerNone,
			Out:           t.TempDir(),
			BloodCraftBin: script,
		}
	}

	type outcome struct {
		result cli.BenchResult
		err    error
	}
	start := make(chan struct{})
	outcomes := make(chan outcome, 2)
	for i := 0; i < 2; i++ {
		go func() {
			<-start
			result, err := ops.Bench(ctx, params())
			outcomes <- outcome{result: result, err: err}
		}()
	}
	close(start)

	succeeded, refused := 0, 0
	for i := 0; i < 2; i++ {
		current := <-outcomes
		if current.err == nil {
			succeeded++
			if !current.result.Exclusive {
				t.Fatalf("the winning benchmark was not exclusive: %+v", current.result)
			}
			continue
		}
		refused++
		var apiErr *client.Error
		if !errors.As(current.err, &apiErr) {
			t.Fatalf("concurrent bench error = %v, want a daemon conflict", current.err)
		}
		if apiErr.StatusCode != http.StatusConflict || apiErr.Code != "bench_lock_conflict" {
			t.Fatalf("concurrent bench error = %d %s, want 409 bench_lock_conflict", apiErr.StatusCode, apiErr.Code)
		}
	}
	if succeeded != 1 || refused != 1 {
		t.Fatalf("concurrent benchmarks succeeded %d and were refused %d, want one of each", succeeded, refused)
	}

	// The lock is free again once the winning run finished.
	after, err := ops.Bench(ctx, params())
	if err != nil {
		t.Fatalf("bench after the concurrent run: %v", err)
	}
	if !after.Exclusive || !after.BenchmarkValid {
		t.Fatalf("bench after the concurrent run exclusive = %v benchmarkValid = %v, want both true",
			after.Exclusive, after.BenchmarkValid)
	}
}

// TestPhase3BenchCLIAndMCPAgree checks that "bench --json" and the
// dev_serve_bench MCP tool expose the same compact schema of one run.
func TestPhase3BenchCLIAndMCPAgree(t *testing.T) {
	t.Setenv(helperBenchLogEnv, "1")
	daemon := startTestDaemon(t)
	ops := cli.NewOps(daemon.Client)
	ctx := context.Background()
	if _, err := ops.Start(ctx, cli.StartParams{ID: "paper-1", Core: "paper", MemoryMB: 1024, CPUs: 2}); err != nil {
		t.Fatalf("start paper-1: %v", err)
	}
	script := writeStubBenchBloodCraft(t)

	cliOut := t.TempDir()
	cliDocument := runBenchCLIJSON(t, daemon.URL,
		"bench", "paper-1",
		"--bots", "2",
		"--scenario", "idle-load",
		"--duration", "2s",
		"--profiler", "spark",
		"--top", "2",
		"--out", cliOut,
		"--bloodcraft-bin", script,
	)
	mcpDocument := runMCPTool(t, daemon.URL, "dev_serve_bench", map[string]any{
		"instance":      "paper-1",
		"bots":          2,
		"scenario":      "idle-load",
		"duration":      "2s",
		"profiler":      "spark",
		"top":           2,
		"out":           t.TempDir(),
		"bloodcraftBin": script,
	})

	if len(cliDocument) != len(mcpDocument) {
		t.Fatalf("cli keys %v and mcp keys %v differ", sortedKeys(cliDocument), sortedKeys(mcpDocument))
	}
	for key := range cliDocument {
		if _, ok := mcpDocument[key]; !ok {
			t.Fatalf("the MCP result is missing %q: %v", key, sortedKeys(mcpDocument))
		}
	}
	for _, key := range []string{
		"instance", "core", "bots", "completedBots", "scenario",
		"exclusive", "benchmarkValid", "profiler", "hotspots", "foliaExceptions",
	} {
		left, _ := json.Marshal(cliDocument[key])
		right, _ := json.Marshal(mcpDocument[key])
		if string(left) != string(right) {
			t.Fatalf("field %s differs: cli %s, mcp %s", key, left, right)
		}
	}
	for _, key := range []string{"mspt", "memory"} {
		left, _ := cliDocument[key].(map[string]any)
		right, _ := mcpDocument[key].(map[string]any)
		if len(left) == 0 || len(left) != len(right) {
			t.Fatalf("%s keys = %v in the cli result and %v in the MCP result", key, sortedKeys(left), sortedKeys(right))
		}
	}
	mspt, _ := cliDocument["mspt"].(map[string]any)
	for _, key := range []string{"p50", "p95", "p99", "max", "avg", "samples"} {
		if _, ok := mspt[key]; !ok {
			t.Fatalf("the mspt summary carries no %q: %v", key, sortedKeys(mspt))
		}
	}
	memory, _ := cliDocument["memory"].(map[string]any)
	for _, key := range []string{"startMb", "peakMb", "endMb", "deltaMb", "samples"} {
		if _, ok := memory[key]; !ok {
			t.Fatalf("the memory trend carries no %q: %v", key, sortedKeys(memory))
		}
	}
	cliHotspots, _ := cliDocument["hotspots"].([]any)
	if len(cliHotspots) != 2 {
		t.Fatalf("hotspots = %d, want the Top-2 Spark entries", len(cliHotspots))
	}
	cliExceptions, _ := cliDocument["foliaExceptions"].([]any)
	if len(cliExceptions) != 2 {
		t.Fatalf("foliaExceptions = %d, want the Top-2 families", len(cliExceptions))
	}
	for _, document := range []map[string]any{cliDocument, mcpDocument} {
		path, _ := document["reportPath"].(string)
		if path == "" {
			t.Fatal("the result carries no reportPath")
		}
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("stat the report %s: %v", path, err)
		}
	}
}

// runBenchCLIJSON runs one bench command with --json and returns the decoded
// document.
func runBenchCLIJSON(t *testing.T, daemonURL string, args ...string) map[string]any {
	t.Helper()
	var out, errOut strings.Builder
	full := append(append([]string{}, args...), "--daemon-url", daemonURL, "--json")
	code := cli.Run(context.Background(), full, cli.Options{Version: "e2e", Stdout: &out, Stderr: &errOut})
	if code != 0 {
		t.Fatalf("cli %v exit code = %d, stderr: %s", args, code, errOut.String())
	}
	if errOut.Len() != 0 {
		t.Fatalf("cli %v wrote to stderr: %q", args, errOut.String())
	}
	var document map[string]any
	if err := json.Unmarshal([]byte(out.String()), &document); err != nil {
		t.Fatalf("cli %v printed invalid JSON %q: %v", args, out.String(), err)
	}
	return document
}
