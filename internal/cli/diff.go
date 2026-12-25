package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/smile-minecraft/mc-dev-serve/internal/api"
	"github.com/smile-minecraft/mc-dev-serve/internal/client"
	"github.com/smile-minecraft/mc-dev-serve/internal/diff"
	"github.com/smile-minecraft/mc-dev-serve/internal/scenario"
)

// DiffParams describes one dual-server parity run.
type DiffParams struct {
	// Oracle is the instance id of the reference server.
	Oracle string
	// Target is the instance id of the server under test.
	Target string
	// Scenario is a file path, a "builtin:<name>" reference or a builtin name.
	Scenario string
	// AllBuiltins runs every builtin scenario instead of one.
	AllBuiltins bool
	// Top caps the number of differences the result carries.
	Top int
	// Out is the directory that receives the traces and the report. A path
	// ending in .json names the report file of a single scenario instead.
	Out string
	// BloodCraftBin overrides the BloodCraft CLI the engine drives.
	BloodCraftBin string
}

// Diff runs the dual-server parity diff and returns its compact report.
func (o *Ops) Diff(ctx context.Context, params DiffParams) (DiffResult, error) {
	oracleID, err := requireInstance(params.Oracle)
	if err != nil {
		return DiffResult{}, fmt.Errorf("oracle: %w", err)
	}
	targetID, err := requireInstance(params.Target)
	if err != nil {
		return DiffResult{}, fmt.Errorf("target: %w", err)
	}
	if oracleID == targetID {
		return DiffResult{}, errors.New("oracle and target must be two different instances")
	}
	if params.Top < 0 {
		return DiffResult{}, fmt.Errorf("top %d must not be negative", params.Top)
	}

	scenarios, err := resolveDiffScenarios(params)
	if err != nil {
		return DiffResult{}, err
	}

	oracleView, err := o.client.GetInstance(ctx, oracleID)
	if err != nil {
		return DiffResult{}, fmt.Errorf("oracle %s: %w", oracleID, err)
	}
	targetView, err := o.client.GetInstance(ctx, targetID)
	if err != nil {
		return DiffResult{}, fmt.Errorf("target %s: %w", targetID, err)
	}
	if oracleView.Port <= 0 || targetView.Port <= 0 {
		return DiffResult{}, fmt.Errorf("instances %s and %s must both have a server port", oracleID, targetID)
	}

	outDir, reportOverride, err := resolveDiffOutDir(params.Out)
	if err != nil {
		return DiffResult{}, err
	}
	engine, err := diff.New(diff.Options{
		Oracle:    diffSide(oracleView),
		Target:    diffSide(targetView),
		OutDir:    outDir,
		Top:       params.Top,
		Runner:    diff.NewBloodCraftRunner(params.BloodCraftBin),
		Commander: &opsCommander{client: o.client, oracle: oracleID, target: targetID},
		Timeout:   diff.DefaultCommandTimeout,
	})
	if err != nil {
		return DiffResult{}, err
	}

	reports := make([]diff.Report, 0, len(scenarios))
	for _, current := range scenarios {
		report, err := engine.Run(ctx, current)
		if err != nil {
			return DiffResult{}, err
		}
		reports = append(reports, report)
	}
	if reportOverride != "" && len(reports) == 1 {
		fullReport, err := diff.ReadReport(reports[0].ReportPath)
		if err != nil {
			return DiffResult{}, err
		}
		fullReport.ReportPath = reportOverride
		if err := diff.WriteReport(reportOverride, fullReport); err != nil {
			return DiffResult{}, err
		}
		reports[0].ReportPath = reportOverride
	}
	return summarizeDiff(reports, params.Top, outDir, len(scenarios) > 1), nil
}

// resolveDiffScenarios loads the scenario or the whole builtin suite.
func resolveDiffScenarios(params DiffParams) ([]*scenario.Scenario, error) {
	if params.AllBuiltins {
		if strings.TrimSpace(params.Scenario) != "" {
			return nil, errors.New("use either scenario or allBuiltins, not both")
		}
		scenarios, err := scenario.ResolveAll(nil)
		if err != nil {
			return nil, err
		}
		return scenarios, nil
	}
	if strings.TrimSpace(params.Scenario) == "" {
		return nil, fmt.Errorf("scenario is required: use a file path, a builtin name or one of %s",
			strings.Join(scenario.ListBuiltins(), ", "))
	}
	loaded, err := scenario.Resolve(params.Scenario)
	if err != nil {
		return nil, err
	}
	return []*scenario.Scenario{loaded}, nil
}

