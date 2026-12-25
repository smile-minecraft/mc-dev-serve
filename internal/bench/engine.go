package bench

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/smile-minecraft/mc-dev-serve/internal/api"
	"github.com/smile-minecraft/mc-dev-serve/internal/profiler"
)

// ReportFile is the name of the complete report a benchmark writes into its
// output directory. The CLI and the MCP tool return the compact Top-N view and
// the path of this file.
const ReportFile = "bench-report.json"

// Timings of one benchmark run that are not derived from the configuration.
const (
	// lockReleaseTimeout bounds the release of the benchmark lock, so a
	// cancelled benchmark still gives the lock back.
	lockReleaseTimeout = 10 * time.Second
	// profilerCollectTimeout bounds a single profiler collection.
	profilerCollectTimeout = 30 * time.Second
	// defaultLogTailLines is how many log lines the Folia scan reads. It
	// matches the tail cap of the daemon log endpoint.
	defaultLogTailLines   = 500
	defaultSampleInterval = time.Second
	// fleetGrace is how long the bot fleet may outlive the load duration. A
	// client needs a moment to connect and to shut down, so the fleet gets the
	// grace on top of the run duration instead of being killed at the deadline.
	fleetGrace = 15 * time.Second
)

// Locker takes and releases the exclusive benchmark lock of the daemon. The
// lock is the whole point of the exclusive benchmark mode: two instances that
// compete for the same CPU and RAM never produce a valid MSPT baseline.
type Locker interface {
	Acquire(ctx context.Context, req api.BenchLockRequest) (api.BenchLockResponse, error)
	Release(ctx context.Context, token string) error
}

// Config describes one benchmark run.
type Config struct {
	// Instance is the id of the instance under test.
	Instance string
	// Core is the core of that instance, reported back for context.
	Core string
	// Port is the server port the bot fleet connects to.
	Port int
	// Bots is how many BloodCraft clients drive the load.
	Bots int
	// Scenario is the load profile of the run.
	Scenario string
	// Duration is how long the load lasts.
	Duration time.Duration
	// Profiler selects auto, spark, jfr or none.
	Profiler string
	// TopN caps the hotspots and Folia exceptions of the returned report.
	TopN int
	// OutDir receives the complete report and the bot metrics files.
	OutDir string
	// AllowShared takes the lock without the exclusive container check. The
	// run is then explicitly reported as not benchmark valid.
	AllowShared bool
	// SampleInterval is how often memory and MSPT are sampled.
	SampleInterval time.Duration
	// LogTailLines is how many log lines the Folia scan reads.
	LogTailLines int
	// Locker takes the exclusive benchmark lock; required.
	Locker Locker
	// Fleet drives the bot clients; required.
	Fleet BotFleetRunner
	// Collector reads the samples, the profiler output and the log; required.
	Collector ProfilerCollector
}

// Report is the structured result of one benchmark run. The MSPT percentiles,
// the memory trend, the Top-N hotspots and the Folia cross-thread exceptions
// are the compact view; the file at ReportPath carries the complete lists.
type Report struct {
	Instance   string  `json:"instance"`
	Core       string  `json:"core"`
	Bots       int     `json:"bots"`
	Scenario   string  `json:"scenario"`
	DurationMs float64 `json:"durationMs"`
	// Exclusive is true only when the container ran this benchmark alone.
	Exclusive bool `json:"exclusive"`
	// BenchmarkValid is true only when the MSPT values may be read as a baseline.
	BenchmarkValid  bool                      `json:"benchmarkValid"`
	Warning         string                    `json:"warning,omitempty"`
	Profiler        string                    `json:"profiler"`
	MSPT            profiler.MSPTStats        `json:"mspt"`
	Memory          profiler.MemoryTrend      `json:"memory"`
	Hotspots        []profiler.Hotspot        `json:"hotspots"`
	FoliaExceptions []profiler.FoliaException `json:"foliaExceptions"`
	// CompletedBots is how many bot clients finished the run.
	CompletedBots int    `json:"completedBots"`
	ReportPath    string `json:"reportPath"`
}

// Engine runs one benchmark. It keeps no state between runs, so one engine can
// serve every invocation of the CLI and the MCP server.
type Engine struct{}

// New builds a benchmark engine.
func New() *Engine { return &Engine{} }

