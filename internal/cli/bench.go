package cli

import (
	"context"
	"flag"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/smile-minecraft/mc-dev-serve/internal/api"
	"github.com/smile-minecraft/mc-dev-serve/internal/bench"
	"github.com/smile-minecraft/mc-dev-serve/internal/client"
	"github.com/smile-minecraft/mc-dev-serve/internal/profiler"
)

// BenchParams describes one load benchmark run. The CLI flags and the MCP tool
// fill the same struct, so both expose the same behaviour.
type BenchParams struct {
	// Instance is the instance under test.
	Instance string
	// Bots is how many BloodCraft clients drive the load.
	Bots int
	// Scenario is the load profile or scenario file of the run.
	Scenario string
	// Duration is the length of the run, for example "30s" or "2m".
	Duration string
	// Profiler selects auto, spark, jfr or none.
	Profiler string
	// AllowShared runs next to other instances, which is not a valid baseline.
	AllowShared bool
	// Top caps the hotspots and Folia exceptions of the result.
	Top int
	// Out is the directory that receives the complete report.
	Out string
	// BloodCraftBin overrides the BloodCraft CLI.
	BloodCraftBin string
}

// Bench runs the multi-bot load benchmark of one instance through the daemon.
// The daemon lock keeps the measurement exclusive: by default the run is
// refused while another instance of the container is still active.
func (o *Ops) Bench(ctx context.Context, params BenchParams) (BenchResult, error) {
	id, err := requireInstance(params.Instance)
	if err != nil {
		return BenchResult{}, err
	}
	if params.Bots < 0 {
		return BenchResult{}, fmt.Errorf("bots %d must not be negative", params.Bots)
	}
	if params.Top < 0 {
		return BenchResult{}, fmt.Errorf("top %d must not be negative", params.Top)
	}
	duration, err := resolveBenchDuration(params.Duration)
	if err != nil {
		return BenchResult{}, err
	}
	mode, err := bench.NormalizeProfiler(params.Profiler)
	if err != nil {
		return BenchResult{}, err
	}

	view, err := o.client.GetInstance(ctx, id)
	if err != nil {
		return BenchResult{}, err
	}
	if view.State != api.InstanceStateRunning {
		return BenchResult{}, fmt.Errorf("instance %s is %s; a benchmark needs a running instance", id, view.State)
	}
	if view.Port <= 0 {
		return BenchResult{}, fmt.Errorf("instance %s has no server port", id)
	}

	report, err := bench.New().Run(ctx, bench.Config{
		Instance:    view.ID,
		Core:        view.Core,
		Port:        view.Port,
		Bots:        params.Bots,
		Scenario:    params.Scenario,
		Duration:    duration,
		Profiler:    mode,
		TopN:        params.Top,
		OutDir:      params.Out,
		AllowShared: params.AllowShared,
		Locker: &opsBenchLocker{
			client:      o.client,
			instance:    view.ID,
			allowShared: params.AllowShared,
		},
		Fleet:     bench.NewBloodCraftFleetRunner(params.BloodCraftBin),
		Collector: &opsCollector{client: o.client},
	})
	if err != nil {
		return BenchResult{}, err
	}
	return summarizeBench(report), nil
}

// resolveBenchDuration reads the --duration value. A bare number is a number of
// seconds, everything else must be a Go duration such as 30s or 2m.
func resolveBenchDuration(raw string) (time.Duration, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return bench.DefaultDuration, nil
	}
	if seconds, err := strconv.Atoi(trimmed); err == nil {
		if seconds <= 0 {
			return 0, fmt.Errorf("duration %q must be positive", raw)
		}
		return time.Duration(seconds) * time.Second, nil
	}
	parsed, err := time.ParseDuration(trimmed)
	if err != nil {
		return 0, fmt.Errorf("invalid duration %q: use a duration such as 30s or 2m", raw)
	}
	if parsed <= 0 {
		return 0, fmt.Errorf("duration %q must be positive", raw)
	}
	return parsed, nil
}

// opsBenchLocker takes the benchmark lock of one instance through the daemon
// API, so the engine stays free of HTTP concerns.
type opsBenchLocker struct {
	client      *client.Client
	instance    string
	allowShared bool
}

