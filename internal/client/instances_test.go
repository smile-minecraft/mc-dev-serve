package client

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/smile-minecraft/mc-dev-serve/internal/api"
)

func TestNewValidatesBaseURL(t *testing.T) {
	for _, raw := range []string{
		"ftp://127.0.0.1:7777",
		"127.0.0.1:7777",
		"http://",
		"http:///api/v1",
		"://127.0.0.1",
	} {
		if _, err := New(raw); err == nil {
			t.Fatalf("New(%q) = nil error, want a URL validation error", raw)
		}
	}
	for _, raw := range []string{"http://127.0.0.1:7777", "https://daemon.example/", "http://localhost:7777/base/"} {
		c, err := New(raw)
		if err != nil {
			t.Fatalf("New(%q): %v", raw, err)
		}
		if strings.HasSuffix(c.BaseURL(), "/") {
			t.Fatalf("BaseURL(%q) = %q, want no trailing slash", raw, c.BaseURL())
		}
	}
}

// recordedRequest is one request the fake daemon received.
type recordedRequest struct {
	Method string
	Path   string
	Query  string
	Body   string
}

// fakeDaemon answers the instance routes with canned responses and records
// every request it sees.
type fakeDaemon struct {
	mu       sync.Mutex
	requests []recordedRequest
	server   *httptest.Server
}

func newFakeDaemon(t *testing.T) *fakeDaemon {
	t.Helper()
	d := &fakeDaemon{}
	d.server = httptest.NewServer(http.HandlerFunc(d.handle))
	t.Cleanup(d.server.Close)
	return d
}

func (d *fakeDaemon) handle(w http.ResponseWriter, r *http.Request) {
	var body []byte
	if r.Body != nil {
		body = make([]byte, 0, 256)
		buf := make([]byte, 4096)
		for {
			n, err := r.Body.Read(buf)
			body = append(body, buf[:n]...)
			if err != nil {
				break
			}
		}
	}
	d.mu.Lock()
	d.requests = append(d.requests, recordedRequest{
		Method: r.Method,
		Path:   r.URL.Path,
		Query:  r.URL.RawQuery,
		Body:   string(body),
	})
	d.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.URL.Path == api.InstancesPath && r.Method == http.MethodGet:
		_ = json.NewEncoder(w).Encode(api.ListInstancesResponse{
			Instances: []api.InstanceView{{ID: "paper-1", Core: "paper", State: api.InstanceStateRunning, Port: 25565}},
			Total:     1,
		})
	case r.URL.Path == api.InstancesPath && r.Method == http.MethodPost:
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(api.InstanceView{ID: "paper-1", Core: "paper", State: api.InstanceStateRunning})
	case strings.HasSuffix(r.URL.Path, "/"+api.InstanceDeployAction):
		_ = json.NewEncoder(w).Encode(api.DeployResponse{
			Instance: api.InstanceView{ID: "paper-1", State: api.InstanceStateRunning},
			Deployed: api.DeployResult{Kind: api.DeployKindPlugin, Strategy: api.DeployStrategyReload, Filename: "MyPlugin.jar", Bytes: 3},
		})
	case strings.HasSuffix(r.URL.Path, "/"+api.InstanceExecAction):
		_ = json.NewEncoder(w).Encode(api.ExecResponse{Instance: "paper-1", Transport: api.TransportStdin, Command: "say hi", Output: "hi"})
	case strings.HasSuffix(r.URL.Path, "/"+api.InstanceLogsAction):
		_ = json.NewEncoder(w).Encode(api.LogsResponse{Instance: "paper-1", TotalLines: 3, Diagnostics: nil})
	case strings.HasSuffix(r.URL.Path, "/"+api.InstanceResetAction):
		_ = json.NewEncoder(w).Encode(api.ResetResponse{Instance: api.InstanceView{ID: "paper-1"}, RestoreDurationMs: 12.5})
	case strings.HasSuffix(r.URL.Path, "/"+api.InstanceStopAction):
		_ = json.NewEncoder(w).Encode(api.InstanceView{ID: "paper-1", State: api.InstanceStateStopped})
	case r.Method == http.MethodDelete:
		_ = json.NewEncoder(w).Encode(api.InstanceView{ID: "paper-1", State: api.InstanceStateStopped})
	case r.URL.Path == api.DiagnosticsParsePath:
		_ = json.NewEncoder(w).Encode(api.DiagnosticsParseResponse{TotalDiagnostics: 1})
	default:
		_ = json.NewEncoder(w).Encode(api.InstanceView{ID: "paper-1", Core: "paper", State: api.InstanceStateRunning})
	}
}

