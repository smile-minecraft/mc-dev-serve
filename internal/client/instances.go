package client

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/smile-minecraft/mc-dev-serve/internal/api"
)

// execWriteGrace is how much longer the client waits than the command timeout
// the daemon applies, so a slow console never fails as a transport error.
const execWriteGrace = 10 * time.Second

// LogsOptions narrows the diagnostic summary of one instance log.
type LogsOptions struct {
	// Since keeps only the lines newer than a duration ("5m") or a timestamp.
	Since string
	// Limit caps the returned diagnostics; zero selects the parser default.
	Limit int
	// Tail returns the last N raw lines when it is positive.
	Tail int
}

// StartInstance posts a start request to POST /api/v1/instances.
func (c *Client) StartInstance(ctx context.Context, req api.StartInstanceRequest) (api.InstanceView, error) {
	var view api.InstanceView
	err := c.post(ctx, api.InstancesPath, req, &view)
	if err != nil {
		return api.InstanceView{}, err
	}
	return view, nil
}

// ListInstances fetches GET /api/v1/instances.
func (c *Client) ListInstances(ctx context.Context) (api.ListInstancesResponse, error) {
	var resp api.ListInstancesResponse
	err := c.get(ctx, api.InstancesPath, &resp)
	if err != nil {
		return api.ListInstancesResponse{}, err
	}
	if resp.Instances == nil {
		resp.Instances = []api.InstanceView{}
	}
	return resp, nil
}

// GetInstance fetches GET /api/v1/instances/{id}.
func (c *Client) GetInstance(ctx context.Context, id string) (api.InstanceView, error) {
	path, err := instanceRoute(id, "")
	if err != nil {
		return api.InstanceView{}, err
	}
	var view api.InstanceView
	err = c.get(ctx, path, &view)
	if err != nil {
		return api.InstanceView{}, err
	}
	return view, nil
}

// DeployInstance posts an artifact to POST /api/v1/instances/{id}/deploy.
func (c *Client) DeployInstance(ctx context.Context, id string, req api.DeployRequest) (api.DeployResponse, error) {
	path, err := instanceRoute(id, api.InstanceDeployAction)
	if err != nil {
		return api.DeployResponse{}, err
	}
	var resp api.DeployResponse
	err = c.post(ctx, path, req, &resp)
	if err != nil {
		return api.DeployResponse{}, err
	}
	return resp, nil
}

// ExecInstance runs one console command through POST /api/v1/instances/{id}/exec.
func (c *Client) ExecInstance(ctx context.Context, id string, req api.ExecRequest) (api.ExecResponse, error) {
	if timeout, err := time.ParseDuration(strings.TrimSpace(req.Timeout)); err == nil && timeout > 0 {
		// The daemon bounds the command itself; the client only needs to
		// outlive it so a slow command is not reported as a transport failure.
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout+execWriteGrace)
		defer cancel()
	}
	path, err := instanceRoute(id, api.InstanceExecAction)
	if err != nil {
		return api.ExecResponse{}, err
	}
	var resp api.ExecResponse
	err = c.post(ctx, path, req, &resp)
	if err != nil {
		return api.ExecResponse{}, err
	}
	return resp, nil
}

// LogsInstance fetches the compact diagnostic summary of one instance log.
func (c *Client) LogsInstance(ctx context.Context, id string, opts LogsOptions) (api.LogsResponse, error) {
	path, err := instanceRoute(id, api.InstanceLogsAction)
	if err != nil {
		return api.LogsResponse{}, err
	}
	var resp api.LogsResponse
	err = c.get(ctx, path+logsQuery(opts), &resp)
	if err != nil {
		return api.LogsResponse{}, err
	}
	if resp.Diagnostics == nil {
		resp.Diagnostics = []api.Diagnostic{}
	}
	return resp, nil
}

// logsQuery renders the optional log filters as a query string.
func logsQuery(opts LogsOptions) string {
	query := url.Values{}
	if since := strings.TrimSpace(opts.Since); since != "" {
		query.Set("since", since)
	}
	if opts.Limit > 0 {
		query.Set("limit", strconv.Itoa(opts.Limit))
	}
	if opts.Tail > 0 {
		query.Set("tail", strconv.Itoa(opts.Tail))
	}
	if len(query) == 0 {
		return ""
	}
	return "?" + query.Encode()
}

// ResetInstance restores the clean snapshot through POST /api/v1/instances/{id}/reset.
func (c *Client) ResetInstance(ctx context.Context, id string) (api.ResetResponse, error) {
	path, err := instanceRoute(id, api.InstanceResetAction)
	if err != nil {
		return api.ResetResponse{}, err
	}
	var resp api.ResetResponse
	err = c.post(ctx, path, nil, &resp)
	if err != nil {
		return api.ResetResponse{}, err
	}
	return resp, nil
}

// StopInstance stops one instance through POST /api/v1/instances/{id}/stop and
// returns the stopped instance view the daemon reports.
func (c *Client) StopInstance(ctx context.Context, id string) (api.InstanceView, error) {
	path, err := instanceRoute(id, api.InstanceStopAction)
	if err != nil {
		return api.InstanceView{}, err
	}
	var view api.InstanceView
	err = c.post(ctx, path, nil, &view)
	if err != nil {
		return api.InstanceView{}, err
	}
	return view, nil
}

// DeleteInstance removes one instance and its directory through
// DELETE /api/v1/instances/{id}.
func (c *Client) DeleteInstance(ctx context.Context, id string) error {
	path, err := instanceRoute(id, "")
	if err != nil {
		return err
	}
	return c.do(ctx, http.MethodDelete, path, nil, nil)
}

// ParseDiagnostics posts build output or a log path to the diagnostics parser.
func (c *Client) ParseDiagnostics(ctx context.Context, req api.DiagnosticsParseRequest) (api.DiagnosticsParseResponse, error) {
	var resp api.DiagnosticsParseResponse
	err := c.post(ctx, api.DiagnosticsParsePath, req, &resp)
	if err != nil {
		return api.DiagnosticsParseResponse{}, err
	}
	if resp.Diagnostics == nil {
		resp.Diagnostics = []api.Diagnostic{}
	}
	return resp, nil
}

// instanceRoute builds the route of one instance (or one instance action)
// after validating the id, so a malformed id never reaches the daemon.
func instanceRoute(id, action string) (string, error) {
	trimmed := strings.TrimSpace(id)
	if trimmed == "" {
		return "", fmt.Errorf("instance id is required")
	}
	if strings.ContainsAny(trimmed, "/?#") {
		return "", fmt.Errorf("invalid instance id %q", id)
	}
	escaped := url.PathEscape(trimmed)
	if action == "" {
		return api.InstancePath(escaped), nil
	}
	return api.InstanceActionPath(escaped, action), nil
}
