// Package bench drives the multi-bot load benchmark of one instance: it takes
// the exclusive benchmark lock, runs a BloodCraft bot fleet against the
// instance port, samples memory and MSPT while the load runs and folds the
// Spark or JFR output into one compact structured report.
package bench

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/smile-minecraft/mc-dev-serve/internal/profiler"
)

// EnvBloodCraftBin overrides the BloodCraft CLI the benchmark drives.
const EnvBloodCraftBin = "BLOODCRAFT_BIN"

// DefaultBloodCraftBin is the CLI looked up on PATH when nothing else is set.
const DefaultBloodCraftBin = "bloodcraft"

// Benchmark defaults. A caller that only names the instance still gets a real
// run, so the CLI and the MCP tool share these values.
const (
	DefaultBots     = 10
	DefaultScenario = "idle-load"
	DefaultDuration = 30 * time.Second
	DefaultTopN     = profiler.DefaultTopN
)

// Profiler modes the benchmark understands.
const (
	// ProfilerAuto prefers Spark and falls back to the JVM Flight Recorder.
	ProfilerAuto = "auto"
	// ProfilerSpark collects a Spark report only.
	ProfilerSpark = "spark"
	// ProfilerJFR collects a JVM Flight Recorder report only.
	ProfilerJFR = "jfr"
	// ProfilerNone skips the profiler and reports samples only.
	ProfilerNone = "none"
)

// Console commands the engine sends to the instance to collect a profiler
// report. A core that does not know the command simply answers nothing, which
// the engine treats as "no profiler report".
const (
	SparkTPSCommand      = "spark tps"
	SparkProfilerCommand = "spark profiler stop"
	JFRPrintCommand      = "jfr print --events jdk.ExecutionSample"
	JFRSummaryCommand    = "jfr summary"
)

// botStartupGrace is the slack a bot process gets on top of the run duration
// for its connect and shutdown.
const botStartupGrace = 15 * time.Second

// FleetRequest describes one multi-bot load run against one instance port.
type FleetRequest struct {
	// Host and Port address the instance under test.
	Host string
	Port int
	// Instance is the id of the instance under test.
	Instance string
	// Bots is how many BloodCraft clients connect at once.
	Bots int
	// Scenario is the load profile the clients replay.
	Scenario string
	// Duration is how long the load lasts.
	Duration time.Duration
	// OutDir receives the per bot metrics files.
	OutDir string
	// BotTimeout bounds one client process; zero derives it from Duration.
	BotTimeout time.Duration
}

// BotFleetRun reports what the fleet did.
type BotFleetRun struct {
	Bots       int     `json:"bots"`
	Completed  int     `json:"completed"`
	DurationMs float64 `json:"durationMs"`
	Output     string  `json:"output,omitempty"`
}

// BotFleetRunner drives the bot fleet. The engine only talks to this
// interface, so a test injects a stub fleet instead of spawning clients.
type BotFleetRunner interface {
	Run(ctx context.Context, req FleetRequest) (BotFleetRun, error)
}

// BloodCraftFleetRunner starts one BloodCraft client per bot and drives them
// concurrently for the whole duration of the run.
type BloodCraftFleetRunner struct {
	// Bin is the BloodCraft CLI to execute.
	Bin string
	// Args are extra arguments placed before the standard ones.
	Args []string
}

// NewBloodCraftFleetRunner resolves the BloodCraft CLI from an explicit path,
// the BLOODCRAFT_BIN environment variable or the PATH lookup of "bloodcraft".
func NewBloodCraftFleetRunner(bin string) *BloodCraftFleetRunner {
	resolved := strings.TrimSpace(bin)
	if resolved == "" {
		resolved = strings.TrimSpace(os.Getenv(EnvBloodCraftBin))
	}
	if resolved == "" {
		resolved = DefaultBloodCraftBin
	}
	return &BloodCraftFleetRunner{Bin: resolved}
}

// Run starts one client per bot and waits until every client finished. A
// single failing bot fails the whole fleet, because a fleet of 9 of 10 bots
// never produced the load the scenario describes.
func (r *BloodCraftFleetRunner) Run(ctx context.Context, req FleetRequest) (BotFleetRun, error) {
	if req.Bots <= 0 {
		return BotFleetRun{}, fmt.Errorf("bench: invalid bot count %d", req.Bots)
	}
	if req.Port <= 0 {
		return BotFleetRun{}, fmt.Errorf("bench: invalid port %d", req.Port)
	}
	if strings.TrimSpace(req.Scenario) == "" {
		return BotFleetRun{}, errors.New("bench: a scenario is required")
	}
	if req.Duration <= 0 {
		return BotFleetRun{}, fmt.Errorf("bench: invalid duration %s", req.Duration)
	}
	bin := strings.TrimSpace(r.Bin)
	if bin == "" {
		bin = NewBloodCraftFleetRunner("").Bin
	}
	host := strings.TrimSpace(req.Host)
	if host == "" {
		host = "127.0.0.1"
	}
	outDir := strings.TrimSpace(req.OutDir)
	if outDir == "" {
		temp, err := os.MkdirTemp("", "mc-dev-serve-bench-bots-")
		if err != nil {
			return BotFleetRun{}, fmt.Errorf("bench: create the bot output directory: %w", err)
		}
		outDir = temp
	}
	absOut, err := filepath.Abs(outDir)
	if err != nil {
		return BotFleetRun{}, fmt.Errorf("bench: resolve the bot output directory %s: %w", outDir, err)
	}

	started := time.Now()
	var (
		wait      sync.WaitGroup
		mu        sync.Mutex
		firstErr  error
		completed int
		outputs   []string
	)
	for index := 0; index < req.Bots; index++ {
		wait.Add(1)
		go func(index int) {
			defer wait.Done()
			output, err := r.runBot(ctx, bin, host, absOut, req, index)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				return
			}
			completed++
			if trimmed := strings.TrimSpace(output); trimmed != "" && len(outputs) < 3 {
				outputs = append(outputs, trimmed)
			}
		}(index)
	}
	wait.Wait()

	run := BotFleetRun{
		Bots:       req.Bots,
		Completed:  completed,
		DurationMs: float64(time.Since(started).Microseconds()) / 1000,
		Output:     strings.Join(outputs, "\n"),
	}
	if firstErr != nil {
		return run, firstErr
	}
	return run, nil
}

// runBot drives one BloodCraft client through the scenario for the whole run
// duration and returns its output.
func (r *BloodCraftFleetRunner) runBot(ctx context.Context, bin, host, outDir string, req FleetRequest, index int) (string, error) {
	metricsPath := filepath.Join(outDir, fmt.Sprintf("bot-%02d.json", index))
	args := append([]string{}, r.Args...)
	args = append(args,
		"run",
		"--host", host,
		"--port", strconv.Itoa(req.Port),
		"--scenario", req.Scenario,
		"--duration", req.Duration.Round(time.Millisecond).String(),
		"--bots", strconv.Itoa(req.Bots),
		"--bot-index", strconv.Itoa(index),
		"--metrics", metricsPath,
	)
	timeout := req.BotTimeout
	if timeout <= 0 {
		timeout = req.Duration + botStartupGrace
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, bin, args...)
	cmd.Dir = outDir
	output, err := cmd.CombinedOutput()
	if err != nil {
		return string(output), fmt.Errorf("bloodcraft %s (bot %d): %w: %s", bin, index, err, strings.TrimSpace(string(output)))
	}
	return string(output), nil
}
