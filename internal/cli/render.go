package cli

import (
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/smile-minecraft/mc-dev-serve/internal/api"
)

// renderHealth prints the daemon health in a human-readable form.
func renderHealth(w io.Writer, health api.HealthResponse) {
	fmt.Fprintf(w, "status: %s\n", health.Status)
	if health.Version != "" {
		fmt.Fprintf(w, "version: %s\n", health.Version)
	}
	if health.UptimeSeconds > 0 {
		fmt.Fprintf(w, "uptime: %ds\n", health.UptimeSeconds)
	}
	for _, mount := range []api.MountStatus{health.Mounts.Cache, health.Mounts.Work} {
		state := "ok"
		switch {
		case !mount.Exists:
			state = "missing"
		case !mount.Writable:
			state = "read-only"
		}
		if mount.IsTmpfs {
			state += ", tmpfs"
		}
		line := fmt.Sprintf("mount %s: %s", mount.Path, state)
		if mount.Error != "" {
			line += " (" + mount.Error + ")"
		}
		fmt.Fprintln(w, line)
	}
}

// renderStart prints one started instance plus the plugins deployed to it.
func renderStart(w io.Writer, result StartResult) {
	inst := result.Instance
	fmt.Fprintf(w, "instance %s is %s\n", inst.ID, inst.State)
	fmt.Fprintf(w, "  core:      %s\n", coreLabel(inst))
	fmt.Fprintf(w, "  port:      %d\n", inst.Port)
	if inst.RconPort > 0 {
		fmt.Fprintf(w, "  rcon port: %d\n", inst.RconPort)
	}
	fmt.Fprintf(w, "  directory: %s\n", inst.Directory)
	if inst.PID > 0 {
		fmt.Fprintf(w, "  pid:       %d\n", inst.PID)
	}
	fmt.Fprintf(w, "  quota:     %d MB, %d cpu\n", inst.MemoryMB, inst.CPUs)
	if len(inst.JVMArgs) > 0 {
		fmt.Fprintf(w, "  jvm args:  %s\n", strings.Join(inst.JVMArgs, " "))
	}
	if pack := inst.ResourcePack; pack != nil {
		fmt.Fprintf(w, "  pack:      %s (sha1 %s, %d bytes)\n", pack.URL, pack.SHA1, pack.Size)
	}
	if inst.Error != "" {
		fmt.Fprintf(w, "  error:     %s\n", inst.Error)
	}
	for _, deployed := range result.Deployed {
		fmt.Fprintf(w, "deployed %s -> %s (%s)\n", deployed.Filename, deployed.Path, deployEffect(deployed))
	}
}

// renderList prints every instance of the daemon as a table.
func renderList(w io.Writer, result ListResult) {
	if result.Total == 0 {
		fmt.Fprintln(w, "no instances")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tCORE\tSTATE\tPORT\tPID\tMEMORY\tDIRECTORY")
	for _, inst := range result.Instances {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%d\t%d MB\t%s\n",
			inst.ID, coreLabel(inst), inst.State, inst.Port, inst.PID, inst.MemoryMB, inst.Directory)
	}
	_ = tw.Flush()
	fmt.Fprintf(w, "%d instance(s)\n", result.Total)
}

// renderDeploy prints one deployment.
func renderDeploy(w io.Writer, result DeploySummary) {
	fmt.Fprintf(w, "deployed %s to %s (%s, %s)\n", result.Filename, result.Instance, result.Kind, result.Strategy)
	fmt.Fprintf(w, "  path:    %s\n", result.Path)
	fmt.Fprintf(w, "  bytes:   %d\n", result.Bytes)
	if result.SHA256 != "" {
		fmt.Fprintf(w, "  sha256:  %s\n", result.SHA256)
	}
	fmt.Fprintf(w, "  effect:  %s\n", deployEffect(result))
	if result.Command != "" {
		fmt.Fprintf(w, "  command: %s\n", result.Command)
	}
	if result.State != "" {
		fmt.Fprintf(w, "  state:   %s\n", result.State)
	}
	if pack := result.ResourcePack; pack != nil {
		fmt.Fprintf(w, "  pack:    %s (sha1 %s, %d bytes)\n", pack.URL, pack.SHA1, pack.Size)
	}
}

