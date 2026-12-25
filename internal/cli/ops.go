package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/smile-minecraft/mc-dev-serve/internal/api"
	"github.com/smile-minecraft/mc-dev-serve/internal/client"
)

// Ops is the single implementation of the Phase 1 operations. The thin CLI and
// the stdio MCP server both call it, so the two surfaces cannot drift apart.
type Ops struct {
	client *client.Client
}

// NewOps builds the operation layer on top of one daemon client.
func NewOps(c *client.Client) *Ops { return &Ops{client: c} }

// Client returns the daemon client the operations talk to.
func (o *Ops) Client() *client.Client { return o.client }

// StartParams describes one start request.
type StartParams struct {
	ID       string
	Core     string
	Version  string
	Build    string
	Port     int
	MemoryMB int
	CPUs     int
	Seed     string
	// Pack is a local mc-asset manifest.json or pack .zip the daemon hosts and
	// writes into server.properties of the instance.
	Pack string
	// Plugins lists local artifact paths deployed after the instance runs.
	Plugins []string
}

// DeployParams describes one deploy request.
type DeployParams struct {
	Instance string
	// File is the local artifact the CLI or MCP server uploads.
	File string
	// Filename overrides the name the artifact is stored under.
	Filename string
	Kind     string
	Strategy string
	Command  string
}

// ExecParams describes one console command.
type ExecParams struct {
	Instance  string
	Command   string
	Transport string
	Timeout   string
}

// LogsParams describes one diagnostic summary request.
type LogsParams struct {
	Instance string
	Since    string
	Limit    int
	Tail     int
}

// ResetParams describes one snapshot reset.
type ResetParams struct {
	Instance string
}

// StopParams describes one stop request.
type StopParams struct {
	Instance string
}

// Start launches one instance and deploys every requested plugin to it.
func (o *Ops) Start(ctx context.Context, params StartParams) (StartResult, error) {
	core := strings.ToLower(strings.TrimSpace(params.Core))
	if core == "" {
		return StartResult{}, errors.New("core is required")
	}
	if params.Port < 0 {
		return StartResult{}, fmt.Errorf("port %d must not be negative", params.Port)
	}
	if params.MemoryMB < 0 {
		return StartResult{}, fmt.Errorf("memory %d must not be negative", params.MemoryMB)
	}
	if params.CPUs < 0 {
		return StartResult{}, fmt.Errorf("cpus %d must not be negative", params.CPUs)
	}

	req := api.StartInstanceRequest{
		ID:       strings.TrimSpace(params.ID),
		Core:     core,
		Version:  strings.TrimSpace(params.Version),
		Build:    strings.TrimSpace(params.Build),
		Port:     params.Port,
		MemoryMB: params.MemoryMB,
		CPUs:     params.CPUs,
	}
	if seed := strings.TrimSpace(params.Seed); seed != "" {
		req.World = &api.WorldOptions{Seed: &seed}
	}
	if pack := strings.TrimSpace(params.Pack); pack != "" {
		upload, err := client.ReadPackUpload(pack)
		if err != nil {
			return StartResult{}, err
		}
		req.Pack = &upload
	}

	view, err := o.client.StartInstance(ctx, req)
	if err != nil {
		return StartResult{}, err
	}
	result := StartResult{Instance: summarizeInstance(view)}
	for _, path := range params.Plugins {
		trimmed := strings.TrimSpace(path)
		if trimmed == "" {
			continue
		}
		deployed, err := o.client.DeployFile(ctx, view.ID, trimmed, client.DeployFileOptions{
			Kind:     api.DeployKindPlugin,
			Strategy: api.DeployStrategyReload,
		})
		if err != nil {
			return result, fmt.Errorf("deploy %s: %w", trimmed, err)
		}
		result.Deployed = append(result.Deployed, summarizeDeploy(view.ID, deployed.Instance, deployed.Deployed))
	}
	return result, nil
}

// List returns every instance the daemon knows about.
func (o *Ops) List(ctx context.Context) (ListResult, error) {
	resp, err := o.client.ListInstances(ctx)
	if err != nil {
		return ListResult{}, err
	}
	result := ListResult{Instances: make([]InstanceSummary, 0, len(resp.Instances)), Total: resp.Total}
	for _, view := range resp.Instances {
		result.Instances = append(result.Instances, summarizeInstance(view))
	}
	return result, nil
}

// Deploy uploads one local artifact and installs it into an instance.
func (o *Ops) Deploy(ctx context.Context, params DeployParams) (DeploySummary, error) {
	id, err := requireInstance(params.Instance)
	if err != nil {
		return DeploySummary{}, err
	}
	file := strings.TrimSpace(params.File)
	if file == "" {
		return DeploySummary{}, errors.New("artifact file is required")
	}
	kind, err := normalizeKind(params.Kind)
	if err != nil {
		return DeploySummary{}, err
	}
	strategy, err := normalizeStrategy(params.Strategy)
	if err != nil {
		return DeploySummary{}, err
	}

	resp, err := o.client.DeployFile(ctx, id, file, client.DeployFileOptions{
		Kind:     kind,
		Strategy: strategy,
		Command:  strings.TrimSpace(params.Command),
		Filename: strings.TrimSpace(params.Filename),
	})
	if err != nil {
		return DeploySummary{}, err
	}
	return summarizeDeploy(id, resp.Instance, resp.Deployed), nil
}

