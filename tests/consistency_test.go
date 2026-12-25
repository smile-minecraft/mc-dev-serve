package tests

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smile-minecraft/mc-dev-serve/internal/api"
	"github.com/smile-minecraft/mc-dev-serve/internal/cli"
	"github.com/smile-minecraft/mc-dev-serve/internal/client"
	"github.com/smile-minecraft/mc-dev-serve/internal/mcp"
)

// cannedDaemon answers every Phase 1 route with a fixed response, so the CLI
// and the MCP server can be compared byte for byte.
type cannedDaemon struct {
	server *httptest.Server
}

func newCannedDaemon(t *testing.T) *cannedDaemon {
	t.Helper()
	d := &cannedDaemon{}
	d.server = httptest.NewServer(http.HandlerFunc(d.handle))
	t.Cleanup(d.server.Close)
	return d
}

func (d *cannedDaemon) view() api.InstanceView {
	return api.InstanceView{
		ID:            "paper-1",
		Core:          "paper",
		Version:       "1.21.4",
		Build:         "1",
		State:         api.InstanceStateRunning,
		Port:          25565,
		RconPort:      25575,
		Directory:     "/work/paper-1",
		Seed:          "1234",
		PID:           4242,
		Quota:         api.ResourceQuota{MemoryMB: 1024, CPUs: 2, JVMArgs: []string{"-Xms512M", "-Xmx1024M", "-XX:ActiveProcessorCount=2"}},
		LastRestoreMs: 0,
	}
}

func (d *cannedDaemon) handle(w http.ResponseWriter, r *http.Request) {
	_, _ = io.Copy(io.Discard, r.Body)
	w.Header().Set("Content-Type", "application/json")
	view := d.view()
	switch {
	case r.URL.Path == api.InstancesPath && r.Method == http.MethodGet:
		_ = json.NewEncoder(w).Encode(api.ListInstancesResponse{Instances: []api.InstanceView{view}, Total: 1})
	case r.URL.Path == api.InstancesPath && r.Method == http.MethodPost:
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(view)
	case strings.HasSuffix(r.URL.Path, "/"+api.InstanceDeployAction):
		_ = json.NewEncoder(w).Encode(api.DeployResponse{
			Instance: view,
			Deployed: api.DeployResult{
				Kind: api.DeployKindPlugin, Strategy: api.DeployStrategyReload, Filename: "BloodCraft.jar",
				Path: "/work/paper-1/plugins/BloodCraft.jar", Bytes: 18,
				SHA256:  "4a0d1f2d3b4c5d6e7f8091a2b3c4d5e6f708192a3b4c5d6e7f8091a2b3c4d5e6",
				Command: "reload confirm", Reloaded: true,
			},
		})
	case strings.HasSuffix(r.URL.Path, "/"+api.InstanceExecAction):
		_ = json.NewEncoder(w).Encode(api.ExecResponse{
			Instance: "paper-1", Transport: api.TransportStdin, Command: "tick freeze",
			Output: "Frozen the tick loop", DurationMs: 12.5,
		})
	case strings.HasSuffix(r.URL.Path, "/"+api.InstanceLogsAction):
		_ = json.NewEncoder(w).Encode(api.LogsResponse{
			Instance: "paper-1", RawLogPath: "/work/paper-1/logs/console.log", TotalLines: 120,
			FilteredLines: 40, TotalDiagnostics: 1, NoiseLines: 80, Truncated: true,
			Counts: map[string]int{"java-stacktrace": 1},
			Diagnostics: []api.Diagnostic{{
				Kind: "java-stacktrace", Severity: "error", Summary: "java.lang.IllegalStateException",
				File: "TickHandler.java", Line: 42, Count: 1, FirstLine: 3,
			}},
		})
	case strings.HasSuffix(r.URL.Path, "/"+api.InstanceResetAction):
		_ = json.NewEncoder(w).Encode(api.ResetResponse{Instance: view, RestoreDurationMs: 87.5, RestoredAt: "2026-01-01T00:00:00Z"})
	default:
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(api.ErrorResponse{Code: "not_found", Message: "unknown route " + r.URL.Path})
	}
}