// withDefaults validates the configuration and fills the unset fields.
func (c Config) withDefaults() (Config, error) {
	c.Instance = strings.TrimSpace(c.Instance)
	if c.Instance == "" {
		return c, errors.New("bench: an instance is required")
	}
	if c.Port <= 0 {
		return c, fmt.Errorf("bench: instance %s has no server port", c.Instance)
	}
	if c.Bots < 0 {
		return c, fmt.Errorf("bench: bot count %d must not be negative", c.Bots)
	}
	if c.Bots == 0 {
		c.Bots = DefaultBots
	}
	c.Scenario = strings.TrimSpace(c.Scenario)
	if c.Scenario == "" {
		c.Scenario = DefaultScenario
	}
	if c.Duration < 0 {
		return c, fmt.Errorf("bench: duration %s must not be negative", c.Duration)
	}
	if c.Duration == 0 {
		c.Duration = DefaultDuration
	}
	mode, err := NormalizeProfiler(c.Profiler)
	if err != nil {
		return c, err
	}
	c.Profiler = mode
	if c.TopN < 0 {
		return c, fmt.Errorf("bench: top %d must not be negative", c.TopN)
	}
	if c.TopN == 0 {
		c.TopN = DefaultTopN
	}
	if c.SampleInterval <= 0 {
		c.SampleInterval = defaultSampleInterval
	}
	if c.SampleInterval > c.Duration/4 && c.Duration >= time.Millisecond*8 {
		c.SampleInterval = c.Duration / 4
	}
	if c.LogTailLines <= 0 {
		c.LogTailLines = defaultLogTailLines
	}
	if c.Locker == nil {
		return c, errors.New("bench: a bench lock client is required")
	}
	if c.Fleet == nil {
		return c, errors.New("bench: a bot fleet runner is required")
	}
	if c.Collector == nil {
		return c, errors.New("bench: a profiler collector is required")
	}
	return c, nil
}

// NormalizeProfiler resolves and validates one profiler mode. An empty mode
// selects auto.
func NormalizeProfiler(mode string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "", ProfilerAuto:
		return ProfilerAuto, nil
	case ProfilerSpark:
		return ProfilerSpark, nil
	case ProfilerJFR:
		return ProfilerJFR, nil
	case ProfilerNone:
		return ProfilerNone, nil
	default:
		return "", fmt.Errorf("bench: unknown profiler %q (use %s, %s, %s or %s)",
			mode, ProfilerAuto, ProfilerSpark, ProfilerJFR, ProfilerNone)
	}
}

// profileTexts is the raw profiler output of one run.
type profileTexts struct {
	spark string
	tps   string
	jfr   string
}

// collectTexts asks the instance for the profiler output of the selected mode.
// A core that does not answer the command simply yields an empty text.
func collectTexts(ctx context.Context, cfg Config) profileTexts {
	texts := profileTexts{}
	collectCtx, cancel := context.WithTimeout(ctx, profilerCollectTimeout)
	defer cancel()
	switch cfg.Profiler {
	case ProfilerNone:
		return texts
	case ProfilerJFR:
		texts.jfr = jfrOutput(collectCtx, cfg)
		return texts
	default:
		if out, err := cfg.Collector.Command(collectCtx, cfg.Instance, SparkProfilerCommand); err == nil {
			texts.spark = out
		}
		if out, err := cfg.Collector.Command(collectCtx, cfg.Instance, SparkTPSCommand); err == nil {
			texts.tps = out
		}
		if cfg.Profiler == ProfilerAuto && strings.TrimSpace(texts.spark) == "" {
			texts.jfr = jfrOutput(collectCtx, cfg)
		}
		return texts
	}
}

// jfrOutput reads the Flight Recorder output of an instance, falling back from
// the per-sample print to the event summary.
func jfrOutput(ctx context.Context, cfg Config) string {
	if out, err := cfg.Collector.Command(ctx, cfg.Instance, JFRPrintCommand); err == nil && strings.TrimSpace(out) != "" {
		return out
	}
	if out, err := cfg.Collector.Command(ctx, cfg.Instance, JFRSummaryCommand); err == nil {
		return out
	}
	return ""
}