// renderExec prints one console command and its output.
func renderExec(w io.Writer, result ExecResult) {
	fmt.Fprintf(w, "%s [%s] %s (%.1f ms)\n", result.Instance, result.Transport, result.Command, result.DurationMs)
	if output := strings.TrimRight(result.Output, "\n"); output != "" {
		fmt.Fprintln(w, output)
	} else {
		fmt.Fprintln(w, "(no output)")
	}
}

// renderLogs prints the ranked diagnostics of one instance log.
func renderLogs(w io.Writer, result LogsResult) {
	fmt.Fprintf(w, "%s: %d line(s), %d diagnostic(s), %d noise line(s)\n",
		result.Instance, result.TotalLines, result.TotalDiagnostics, result.NoiseLines)
	fmt.Fprintf(w, "raw log: %s\n", result.RawLogPath)
	if len(result.Counts) > 0 {
		parts := make([]string, 0, len(result.Counts))
		for kind, count := range result.Counts {
			parts = append(parts, fmt.Sprintf("%s=%d", kind, count))
		}
		fmt.Fprintf(w, "counts: %s\n", strings.Join(parts, " "))
	}
	if len(result.Diagnostics) == 0 {
		fmt.Fprintln(w, "no diagnostics")
	} else {
		fmt.Fprintln(w, "top diagnostics:")
		for i, diag := range result.Diagnostics {
			fmt.Fprintf(w, "  %d. [%s/%s] %s x%d at %s\n", i+1, diag.Kind, diag.Severity, diag.Summary, diag.Count, location(diag))
		}
	}
	if result.Truncated {
		fmt.Fprintln(w, "(diagnostics truncated; raise --limit to see more)")
	}
	if len(result.Tail) > 0 {
		fmt.Fprintln(w, "tail:")
		for _, line := range result.Tail {
			fmt.Fprintf(w, "  %s\n", line)
		}
	}
}

// renderReset prints one snapshot restore.
func renderReset(w io.Writer, result ResetResult) {
	fmt.Fprintf(w, "instance %s reset in %.1f ms (state %s)\n", result.Instance.ID, result.RestoreDurationMs, result.Instance.State)
	if result.RestoredAt != "" {
		fmt.Fprintf(w, "  restored at: %s\n", result.RestoredAt)
	}
	fmt.Fprintf(w, "  directory:   %s\n", result.Instance.Directory)
}

// renderStop prints one stopped instance.
func renderStop(w io.Writer, result StopResult) {
	fmt.Fprintf(w, "instance %s is %s\n", result.Instance.ID, result.Instance.State)
}

// coreLabel renders the core with its version when the daemon reports one.
func coreLabel(inst InstanceSummary) string {
	version := inst.Version
	if inst.Build != "" {
		if version != "" {
			version += "#" + inst.Build
		} else {
			version = inst.Build
		}
	}
	if version == "" {
		return inst.Core
	}
	return inst.Core + " " + version
}

// deployEffect describes what a deployment did to the running server.
func deployEffect(result DeploySummary) string {
	switch {
	case result.Restarted:
		return "restarted"
	case result.Reloaded:
		return "reloaded"
	default:
		return "installed"
	}
}

// location renders the source location of a diagnostic.
func location(diag api.Diagnostic) string {
	if diag.File == "" {
		return "unknown"
	}
	if diag.Line == 0 {
		return diag.File
	}
	if diag.Column > 0 {
		return fmt.Sprintf("%s:%d:%d", diag.File, diag.Line, diag.Column)
	}
	return fmt.Sprintf("%s:%d", diag.File, diag.Line)
}