// runCLIJSON runs one CLI command with --json and returns the decoded document.
func runCLIJSON(t *testing.T, daemonURL string, args ...string) map[string]any {
	t.Helper()
	var out, errOut strings.Builder
	full := append(args, "--daemon-url", daemonURL, "--json")
	if code := cli.Run(context.Background(), full, cli.Options{Version: "e2e", Stdout: &out, Stderr: &errOut}); code != 0 {
		t.Fatalf("cli %v exit code = %d, stderr: %s", args, code, errOut.String())
	}
	if errOut.Len() != 0 {
		t.Fatalf("cli %v wrote to stderr: %q", args, errOut.String())
	}
	var document map[string]any
	if err := json.Unmarshal([]byte(out.String()), &document); err != nil {
		t.Fatalf("cli %v printed invalid JSON %q: %v", args, out.String(), err)
	}
	return document
}

// runMCPTool calls one tool through a stdio server and returns its structured
// content.
func runMCPTool(t *testing.T, daemonURL, name string, args map[string]any) map[string]any {
	t.Helper()
	cl, err := client.New(daemonURL)
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	request := map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params":  map[string]any{"name": name, "arguments": args},
	}
	payload, err := json.Marshal(request)
	if err != nil {
		t.Fatalf("encode request: %v", err)
	}

	var out strings.Builder
	srv, err := mcp.New(mcp.Options{
		Version: "e2e",
		Ops:     cli.NewOps(cl),
		In:      strings.NewReader(string(payload) + "\n"),
		Out:     &out,
		Err:     io.Discard,
	})
	if err != nil {
		t.Fatalf("mcp.New: %v", err)
	}
	if err := srv.Serve(context.Background()); err != nil {
		t.Fatalf("Serve: %v", err)
	}

	var response struct {
		Result struct {
			StructuredContent map[string]any `json:"structuredContent"`
			IsError           bool           `json:"isError"`
		} `json:"result"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out.String())), &response); err != nil {
		t.Fatalf("decode %s response %q: %v", name, out.String(), err)
	}
	if response.Error != nil {
		t.Fatalf("tool %s failed: %s", name, response.Error.Message)
	}
	if response.Result.IsError {
		t.Fatalf("tool %s reported an error", name)
	}
	return response.Result.StructuredContent
}

// TestCLIJSONMatchesMCPTools asserts that every Phase 1 command prints exactly
// the structured content of its MCP counterpart.
func TestCLIJSONMatchesMCPTools(t *testing.T) {
	d := newCannedDaemon(t)
	pluginPath := filepath.Join(t.TempDir(), "BloodCraft.jar")
	if err := os.WriteFile(pluginPath, []byte("PK\x03\x04bloodcraft"), 0o644); err != nil {
		t.Fatalf("write plugin: %v", err)
	}

	cases := []struct {
		name string
		cli  []string
		tool string
		args map[string]any
	}{
		{
			name: "start",
			cli:  []string{"start", "--id", "paper-1", "--core", "paper", "--memory", "1024", "--cpus", "2", "--seed", "1234"},
			tool: mcp.ToolStart,
			args: map[string]any{"id": "paper-1", "core": "paper", "memoryMb": 1024, "cpus": 2, "seed": "1234"},
		},
		{
			name: "list",
			cli:  []string{"list"},
			tool: mcp.ToolList,
			args: map[string]any{},
		},
		{
			name: "deploy",
			cli:  []string{"deploy", "paper-1", "--file", pluginPath, "--kind", "plugin", "--strategy", "reload"},
			tool: mcp.ToolDeploy,
			args: map[string]any{"instance": "paper-1", "file": pluginPath, "kind": "plugin", "strategy": "reload"},
		},
		{
			name: "exec",
			cli:  []string{"exec", "paper-1", "--transport", "stdin", "--timeout", "5s", "tick", "freeze"},
			tool: mcp.ToolExec,
			args: map[string]any{"instance": "paper-1", "transport": "stdin", "timeout": "5s", "command": "tick freeze"},
		},
		{
			name: "logs",
			cli:  []string{"logs", "paper-1", "--limit", "1", "--tail", "3", "--since", "5m"},
			tool: mcp.ToolLogs,
			args: map[string]any{"instance": "paper-1", "limit": 1, "tail": 3, "since": "5m"},
		},
		{
			name: "reset",
			cli:  []string{"reset", "paper-1"},
			tool: mcp.ToolReset,
			args: map[string]any{"instance": "paper-1"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fromCLI := runCLIJSON(t, d.server.URL, tc.cli...)
			fromMCP := runMCPTool(t, d.server.URL, tc.tool, tc.args)

			left, err := json.Marshal(fromCLI)
			if err != nil {
				t.Fatalf("encode CLI output: %v", err)
			}
			right, err := json.Marshal(fromMCP)
			if err != nil {
				t.Fatalf("encode MCP output: %v", err)
			}
			if string(left) != string(right) {
				t.Fatalf("CLI --json and %s differ:\ncli: %s\nmcp: %s", tc.tool, left, right)
			}
		})
	}
}

// TestCLIJSONMatchesMCPSchemaOnTheRealDaemon checks the same equivalence
// against the real daemon, comparing the key structure of every result.
func TestCLIJSONMatchesMCPSchemaOnTheRealDaemon(t *testing.T) {
	d := startTestDaemon(t)
	pluginPath := writePlugin(t, "BloodCraft.jar", []byte("PK\x03\x04bloodcraft"))

	pairs := []struct {
		name string
		cli  []string
		tool string
		args map[string]any
	}{
		{
			// The two calls need distinct ids: the first one creates paper-1
			// and every later case works on that instance.
			name: "start",
			cli:  []string{"start", "--id", "paper-1", "--core", "paper", "--memory", "512", "--cpus", "1"},
			tool: mcp.ToolStart,
			args: map[string]any{"id": "paper-2", "core": "paper", "memoryMb": 512, "cpus": 1},
		},
		{
			name: "list",
			cli:  []string{"list"},
			tool: mcp.ToolList,
			args: map[string]any{},
		},
		{
			name: "deploy",
			cli:  []string{"deploy", "paper-1", "--file", pluginPath},
			tool: mcp.ToolDeploy,
			args: map[string]any{"instance": "paper-1", "file": pluginPath},
		},
		{
			name: "exec",
			cli:  []string{"exec", "paper-1", "--transport", "stdin", "say", "hi"},
			tool: mcp.ToolExec,
			args: map[string]any{"instance": "paper-1", "transport": "stdin", "command": "say hi"},
		},
		{
			name: "logs",
			cli:  []string{"logs", "paper-1", "--limit", "2"},
			tool: mcp.ToolLogs,
			args: map[string]any{"instance": "paper-1", "limit": 2},
		},
		{
			name: "reset",
			cli:  []string{"reset", "paper-1"},
			tool: mcp.ToolReset,
			args: map[string]any{"instance": "paper-1"},
		},
	}

	for _, tc := range pairs {
		t.Run(tc.name, func(t *testing.T) {
			fromCLI := runCLIJSON(t, d.URL, tc.cli...)
			fromMCP := runMCPTool(t, d.URL, tc.tool, tc.args)

			cliKeys := jsonKeys(t, fromCLI)
			mcpKeys := jsonKeys(t, fromMCP)
			if cliKeys != mcpKeys {
				t.Fatalf("CLI --json and %s expose different keys:\ncli: %s\nmcp: %s", tc.tool, cliKeys, mcpKeys)
			}
		})
	}
}

// jsonKeys renders the sorted key structure of a decoded JSON document.
func jsonKeys(t *testing.T, document map[string]any) string {
	t.Helper()
	keys := make([]string, 0, len(document))
	for key := range document {
		keys = append(keys, key)
	}
	sortStrings(keys)
	encoded, err := json.Marshal(keys)
	if err != nil {
		t.Fatalf("encode keys: %v", err)
	}
	return string(encoded)
}

// sortStrings sorts a slice of strings in place.
func sortStrings(values []string) {
	for i := 1; i < len(values); i++ {
		for j := i; j > 0 && values[j] < values[j-1]; j-- {
			values[j], values[j-1] = values[j-1], values[j]
		}
	}
}
