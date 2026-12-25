package cli

import (
	"fmt"
	"io"
)

// renderBench prints the compact benchmark result in a human-readable form.
// The complete lists live in the report file, so the summary stays short
// enough to read in a terminal.
func renderBench(w io.Writer, result BenchResult) {
	fmt.Fprintf(w, "benchmark %s (%s) scenario=%s bots=%d/%d duration=%.0fms\n",
		result.Instance, result.Core, result.Scenario, result.CompletedBots, result.Bots, result.DurationMs)
	exclusivity := "exclusive"
	if !result.Exclusive {
		exclusivity = "shared"
	}
	baseline := "valid baseline"
	if !result.BenchmarkValid {
		baseline = "not a valid baseline"
	}
	fmt.Fprintf(w, "  lock: %s, %s\n", exclusivity, baseline)
	if result.Warning != "" {
		fmt.Fprintf(w, "  warning: %s\n", result.Warning)
	}
	fmt.Fprintf(w, "  profiler: %s\n", result.Profiler)
	fmt.Fprintf(w, "  mspt: p50=%.2fms p95=%.2fms p99=%.2fms max=%.2fms avg=%.2fms samples=%d\n",
		result.MSPT.P50, result.MSPT.P95, result.MSPT.P99, result.MSPT.Max, result.MSPT.Avg, result.MSPT.Samples)
	fmt.Fprintf(w, "  memory: start=%.0fMB peak=%.0fMB end=%.0fMB delta=%+.0fMB samples=%d\n",
		result.Memory.StartMB, result.Memory.PeakMB, result.Memory.EndMB, result.Memory.DeltaMB, result.Memory.Samples)
	fmt.Fprintf(w, "  hotspots: %d\n", len(result.Hotspots))
	for index, hotspot := range result.Hotspots {
		fmt.Fprintf(w, "    %2d. %s self=%.2f%% total=%.2f%% samples=%d (%s)\n",
			index+1, hotspot.Method, hotspot.SelfPercent, hotspot.TotalPercent, hotspot.Samples, hotspot.Source)
	}
	fmt.Fprintf(w, "  folia exceptions: %d\n", len(result.FoliaExceptions))
	for index, exception := range result.FoliaExceptions {
		location := exception.File
		if exception.Line > 0 {
			location = fmt.Sprintf("%s:%d", exception.File, exception.Line)
		}
		if location == "" {
			location = "unknown"
		}
		thread := exception.Thread
		if thread == "" {
			thread = "unknown"
		}
		fmt.Fprintf(w, "    %2d. %s x%d thread=%s at %s: %s\n",
			index+1, exception.Kind, exception.Count, thread, location, exception.Message)
	}
	fmt.Fprintf(w, "  report: %s\n", result.ReportPath)
}