// Run takes the exclusive benchmark lock, drives the bot fleet for the whole
// duration while sampling memory and MSPT, folds the profiler output into one
// report and always gives the lock back.
func (e *Engine) Run(ctx context.Context, cfg Config) (report Report, err error) {
	cfg, err = cfg.withDefaults()
	if err != nil {
		return Report{}, err
	}

	lock, err := cfg.Locker.Acquire(ctx, api.BenchLockRequest{
		Instance:    cfg.Instance,
		AllowShared: cfg.AllowShared,
	})
	if err != nil {
		return Report{}, fmt.Errorf("bench: %w", err)
	}
	defer func() {
		releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), lockReleaseTimeout)
		defer cancel()
		if releaseErr := cfg.Locker.Release(releaseCtx, lock.Token); releaseErr != nil && err == nil {
			err = fmt.Errorf("bench: release the bench lock: %w", releaseErr)
		}
	}()

	outDir, err := resolveOutDir(cfg.OutDir)
	if err != nil {
		return Report{}, err
	}

	runCtx, cancelRun := context.WithTimeout(ctx, cfg.Duration)
	defer cancelRun()

	memorySamples := []float64{}
	msptSamples := []float64{}
	samplesDone := make(chan struct{})
	go func() {
		defer close(samplesDone)
		sample := func() {
			if megabytes, sampleErr := cfg.Collector.Memory(runCtx, cfg.Instance); sampleErr == nil && megabytes > 0 {
				memorySamples = append(memorySamples, megabytes)
			}
			if mspt, sampleErr := cfg.Collector.MSPT(runCtx, cfg.Instance); sampleErr == nil && mspt > 0 {
				msptSamples = append(msptSamples, mspt)
			}
		}
		sample()
		ticker := time.NewTicker(cfg.SampleInterval)
		defer ticker.Stop()
		for {
			select {
			case <-runCtx.Done():
				return
			case <-ticker.C:
				sample()
			}
		}
	}()

	fleetCtx, cancelFleet := context.WithTimeout(ctx, cfg.Duration+fleetGrace)
	defer cancelFleet()

	started := time.Now()
	fleetRun, fleetErr := cfg.Fleet.Run(fleetCtx, FleetRequest{
		Host:     "127.0.0.1",
		Port:     cfg.Port,
		Instance: cfg.Instance,
		Bots:     cfg.Bots,
		Scenario: cfg.Scenario,
		Duration: cfg.Duration,
		OutDir:   outDir,
	})
	elapsed := time.Since(started)
	cancelRun()
	<-samplesDone
	if fleetErr != nil {
		return Report{}, fmt.Errorf("bench: %w", fleetErr)
	}

	texts := collectTexts(ctx, cfg)
	hotspots := profiler.ParseSparkHotspots(texts.spark, 0)
	if len(hotspots) == 0 {
		hotspots = profiler.ParseJFRHotspots(texts.jfr, 0)
	}
	if hotspots == nil {
		hotspots = []profiler.Hotspot{}
	}

	stats := profiler.ComputeMSPT(msptSamples)
	if stats.Samples == 0 {
		if parsed, ok := profiler.ParseSparkMSPT(texts.tps); ok {
			stats = parsed
		}
	}

	logText := ""
	if out, logErr := cfg.Collector.Logs(ctx, cfg.Instance, cfg.LogTailLines); logErr == nil {
		logText = out
	}
	exceptions := profiler.ExtractFoliaExceptions(logText, 0)
	if exceptions == nil {
		exceptions = []profiler.FoliaException{}
	}

	full := Report{
		Instance:        cfg.Instance,
		Core:            cfg.Core,
		Bots:            cfg.Bots,
		Scenario:        cfg.Scenario,
		DurationMs:      float64(elapsed.Microseconds()) / 1000,
		Exclusive:       lock.Exclusive,
		BenchmarkValid:  lock.BenchmarkValid,
		Warning:         lock.Warning,
		Profiler:        cfg.Profiler,
		MSPT:            stats,
		Memory:          profiler.ComputeMemoryTrend(memorySamples),
		Hotspots:        hotspots,
		FoliaExceptions: exceptions,
		CompletedBots:   fleetRun.Completed,
	}
	full.ReportPath = filepath.Join(outDir, ReportFile)
	if err := writeReport(full.ReportPath, full); err != nil {
		return Report{}, err
	}

	compact := full
	compact.Hotspots = truncateHotspots(full.Hotspots, cfg.TopN)
	compact.FoliaExceptions = truncateExceptions(full.FoliaExceptions, cfg.TopN)
	return compact, nil
}

// resolveOutDir resolves the directory that receives the report and the bot
// metrics. An empty value creates a temporary directory, so a benchmark never
// writes next to the caller by accident.
func resolveOutDir(out string) (string, error) {
	trimmed := strings.TrimSpace(out)
	if trimmed == "" {
		temp, err := os.MkdirTemp("", "mc-dev-serve-bench-")
		if err != nil {
			return "", fmt.Errorf("bench: create the output directory: %w", err)
		}
		trimmed = temp
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return "", fmt.Errorf("bench: resolve the output directory %s: %w", trimmed, err)
	}
	if err := os.MkdirAll(abs, 0o755); err != nil {
		return "", fmt.Errorf("bench: create the output directory %s: %w", abs, err)
	}
	return abs, nil
}

// writeReport writes the complete report of one run.
func writeReport(path string, report Report) error {
	encoded, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return fmt.Errorf("bench: encode the report: %w", err)
	}
	if err := os.WriteFile(path, append(encoded, '\n'), 0o644); err != nil {
		return fmt.Errorf("bench: write the report %s: %w", path, err)
	}
	return nil
}

// truncateHotspots keeps the Top-N hotspots of one ranked list.
func truncateHotspots(hotspots []profiler.Hotspot, topN int) []profiler.Hotspot {
	if topN > 0 && len(hotspots) > topN {
		return hotspots[:topN]
	}
	return hotspots
}

// truncateExceptions keeps the Top-N Folia exceptions of one ranked list.
func truncateExceptions(exceptions []profiler.FoliaException, topN int) []profiler.FoliaException {
	if topN > 0 && len(exceptions) > topN {
		return exceptions[:topN]
	}
	return exceptions
}