func (d *fakeDaemon) last(t *testing.T) recordedRequest {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.requests) == 0 {
		t.Fatal("fake daemon received no request")
	}
	return d.requests[len(d.requests)-1]
}

func TestClientInstanceRoutes(t *testing.T) {
	d := newFakeDaemon(t)
	c, err := New(d.server.URL)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()

	if _, err := c.StartInstance(ctx, api.StartInstanceRequest{Core: "paper", MemoryMB: 512}); err != nil {
		t.Fatalf("StartInstance: %v", err)
	}
	if got := d.last(t); got.Method != http.MethodPost || got.Path != api.InstancesPath {
		t.Fatalf("start request = %+v", got)
	}
	if !strings.Contains(d.last(t).Body, "\"memoryMb\":512") {
		t.Fatalf("start body = %q", d.last(t).Body)
	}

	list, err := c.ListInstances(ctx)
	if err != nil {
		t.Fatalf("ListInstances: %v", err)
	}
	if list.Total != 1 || len(list.Instances) != 1 || list.Instances[0].ID != "paper-1" {
		t.Fatalf("list = %+v", list)
	}
	if got := d.last(t); got.Method != http.MethodGet || got.Path != api.InstancesPath {
		t.Fatalf("list request = %+v", got)
	}

	if _, err := c.GetInstance(ctx, "paper-1"); err != nil {
		t.Fatalf("GetInstance: %v", err)
	}
	if got := d.last(t); got.Path != api.InstancePath("paper-1") {
		t.Fatalf("get request = %+v", got)
	}

	deploy, err := c.DeployInstance(ctx, "paper-1", api.DeployRequest{Kind: api.DeployKindPlugin, Filename: "MyPlugin.jar", Content: "YWJj"})
	if err != nil {
		t.Fatalf("DeployInstance: %v", err)
	}
	if deploy.Deployed.Filename != "MyPlugin.jar" {
		t.Fatalf("deploy = %+v", deploy)
	}
	if got := d.last(t); got.Path != api.InstanceActionPath("paper-1", api.InstanceDeployAction) {
		t.Fatalf("deploy request = %+v", got)
	}

	exec, err := c.ExecInstance(ctx, "paper-1", api.ExecRequest{Command: "say hi"})
	if err != nil {
		t.Fatalf("ExecInstance: %v", err)
	}
	if exec.Output != "hi" || exec.Transport != api.TransportStdin {
		t.Fatalf("exec = %+v", exec)
	}
	if got := d.last(t); got.Method != http.MethodPost || got.Path != api.InstanceActionPath("paper-1", api.InstanceExecAction) {
		t.Fatalf("exec request = %+v", got)
	}

	if _, err := c.LogsInstance(ctx, "paper-1", LogsOptions{}); err != nil {
		t.Fatalf("LogsInstance: %v", err)
	}
	if got := d.last(t); got.Query != "" || got.Method != http.MethodGet {
		t.Fatalf("logs request = %+v", got)
	}
	if _, err := c.LogsInstance(ctx, "paper-1", LogsOptions{Since: "5m", Limit: 3, Tail: 7}); err != nil {
		t.Fatalf("LogsInstance with filters: %v", err)
	}
	if got := d.last(t); !strings.Contains(got.Query, "since=5m") || !strings.Contains(got.Query, "limit=3") || !strings.Contains(got.Query, "tail=7") {
		t.Fatalf("logs query = %+v", got)
	}

	reset, err := c.ResetInstance(ctx, "paper-1")
	if err != nil {
		t.Fatalf("ResetInstance: %v", err)
	}
	if reset.RestoreDurationMs != 12.5 {
		t.Fatalf("reset = %+v", reset)
	}
	if got := d.last(t); got.Path != api.InstanceActionPath("paper-1", api.InstanceResetAction) {
		t.Fatalf("reset request = %+v", got)
	}

	stopped, err := c.StopInstance(ctx, "paper-1")
	if err != nil {
		t.Fatalf("StopInstance: %v", err)
	}
	if stopped.State != api.InstanceStateStopped {
		t.Fatalf("stop = %+v", stopped)
	}
	if got := d.last(t); got.Path != api.InstanceActionPath("paper-1", api.InstanceStopAction) {
		t.Fatalf("stop request = %+v", got)
	}

	if err := c.DeleteInstance(ctx, "paper-1"); err != nil {
		t.Fatalf("DeleteInstance: %v", err)
	}
	if got := d.last(t); got.Method != http.MethodDelete || got.Path != api.InstancePath("paper-1") {
		t.Fatalf("delete request = %+v", got)
	}

	parsed, err := c.ParseDiagnostics(ctx, api.DiagnosticsParseRequest{Text: "boom"})
	if err != nil {
		t.Fatalf("ParseDiagnostics: %v", err)
	}
	if parsed.TotalDiagnostics != 1 {
		t.Fatalf("parse = %+v", parsed)
	}
	if got := d.last(t); got.Method != http.MethodPost || got.Path != api.DiagnosticsParsePath {
		t.Fatalf("parse request = %+v", got)
	}
}

