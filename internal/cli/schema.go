// Package cli implements the thin host-side CLI of mc-dev-serve and the shared
// operation layer the stdio MCP server reuses, so both expose the same
// behaviour and the same compact structured JSON schema.
package cli

import (
	"github.com/smile-minecraft/mc-dev-serve/internal/api"
	"github.com/smile-minecraft/mc-dev-serve/internal/bench"
	"github.com/smile-minecraft/mc-dev-serve/internal/diff"
	"github.com/smile-minecraft/mc-dev-serve/internal/profiler"
)

// InstanceSummary is the compact projection of one instance. It is the shape
// both the CLI --json output and the MCP tools return.
type InstanceSummary struct {
	ID            string   `json:"id"`
	Core          string   `json:"core"`
	Version       string   `json:"version,omitempty"`
	Build         string   `json:"build,omitempty"`
	State         string   `json:"state"`
	Port          int      `json:"port"`
	RconPort      int      `json:"rconPort,omitempty"`
	Directory     string   `json:"directory"`
	Seed          string   `json:"seed,omitempty"`
	PID           int      `json:"pid,omitempty"`
	MemoryMB      int      `json:"memoryMb,omitempty"`
	CPUs          int      `json:"cpus,omitempty"`
	JVMArgs       []string `json:"jvmArgs,omitempty"`
	LastRestoreMs float64  `json:"lastRestoreMs,omitempty"`
	// ResourcePack is the pack the daemon hosts for this instance.
	ResourcePack *api.HostedPackView `json:"resourcePack,omitempty"`
	Error        string              `json:"error,omitempty"`
}

// StartResult is returned by "start" and the dev_serve_start tool.
type StartResult struct {
	Instance InstanceSummary `json:"instance"`
	Deployed []DeploySummary `json:"deployed,omitempty"`
}

// ListResult is returned by "list" and the dev_serve_list tool.
type ListResult struct {
	Instances []InstanceSummary `json:"instances"`
	Total     int               `json:"total"`
}

// DeploySummary reports what one deployment did.
type DeploySummary struct {
	Instance string `json:"instance"`
	Kind     string `json:"kind"`
	Strategy string `json:"strategy"`
	Filename string `json:"filename"`
	Path     string `json:"path"`
	Bytes    int    `json:"bytes"`
	SHA256   string `json:"sha256,omitempty"`
	// SHA1 is the hex SHA-1 of a deployed resource pack archive.
	SHA1      string `json:"sha1,omitempty"`
	Command   string `json:"command,omitempty"`
	Reloaded  bool   `json:"reloaded"`
	Restarted bool   `json:"restarted"`
	State     string `json:"state,omitempty"`
	// ResourcePack is the pack the daemon hosts for the instance after the
	// deployment.
	ResourcePack *api.HostedPackView `json:"resourcePack,omitempty"`
}

// ExecResult is returned by "exec" and the dev_serve_exec tool.
type ExecResult struct {
	Instance   string  `json:"instance"`
	Transport  string  `json:"transport"`
	Command    string  `json:"command"`
	Output     string  `json:"output"`
	DurationMs float64 `json:"durationMs"`
}

// LogsResult is returned by "logs" and the dev_serve_logs tool. It carries the
// ranked Top-N diagnostics and the path of the raw log instead of the log
// itself, so a caller reads raw lines on demand.
type LogsResult struct {
	Instance         string           `json:"instance"`
	RawLogPath       string           `json:"rawLogPath"`
	Since            string           `json:"since,omitempty"`
	TotalLines       int              `json:"totalLines"`
	FilteredLines    int              `json:"filteredLines"`
	Diagnostics      []api.Diagnostic `json:"diagnostics"`
	TotalDiagnostics int              `json:"totalDiagnostics"`
	NoiseLines       int              `json:"noiseLines"`
	Counts           map[string]int   `json:"counts,omitempty"`
	Truncated        bool             `json:"truncated"`
	Tail             []string         `json:"tail,omitempty"`
	TailTruncated    bool             `json:"tailTruncated,omitempty"`
}

// ResetResult is returned by "reset" and the dev_serve_reset tool.
type ResetResult struct {
	Instance          InstanceSummary `json:"instance"`
	RestoreDurationMs float64         `json:"restoreDurationMs"`
	RestoredAt        string          `json:"restoredAt"`
}

// StopResult is returned by "stop".
type StopResult struct {
	Instance InstanceSummary `json:"instance"`
}