// Acquire takes the exclusive benchmark lock.
func (l *opsBenchLocker) Acquire(ctx context.Context, req api.BenchLockRequest) (api.BenchLockResponse, error) {
	if strings.TrimSpace(req.Instance) == "" {
		req.Instance = l.instance
	}
	if !req.AllowShared {
		req.AllowShared = l.allowShared
	}
	return l.client.AcquireBenchLock(ctx, req)
}

// Release gives the benchmark lock back.
func (l *opsBenchLocker) Release(ctx context.Context, token string) error {
	return l.client.ReleaseBenchLock(ctx, token)
}

// opsCollector reads the samples, the profiler output and the log of one
// instance through the daemon API.
type opsCollector struct {
	client *client.Client
}

// Memory returns the resident memory of the instance in megabytes.
func (c *opsCollector) Memory(ctx context.Context, instance string) (float64, error) {
	view, err := c.client.GetInstance(ctx, instance)
	if err != nil {
		return 0, err
	}
	return view.Metrics.RAMMB, nil
}

// MSPT returns one tick duration sample of the instance. It reads the median
// tick duration of the current Spark tps window and reports zero when the core
// has no tick duration to offer.
func (c *opsCollector) MSPT(ctx context.Context, instance string) (float64, error) {
	output, err := c.Command(ctx, instance, bench.SparkTPSCommand)
	if err != nil {
		return 0, err
	}
	stats, ok := profiler.ParseSparkMSPT(output)
	if !ok || stats.P50 <= 0 {
		return 0, nil
	}
	return stats.P50, nil
}

// Command runs one console command and returns its output.
func (c *opsCollector) Command(ctx context.Context, instance, command string) (string, error) {
	response, err := c.client.ExecInstance(ctx, instance, api.ExecRequest{
		Command:   command,
		Transport: api.TransportAuto,
		Timeout:   "10s",
	})
	if err != nil {
		return "", err
	}
	return response.Output, nil
}

// Logs returns the last tail lines of the instance log.
func (c *opsCollector) Logs(ctx context.Context, instance string, tail int) (string, error) {
	response, err := c.client.LogsInstance(ctx, instance, client.LogsOptions{
		Limit: 1,
		Tail:  tail,
	})
	if err != nil {
		return "", err
	}
	return strings.Join(response.Tail, "\n"), nil
}

// runBench implements the "bench" command.
func (c command) runBench(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("bench", flag.ContinueOnError)
	fs.SetOutput(c.opts.Stderr)
	daemonURL := fs.String("daemon-url", "", "daemon base URL (env "+client.EnvURL+")")
	asJSON := fs.Bool("json", false, "print the compact JSON result")
	instance := fs.String("instance", "", "instance id to benchmark (also accepted as first argument)")
	bots := fs.Int("bots", bench.DefaultBots, "number of BloodCraft bots that drive the load")
	scenario := fs.String("scenario", bench.DefaultScenario, "load scenario name or scenario file")
	duration := fs.String("duration", "30s", "how long the load lasts, for example 30s or 2m")
	profilerMode := fs.String("profiler", bench.ProfilerAuto, "profiler to collect: auto, spark, jfr or none")
	allowShared := fs.Bool("allow-shared", false, "run next to other instances (never a valid MSPT baseline)")
	top := fs.Int("top", bench.DefaultTopN, "how many hotspots and exceptions the result carries")
	out := fs.String("out", "", "directory that receives the complete JSON report")
	bloodcraftBin := fs.String("bloodcraft-bin", "", "BloodCraft CLI to drive (env "+bench.EnvBloodCraftBin+")")

	flags, positional := splitArgs(args)
	if err := fs.Parse(flags); err != nil {
		return c.fail(err)
	}
	if len(positional) > 0 && strings.TrimSpace(*instance) == "" {
		*instance = positional[0]
		positional = positional[1:]
	}
	if len(positional) > 0 {
		return c.usage("unexpected arguments: %v", positional)
	}

	cl, err := c.newClient(*daemonURL)
	if err != nil {
		return c.fail(err)
	}
	result, err := NewOps(cl).Bench(ctx, BenchParams{
		Instance:      *instance,
		Bots:          *bots,
		Scenario:      *scenario,
		Duration:      *duration,
		Profiler:      *profilerMode,
		AllowShared:   *allowShared,
		Top:           *top,
		Out:           *out,
		BloodCraftBin: *bloodcraftBin,
	})
	if err != nil {
		return c.fail(err)
	}
	if *asJSON {
		return c.writeJSON(result)
	}
	renderBench(c.opts.Stdout, result)
	return 0
}