func TestClientInstanceRouteValidation(t *testing.T) {
	d := newFakeDaemon(t)
	c, err := New(d.server.URL)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()

	for _, id := range []string{"", "  ", "paper/1", "paper?x=1"} {
		if _, err := c.GetInstance(ctx, id); err == nil {
			t.Fatalf("GetInstance(%q) = nil error, want validation error", id)
		}
		if _, err := c.ExecInstance(ctx, id, api.ExecRequest{Command: "list"}); err == nil {
			t.Fatalf("ExecInstance(%q) = nil error, want validation error", id)
		}
		if err := c.DeleteInstance(ctx, id); err == nil {
			t.Fatalf("DeleteInstance(%q) = nil error, want validation error", id)
		}
	}
	if len(d.requests) != 0 {
		t.Fatalf("invalid ids reached the daemon: %+v", d.requests)
	}
}

func TestClientInstanceErrorMapping(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(api.ErrorResponse{Code: "instance_not_found", Message: "instance: not found"})
	}))
	defer srv.Close()

	c, err := New(srv.URL)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_, err = c.ResetInstance(context.Background(), "ghost")
	var apiErr *Error
	if !errors.As(err, &apiErr) {
		t.Fatalf("expected *client.Error, got %v", err)
	}
	if apiErr.StatusCode != http.StatusNotFound || apiErr.Code != "instance_not_found" {
		t.Fatalf("unexpected error: %+v", apiErr)
	}
}

func TestDeployFileUploadsBase64(t *testing.T) {
	d := newFakeDaemon(t)
	c, err := New(d.server.URL)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "MyPlugin.jar")
	payload := []byte("PK\x03\x04plugin-bytes")
	if err := os.WriteFile(path, payload, 0o644); err != nil {
		t.Fatalf("write plugin: %v", err)
	}

	resp, err := c.DeployFile(context.Background(), "paper-1", path, DeployFileOptions{Kind: api.DeployKindPlugin, Strategy: api.DeployStrategyReload})
	if err != nil {
		t.Fatalf("DeployFile: %v", err)
	}
	if resp.Deployed.Filename != "MyPlugin.jar" {
		t.Fatalf("deploy = %+v", resp)
	}
	var req api.DeployRequest
	if err := json.Unmarshal([]byte(d.last(t).Body), &req); err != nil {
		t.Fatalf("decode deploy request %q: %v", d.last(t).Body, err)
	}
	if req.Filename != "MyPlugin.jar" || req.Kind != api.DeployKindPlugin || req.Strategy != api.DeployStrategyReload {
		t.Fatalf("deploy request = %+v", req)
	}
	decoded, err := base64.StdEncoding.DecodeString(req.Content)
	if err != nil {
		t.Fatalf("decode upload: %v", err)
	}
	if string(decoded) != string(payload) {
		t.Fatalf("uploaded payload = %q, want %q", decoded, payload)
	}

	// A filename override wins over the local file name.
	if _, err := c.DeployFile(context.Background(), "paper-1", path, DeployFileOptions{Filename: "Fixed.jar"}); err != nil {
		t.Fatalf("DeployFile with override: %v", err)
	}
	req = api.DeployRequest{}
	if err := json.Unmarshal([]byte(d.last(t).Body), &req); err != nil {
		t.Fatalf("decode deploy request: %v", err)
	}
	if req.Filename != "Fixed.jar" {
		t.Fatalf("filename override lost: %+v", req)
	}
}

func TestReadArtifactErrors(t *testing.T) {
	if _, err := ReadArtifact(""); err == nil {
		t.Fatal("expected an error for an empty path")
	}
	if _, err := ReadArtifact(filepath.Join(t.TempDir(), "missing.jar")); err == nil {
		t.Fatal("expected an error for a missing file")
	}
	if _, err := ReadArtifact(t.TempDir()); err == nil {
		t.Fatal("expected an error for a directory")
	}
}