// resolveDiffOutDir resolves the output directory and an optional explicit
// report file path.
func resolveDiffOutDir(out string) (dir, reportOverride string, err error) {
	trimmed := strings.TrimSpace(out)
	if trimmed != "" {
		abs, absErr := filepath.Abs(trimmed)
		if absErr != nil {
			return "", "", fmt.Errorf("resolve diff output path %s: %w", trimmed, absErr)
		}
		trimmed = abs
	}
	if trimmed != "" && strings.HasSuffix(strings.ToLower(trimmed), ".json") {
		reportOverride = trimmed
		trimmed = filepath.Dir(trimmed)
	}
	if trimmed == "" {
		temp, err := os.MkdirTemp("", "mc-dev-serve-diff-")
		if err != nil {
			return "", "", fmt.Errorf("create diff output directory: %w", err)
		}
		return temp, reportOverride, nil
	}
	if err := os.MkdirAll(trimmed, 0o755); err != nil {
		return "", "", fmt.Errorf("create diff output directory %s: %w", trimmed, err)
	}
	return trimmed, reportOverride, nil
}

// diffSide projects a daemon instance view onto one side of the diff.
func diffSide(view api.InstanceView) diff.Side {
	return diff.Side{
		Instance: view.ID,
		Core:     view.Core,
		Host:     "127.0.0.1",
		Port:     view.Port,
	}
}

// summarizeDiff folds one or more reports into the compact result.
func summarizeDiff(reports []diff.Report, top int, outDir string, suite bool) DiffResult {
	limit := top
	if limit <= 0 {
		limit = diff.DefaultTop
	}
	result := DiffResult{
		Scenario:  reports[0].Scenario,
		Oracle:    reports[0].Oracle,
		Target:    reports[0].Target,
		Passed:    true,
		Verdict:   diff.VerdictPass,
		TopDiffs:  []diff.Diff{},
		Scenarios: reports,
	}
	if !suite {
		report := reports[0]
		result.Scenario = report.Scenario
		result.Passed = report.Passed
		result.Verdict = report.Verdict
		result.Counts = report.Counts
		result.TopDiffs = report.TopDiffs
		result.Truncated = report.Truncated
		result.ReportPath = report.ReportPath
		result.OracleTracePath = report.OracleTracePath
		result.TargetTracePath = report.TargetTracePath
		result.DurationMs = report.DurationMs
		result.Metrics = report.Metrics
		result.Scenarios = nil
		return result
	}

	result.Scenario = "all-builtins"
	allDiffs := []diff.Diff{}
	truncated := false
	for _, report := range reports {
		result.Counts.Add(report.Counts)
		allDiffs = append(allDiffs, report.TopDiffs...)
		truncated = truncated || report.Truncated
		result.DurationMs += report.DurationMs
		result.Metrics.OracleBlocks += report.Metrics.OracleBlocks
		result.Metrics.TargetBlocks += report.Metrics.TargetBlocks
		result.Metrics.OracleEntities += report.Metrics.OracleEntities
		result.Metrics.TargetEntities += report.Metrics.TargetEntities
		result.Metrics.OraclePullbacks += report.Metrics.OraclePullbacks
		result.Metrics.TargetPullbacks += report.Metrics.TargetPullbacks
		result.Metrics.OraclePackets += report.Metrics.OraclePackets
		result.Metrics.TargetPackets += report.Metrics.TargetPackets
		if report.Metrics.OracleTick > result.Metrics.OracleTick {
			result.Metrics.OracleTick = report.Metrics.OracleTick
		}
		if report.Metrics.TargetTick > result.Metrics.TargetTick {
			result.Metrics.TargetTick = report.Metrics.TargetTick
		}
		if !report.Passed {
			result.Passed = false
		}
	}
	result.Counts.Total = result.Counts.Blocks + result.Counts.Entities + result.Counts.Pullbacks +
		result.Counts.Packets + result.Counts.Conditions
	if len(allDiffs) > limit {
		result.TopDiffs = allDiffs[:limit]
		truncated = true
	} else {
		result.TopDiffs = allDiffs
	}
	result.Truncated = truncated
	if !result.Passed {
		result.Verdict = diff.VerdictFail
	}
	reportPath := filepath.Join(outDir, "all-builtins-report.json")
	if err := writeSuiteReport(reportPath, result); err != nil {
		result.ReportPath = ""
	} else {
		result.ReportPath = reportPath
	}
	return result
}

// writeSuiteReport stores the aggregate document of a builtin suite run.
func writeSuiteReport(path string, result DiffResult) error {
	encoded, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return fmt.Errorf("encode suite report: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create suite report directory: %w", err)
	}
	if err := os.WriteFile(path, append(encoded, '\n'), 0o644); err != nil {
		return fmt.Errorf("write suite report %s: %w", path, err)
	}
	return nil
}

// opsCommander runs scenario console commands through the daemon, so the diff
// engine keeps working on instances it never talks to directly.
type opsCommander struct {
	client *client.Client
	oracle string
	target string
}