// Exec runs one console command on an instance.
func (o *Ops) Exec(ctx context.Context, params ExecParams) (ExecResult, error) {
	id, err := requireInstance(params.Instance)
	if err != nil {
		return ExecResult{}, err
	}
	command := strings.TrimSpace(params.Command)
	if command == "" {
		return ExecResult{}, errors.New("command is required")
	}
	transport, err := normalizeTransport(params.Transport)
	if err != nil {
		return ExecResult{}, err
	}

	resp, err := o.client.ExecInstance(ctx, id, api.ExecRequest{
		Command:   command,
		Transport: transport,
		Timeout:   strings.TrimSpace(params.Timeout),
	})
	if err != nil {
		return ExecResult{}, err
	}
	return ExecResult{
		Instance:   resp.Instance,
		Transport:  resp.Transport,
		Command:    resp.Command,
		Output:     resp.Output,
		DurationMs: resp.DurationMs,
	}, nil
}

// Logs returns the ranked Top-N diagnostics of one instance log.
func (o *Ops) Logs(ctx context.Context, params LogsParams) (LogsResult, error) {
	id, err := requireInstance(params.Instance)
	if err != nil {
		return LogsResult{}, err
	}
	if params.Limit < 0 {
		return LogsResult{}, fmt.Errorf("limit %d must not be negative", params.Limit)
	}
	if params.Tail < 0 {
		return LogsResult{}, fmt.Errorf("tail %d must not be negative", params.Tail)
	}

	resp, err := o.client.LogsInstance(ctx, id, client.LogsOptions{
		Since: strings.TrimSpace(params.Since),
		Limit: params.Limit,
		Tail:  params.Tail,
	})
	if err != nil {
		return LogsResult{}, err
	}
	diagnostics := resp.Diagnostics
	if diagnostics == nil {
		diagnostics = []api.Diagnostic{}
	}
	return LogsResult{
		Instance:         resp.Instance,
		RawLogPath:       resp.RawLogPath,
		Since:            resp.Since,
		TotalLines:       resp.TotalLines,
		FilteredLines:    resp.FilteredLines,
		Diagnostics:      diagnostics,
		TotalDiagnostics: resp.TotalDiagnostics,
		NoiseLines:       resp.NoiseLines,
		Counts:           resp.Counts,
		Truncated:        resp.Truncated,
		Tail:             resp.Tail,
		TailTruncated:    resp.TailTruncated,
	}, nil
}

// Reset restores the clean snapshot of one instance.
func (o *Ops) Reset(ctx context.Context, params ResetParams) (ResetResult, error) {
	id, err := requireInstance(params.Instance)
	if err != nil {
		return ResetResult{}, err
	}
	resp, err := o.client.ResetInstance(ctx, id)
	if err != nil {
		return ResetResult{}, err
	}
	return ResetResult{
		Instance:          summarizeInstance(resp.Instance),
		RestoreDurationMs: resp.RestoreDurationMs,
		RestoredAt:        resp.RestoredAt,
	}, nil
}

// Stop gracefully stops one instance.
func (o *Ops) Stop(ctx context.Context, params StopParams) (StopResult, error) {
	id, err := requireInstance(params.Instance)
	if err != nil {
		return StopResult{}, err
	}
	view, err := o.client.StopInstance(ctx, id)
	if err != nil {
		return StopResult{}, err
	}
	return StopResult{Instance: summarizeInstance(view)}, nil
}

// requireInstance validates an instance id shared by every operation.
func requireInstance(id string) (string, error) {
	trimmed := strings.TrimSpace(id)
	if trimmed == "" {
		return "", errors.New("instance is required")
	}
	return trimmed, nil
}

// normalizeKind validates the deploy artifact kind.
func normalizeKind(kind string) (string, error) {
	switch normalized := strings.ToLower(strings.TrimSpace(kind)); normalized {
	case "":
		return api.DeployKindPlugin, nil
	case api.DeployKindPlugin, api.DeployKindCore, api.DeployKindPack:
		return normalized, nil
	default:
		return "", fmt.Errorf("unsupported kind %q: use %s, %s or %s", kind, api.DeployKindPlugin, api.DeployKindCore, api.DeployKindPack)
	}
}

// normalizeStrategy validates the deploy strategy.
func normalizeStrategy(strategy string) (string, error) {
	switch normalized := strings.ToLower(strings.TrimSpace(strategy)); normalized {
	case "":
		return api.DeployStrategyReload, nil
	case api.DeployStrategyReload, api.DeployStrategyRestart:
		return normalized, nil
	default:
		return "", fmt.Errorf("unsupported strategy %q: use %s or %s", strategy, api.DeployStrategyReload, api.DeployStrategyRestart)
	}
}

// normalizeTransport validates the console transport.
func normalizeTransport(transport string) (string, error) {
	switch normalized := strings.ToLower(strings.TrimSpace(transport)); normalized {
	case "":
		return api.TransportAuto, nil
	case api.TransportAuto, api.TransportStdin, api.TransportRcon, api.TransportMSMP:
		return normalized, nil
	default:
		return "", fmt.Errorf("unsupported transport %q: use %s, %s, %s or %s",
			transport, api.TransportAuto, api.TransportStdin, api.TransportRcon, api.TransportMSMP)
	}
}