// DiffResult is returned by "diff" and the dev_serve_diff tool. It carries the
// ranked Top-N differences, the counts per category and the path of the
// complete JSON report instead of every difference, so a caller reads the
// full document only when it needs to. A suite run adds one report per
// scenario.
type DiffResult struct {
	Scenario        string        `json:"scenario"`
	Oracle          diff.Side     `json:"oracle"`
	Target          diff.Side     `json:"target"`
	Passed          bool          `json:"passed"`
	Verdict         string        `json:"verdict"`
	Counts          diff.Counts   `json:"counts"`
	TopDiffs        []diff.Diff   `json:"topDiffs"`
	Truncated       bool          `json:"truncated"`
	ReportPath      string        `json:"reportPath"`
	OracleTracePath string        `json:"oracleTracePath"`
	TargetTracePath string        `json:"targetTracePath"`
	DurationMs      float64       `json:"durationMs"`
	Metrics         diff.Metrics  `json:"metrics"`
	Scenarios       []diff.Report `json:"scenarios,omitempty"`
}

// BenchResult is returned by "bench" and the dev_serve_bench tool. It carries
// the compact MSPT percentiles, the memory trend, the Top-N hotspots and the
// Folia cross-thread exceptions of one load run, plus the path of the complete
// JSON report so a caller reads the full lists only when it needs them.
type BenchResult struct {
	Instance        string                    `json:"instance"`
	Core            string                    `json:"core"`
	Bots            int                       `json:"bots"`
	CompletedBots   int                       `json:"completedBots"`
	Scenario        string                    `json:"scenario"`
	DurationMs      float64                   `json:"durationMs"`
	Exclusive       bool                      `json:"exclusive"`
	BenchmarkValid  bool                      `json:"benchmarkValid"`
	Warning         string                    `json:"warning,omitempty"`
	Profiler        string                    `json:"profiler"`
	MSPT            profiler.MSPTStats        `json:"mspt"`
	Memory          profiler.MemoryTrend      `json:"memory"`
	Hotspots        []profiler.Hotspot        `json:"hotspots"`
	FoliaExceptions []profiler.FoliaException `json:"foliaExceptions"`
	ReportPath      string                    `json:"reportPath"`
}

// summarizeBench projects one benchmark report onto the compact schema.
func summarizeBench(report bench.Report) BenchResult {
	result := BenchResult{
		Instance:        report.Instance,
		Core:            report.Core,
		Bots:            report.Bots,
		CompletedBots:   report.CompletedBots,
		Scenario:        report.Scenario,
		DurationMs:      report.DurationMs,
		Exclusive:       report.Exclusive,
		BenchmarkValid:  report.BenchmarkValid,
		Warning:         report.Warning,
		Profiler:        report.Profiler,
		MSPT:            report.MSPT,
		Memory:          report.Memory,
		Hotspots:        report.Hotspots,
		FoliaExceptions: report.FoliaExceptions,
		ReportPath:      report.ReportPath,
	}
	if result.Hotspots == nil {
		result.Hotspots = []profiler.Hotspot{}
	}
	if result.FoliaExceptions == nil {
		result.FoliaExceptions = []profiler.FoliaException{}
	}
	return result
}

// summarizeInstance projects a daemon instance view onto the compact schema.
func summarizeInstance(view api.InstanceView) InstanceSummary {
	summary := InstanceSummary{
		ID:            view.ID,
		Core:          view.Core,
		Version:       view.Version,
		Build:         view.Build,
		State:         view.State,
		Port:          view.Port,
		RconPort:      view.RconPort,
		Directory:     view.Directory,
		Seed:          view.Seed,
		PID:           view.PID,
		MemoryMB:      view.Quota.MemoryMB,
		CPUs:          view.Quota.CPUs,
		LastRestoreMs: view.LastRestoreMs,
		Error:         view.Error,
	}
	if view.ResourcePack != nil {
		hosted := *view.ResourcePack
		summary.ResourcePack = &hosted
	}
	if len(view.Quota.JVMArgs) > 0 {
		summary.JVMArgs = append([]string(nil), view.Quota.JVMArgs...)
	}
	return summary
}

// summarizeDeploy projects a daemon deploy result onto the compact schema.
func summarizeDeploy(instance string, view api.InstanceView, result api.DeployResult) DeploySummary {
	summary := DeploySummary{
		Instance:  instance,
		Kind:      result.Kind,
		Strategy:  result.Strategy,
		Filename:  result.Filename,
		Path:      result.Path,
		Bytes:     result.Bytes,
		SHA256:    result.SHA256,
		SHA1:      result.SHA1,
		Command:   result.Command,
		Reloaded:  result.Reloaded,
		Restarted: result.Restarted,
		State:     view.State,
	}
	if view.ResourcePack != nil {
		hosted := *view.ResourcePack
		summary.ResourcePack = &hosted
	}
	return summary
}