// Command runs one console command on one side of the diff.
func (c *opsCommander) Command(ctx context.Context, side, command string) (string, error) {
	instance := c.oracle
	if side == diff.SideTarget {
		instance = c.target
	}
	response, err := c.client.ExecInstance(ctx, instance, api.ExecRequest{
		Command:   command,
		Transport: api.TransportAuto,
	})
	if err != nil {
		return "", err
	}
	return response.Output, nil
}

// runDiff implements the "diff" subcommand.
func (c command) runDiff(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("diff", flag.ContinueOnError)
	fs.SetOutput(c.opts.Stderr)
	daemonURL := fs.String("daemon-url", "", "daemon base URL (env MC_DEV_SERVE_URL)")
	asJSON := fs.Bool("json", false, "print the compact JSON result")
	oracle := fs.String("oracle", "", "instance id of the reference server")
	target := fs.String("target", "", "instance id of the server under test")
	scenarioSpec := fs.String("scenario", "", "scenario file, builtin:<name> or builtin name")
	allBuiltins := fs.Bool("all-builtins", false, "run every builtin parity scenario")
	top := fs.Int("top", diff.DefaultTop, "number of differences the result carries")
	out := fs.String("out", "", "directory that receives the traces and the report")
	bloodcraftBin := fs.String("bloodcraft-bin", "", "BloodCraft CLI to drive (env "+diff.EnvBloodCraftBin+")")
	flags, positional := splitArgs(args)
	if err := fs.Parse(flags); err != nil {
		return 2
	}
	if *oracle == "" && len(positional) > 0 {
		*oracle = positional[0]
		positional = positional[1:]
	}
	if *target == "" && len(positional) > 0 {
		*target = positional[0]
		positional = positional[1:]
	}
	if len(positional) > 0 {
		return c.usage("unexpected arguments: %v", positional)
	}

	cl, err := c.newClient(*daemonURL)
	if err != nil {
		return c.fail(err)
	}
	result, err := NewOps(cl).Diff(ctx, DiffParams{
		Oracle:        *oracle,
		Target:        *target,
		Scenario:      *scenarioSpec,
		AllBuiltins:   *allBuiltins,
		Top:           *top,
		Out:           *out,
		BloodCraftBin: *bloodcraftBin,
	})
	if err != nil {
		return c.fail(err)
	}
	if *asJSON {
		if code := c.writeJSON(result); code != 0 {
			return code
		}
	} else {
		renderDiff(c.opts.Stdout, result)
	}
	if !result.Passed {
		return 1
	}
	return 0
}

// renderDiff prints one diff report in a human readable form.
func renderDiff(w io.Writer, result DiffResult) {
	fmt.Fprintf(w, "scenario %s: %s (%s:%d vs %s:%d)\n",
		result.Scenario, strings.ToUpper(result.Verdict),
		sideLabel(result.Oracle), result.Oracle.Port,
		sideLabel(result.Target), result.Target.Port)
	fmt.Fprintf(w, "  counts: blocks=%d entities=%d pullbacks=%d packets=%d conditions=%d (total %d)\n",
		result.Counts.Blocks, result.Counts.Entities, result.Counts.Pullbacks,
		result.Counts.Packets, result.Counts.Conditions, result.Counts.Total)
	if len(result.TopDiffs) == 0 {
		fmt.Fprintln(w, "  no differences")
	} else {
		fmt.Fprintln(w, "  top differences:")
		for i, current := range result.TopDiffs {
			fmt.Fprintf(w, "    %d. [%s] %s\n", i+1, current.Kind, current.Summary)
		}
	}
	if result.Truncated {
		fmt.Fprintln(w, "  (differences truncated; raise --top or read the report file)")
	}
	fmt.Fprintf(w, "  metrics: packets oracle=%d target=%d, pullbacks oracle=%d target=%d, tick oracle=%d target=%d\n",
		result.Metrics.OraclePackets, result.Metrics.TargetPackets,
		result.Metrics.OraclePullbacks, result.Metrics.TargetPullbacks,
		result.Metrics.OracleTick, result.Metrics.TargetTick)
	if result.ReportPath != "" {
		fmt.Fprintf(w, "  report: %s\n", result.ReportPath)
	}
	if result.OracleTracePath != "" || result.TargetTracePath != "" {
		fmt.Fprintf(w, "  traces: %s, %s\n", result.OracleTracePath, result.TargetTracePath)
	}
	fmt.Fprintf(w, "  duration: %.1f ms\n", result.DurationMs)
	if len(result.Scenarios) > 1 {
		fmt.Fprintln(w, "  scenarios:")
		for _, report := range result.Scenarios {
			fmt.Fprintf(w, "    %s: %s (%d difference(s))\n", report.Scenario, strings.ToUpper(report.Verdict), report.Counts.Total)
		}
	}
}

// sideLabel renders one side as its instance id, falling back to the host.
func sideLabel(side diff.Side) string {
	if side.Instance != "" {
		return side.Instance
	}
	return side.Host
}
