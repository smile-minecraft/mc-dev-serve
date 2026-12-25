package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smile-minecraft/mc-dev-serve/internal/api"
	"github.com/smile-minecraft/mc-dev-serve/internal/cli"
	"github.com/smile-minecraft/mc-dev-serve/internal/client"
)

// fakeDaemon answers the daemon routes the MCP tools exercise.
type fakeDaemon struct {
	mu       sync.Mutex
	requests []string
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
	body, _ := io.ReadAll(r.Body)
	d.mu.Lock()
	d.requests = append(d.requests, r.Method+" "+r.URL.Path+" "+string(body))
	d.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	view := api.InstanceView{
		ID: "paper-1", Core: "paper", Version: "1.21.4", State: api.InstanceStateRunning,
		Port: 25565, Directory: "/work/paper-1",
		Quota: api.ResourceQuota{MemoryMB: 1024, CPUs: 2, JVMArgs: []string{"-Xmx1024M"}},
	}

	// Any id other than paper-1 is unknown to the daemon.
	if id := instanceFromPath(r.URL.Path); id != "" && id != "paper-1" {
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(api.ErrorResponse{Code: "instance_not_found", Message: "instance: not found"})
		return
	}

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
				Path: "/work/paper-1/plugins/BloodCraft.jar", Bytes: 5, Reloaded: true,
			},
		})
	case strings.HasSuffix(r.URL.Path, "/"+api.InstanceExecAction):
		_ = json.NewEncoder(w).Encode(api.ExecResponse{
			Instance: "paper-1", Transport: api.TransportStdin, Command: "tick freeze", Output: "Frozen", DurationMs: 3.5,
		})
	case strings.HasSuffix(r.URL.Path, "/"+api.InstanceLogsAction):
		_ = json.NewEncoder(w).Encode(api.LogsResponse{
			Instance: "paper-1", RawLogPath: "/work/paper-1/logs/console.log", TotalLines: 40, TotalDiagnostics: 1,
			Diagnostics: []api.Diagnostic{{Kind: "java-stacktrace", Severity: "error", File: "TickHandler.java", Line: 42, Count: 1}},
		})
	case strings.HasSuffix(r.URL.Path, "/"+api.InstanceResetAction):
		_ = json.NewEncoder(w).Encode(api.ResetResponse{Instance: view, RestoreDurationMs: 42.5, RestoredAt: "2026-01-01T00:00:00Z"})
	default:
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(api.ErrorResponse{Code: "not_found", Message: "unknown route " + r.URL.Path})
	}
}

// instanceFromPath extracts the instance id of an instance route.
func instanceFromPath(path string) string {
	if !strings.HasPrefix(path, api.InstancePathPrefix) {
		return ""
	}
	rest := strings.TrimPrefix(path, api.InstancePathPrefix)
	id, _, _ := strings.Cut(rest, "/")
	return id
}

// newServer builds a stdio server wired to the fake daemon.
func newServer(t *testing.T, daemonURL string, in io.Reader, out io.Writer) *Server {
	t.Helper()
	cl, err := client.New(daemonURL)
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	srv, err := New(Options{Version: "test", Ops: cli.NewOps(cl), In: in, Out: out, Err: io.Discard})
	if err != nil {
		t.Fatalf("mcp.New: %v", err)
	}
	return srv
}

// runSession feeds the messages to the server and returns the response lines.
func runSession(t *testing.T, daemonURL string, messages ...string) []string {
	t.Helper()
	var out strings.Builder
	srv := newServer(t, daemonURL, strings.NewReader(strings.Join(messages, "\n")+"\n"), &out)
	if err := srv.Serve(context.Background()); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	trimmed := strings.TrimSpace(out.String())
	if trimmed == "" {
		return nil
	}
	return strings.Split(trimmed, "\n")
}

// decodeResponse decodes one response line.
func decodeResponse(t *testing.T, line string) map[string]any {
	t.Helper()
	var resp map[string]any
	if err := json.Unmarshal([]byte(line), &resp); err != nil {
		t.Fatalf("decode response %q: %v", line, err)
	}
	if resp["jsonrpc"] != "2.0" {
		t.Fatalf("response is not JSON-RPC 2.0: %q", line)
	}
	return resp
}

func TestInitializeAndToolDiscovery(t *testing.T) {
	d := newFakeDaemon(t)
	lines := runSession(t, d.server.URL,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`,
	)
	if len(lines) != 3 {
		t.Fatalf("expected 3 responses, got %d: %v", len(lines), lines)
	}

	init := decodeResponse(t, lines[0])
	result, _ := init["result"].(map[string]any)
	if result["protocolVersion"] != ProtocolVersion {
		t.Fatalf("protocolVersion = %v", result["protocolVersion"])
	}
	serverInfo, _ := result["serverInfo"].(map[string]any)
	if serverInfo["name"] != ServerName || serverInfo["version"] != "test" {
		t.Fatalf("serverInfo = %v", serverInfo)
	}
	capabilities, _ := result["capabilities"].(map[string]any)
	if _, ok := capabilities["tools"]; !ok {
		t.Fatalf("capabilities = %v, want a tools capability", capabilities)
	}

	ping := decodeResponse(t, lines[1])
	if ping["result"] == nil {
		t.Fatalf("ping response = %v", ping)
	}

	list := decodeResponse(t, lines[2])
	listResult, _ := list["result"].(map[string]any)
	tools, _ := listResult["tools"].([]any)
	want := []string{ToolStart, ToolList, ToolDeploy, ToolExec, ToolLogs, ToolReset, ToolDiff, ToolBench}
	if len(tools) != len(want) {
		t.Fatalf("tool count = %d, want %d", len(tools), len(want))
	}
	for i, raw := range tools {
		tool, _ := raw.(map[string]any)
		if tool["name"] != want[i] {
			t.Fatalf("tool %d = %v, want %s", i, tool["name"], want[i])
		}
		if description, _ := tool["description"].(string); len(description) < 20 {
			t.Fatalf("tool %s has no useful description: %q", want[i], description)
		}
		schema, _ := tool["inputSchema"].(map[string]any)
		if schema["type"] != "object" {
			t.Fatalf("tool %s schema type = %v", want[i], schema["type"])
		}
		if _, ok := schema["properties"].(map[string]any); !ok {
			t.Fatalf("tool %s schema has no properties object: %v", want[i], schema)
		}
		if additional, ok := schema["additionalProperties"].(bool); !ok || additional {
			t.Fatalf("tool %s schema must reject unknown properties: %v", want[i], schema)
		}
	}
}

func TestToolCallsReturnStructuredContent(t *testing.T) {
	d := newFakeDaemon(t)
	dir := t.TempDir()
	plugin := filepath.Join(dir, "BloodCraft.jar")
	if err := os.WriteFile(plugin, []byte("bytes"), 0o644); err != nil {
		t.Fatalf("write plugin: %v", err)
	}

	lines := runSession(t, d.server.URL,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"dev_serve_start","arguments":{"core":"paper","memoryMb":1024,"cpus":2}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"dev_serve_list","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"dev_serve_deploy","arguments":{"instance":"paper-1","file":"`+plugin+`"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"dev_serve_exec","arguments":{"instance":"paper-1","command":"tick freeze"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"dev_serve_logs","arguments":{"instance":"paper-1","limit":1}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"dev_serve_reset","arguments":{"instance":"paper-1"}}}`,
	)
	if len(lines) != 6 {
		t.Fatalf("expected 6 responses, got %d: %v", len(lines), lines)
	}
	for i, line := range lines {
		resp := decodeResponse(t, line)
		if resp["error"] != nil {
			t.Fatalf("tool call %d failed: %v", i+1, resp["error"])
		}
		result, _ := resp["result"].(map[string]any)
		if isError, _ := result["isError"].(bool); isError {
			t.Fatalf("tool call %d reported isError: %v", i+1, result)
		}
		structured, ok := result["structuredContent"].(map[string]any)
		if !ok || len(structured) == 0 {
			t.Fatalf("tool call %d has no structuredContent: %v", i+1, result)
		}
		content, _ := result["content"].([]any)
		if len(content) != 1 {
			t.Fatalf("tool call %d content = %v", i+1, content)
		}
		block, _ := content[0].(map[string]any)
		if block["type"] != "text" {
			t.Fatalf("tool call %d content type = %v", i+1, block["type"])
		}
		text, _ := block["text"].(string)
		var fromText map[string]any
		if err := json.Unmarshal([]byte(text), &fromText); err != nil {
			t.Fatalf("tool call %d text is not JSON: %q", i+1, text)
		}
		if !sameJSON(fromText, structured) {
			t.Fatalf("tool call %d text and structuredContent differ:\n%s\n%v", i+1, text, structured)
		}
	}

	// The deploy tool really uploaded the local artifact.
	d.mu.Lock()
	defer d.mu.Unlock()
	joined := strings.Join(d.requests, "\n")
	if !strings.Contains(joined, "POST "+api.InstanceActionPath("paper-1", api.InstanceDeployAction)) {
		t.Fatalf("deploy request missing: %s", joined)
	}
	if !strings.Contains(joined, "\"filename\":\"BloodCraft.jar\"") {
		t.Fatalf("uploaded artifact name missing: %s", joined)
	}
}

func TestProtocolErrors(t *testing.T) {
	d := newFakeDaemon(t)
	cases := []struct {
		name    string
		message string
		code    float64
	}{
		{"invalid json", `{"jsonrpc":"2.0",`, codeParseError},
		{"unknown method", `{"jsonrpc":"2.0","id":1,"method":"resources/list"}`, codeMethodNotFound},
		{"unknown tool", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"dev_serve_diff","arguments":{}}}`, codeInvalidParams},
		{"missing tool name", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{}}`, codeInvalidParams},
		{"missing core", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"dev_serve_start","arguments":{}}}`, codeInvalidParams},
		{"missing command", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"dev_serve_exec","arguments":{"instance":"paper-1"}}}`, codeInvalidParams},
		{"missing instance", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"dev_serve_reset","arguments":{}}}`, codeInvalidParams},
		{"unknown argument", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"dev_serve_list","arguments":{"verbose":true}}}`, codeInvalidParams},
		{"wrong argument type", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"dev_serve_logs","arguments":{"instance":"paper-1","limit":"three"}}}`, codeInvalidParams},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lines := runSession(t, d.server.URL, tc.message)
			if len(lines) != 1 {
				t.Fatalf("expected 1 response, got %d: %v", len(lines), lines)
			}
			resp := decodeResponse(t, lines[0])
			errObj, ok := resp["error"].(map[string]any)
			if !ok {
				t.Fatalf("expected an error response, got %v", resp)
			}
			if errObj["code"] != tc.code {
				t.Fatalf("error code = %v, want %v", errObj["code"], tc.code)
			}
			if message, _ := errObj["message"].(string); message == "" {
				t.Fatalf("error message is empty: %v", errObj)
			}
		})
	}
}

func TestToolRuntimeErrorIsReportedInResult(t *testing.T) {
	d := newFakeDaemon(t)
	lines := runSession(t, d.server.URL,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"dev_serve_reset","arguments":{"instance":"ghost-1"}}}`,
	)
	if len(lines) != 1 {
		t.Fatalf("expected 1 response, got %d", len(lines))
	}
	resp := decodeResponse(t, lines[0])
	if resp["error"] != nil {
		t.Fatalf("a daemon failure must stay a tool result, got %v", resp["error"])
	}
	result, _ := resp["result"].(map[string]any)
	if isError, _ := result["isError"].(bool); !isError {
		t.Fatalf("result = %v, want isError", result)
	}
	content, _ := result["content"].([]any)
	block, _ := content[0].(map[string]any)
	if text, _ := block["text"].(string); !strings.Contains(text, "instance_not_found") {
		t.Fatalf("error text = %v", block["text"])
	}
}

func TestServeEndsAtEOFAndOnCancel(t *testing.T) {
	d := newFakeDaemon(t)

	// EOF ends the session cleanly.
	var out strings.Builder
	srv := newServer(t, d.server.URL, strings.NewReader(""), &out)
	if err := srv.Serve(context.Background()); err != nil {
		t.Fatalf("Serve at EOF: %v", err)
	}
	if out.Len() != 0 {
		t.Fatalf("stdout = %q, want nothing", out.String())
	}

	// A canceled context stops a server that is waiting on stdin.
	pr, pw := io.Pipe()
	defer func() { _ = pw.Close() }()
	srv = newServer(t, d.server.URL, pr, io.Discard)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx) }()
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Serve error = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return after the context was canceled")
	}

	// A canceled context also stops a tool that is already running.
	block := make(chan struct{})
	blocking := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-block
	}))
	defer func() {
		close(block)
		blocking.Close()
	}()
	pr2, pw2 := io.Pipe()
	defer func() { _ = pw2.Close() }()
	srv = newServer(t, blocking.URL, pr2, io.Discard)
	ctx2, cancel2 := context.WithCancel(context.Background())
	done2 := make(chan error, 1)
	go func() { done2 <- srv.Serve(ctx2) }()
	if _, err := io.WriteString(pw2, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"dev_serve_list","arguments":{}}}`+"\n"); err != nil {
		t.Fatalf("write message: %v", err)
	}
	cancel2()
	select {
	case err := <-done2:
		if !errors.Is(err, context.Canceled) && err != nil {
			t.Fatalf("Serve error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return after the context was canceled mid-request")
	}
}

func TestNewValidation(t *testing.T) {
	if _, err := New(Options{In: strings.NewReader(""), Out: io.Discard}); err == nil {
		t.Fatal("New without an operation layer must fail")
	}
	cl, err := client.New("http://127.0.0.1:1")
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	ops := cli.NewOps(cl)
	if _, err := New(Options{Ops: ops, Out: io.Discard}); err == nil {
		t.Fatal("New without an input reader must fail")
	}
	if _, err := New(Options{Ops: ops, In: strings.NewReader("")}); err == nil {
		t.Fatal("New without an output writer must fail")
	}
	if _, err := New(Options{Ops: ops, In: strings.NewReader(""), Out: io.Discard}); err != nil {
		t.Fatalf("New: %v", err)
	}
}

// sameJSON compares two decoded JSON documents.
func sameJSON(a, b map[string]any) bool {
	left, err := json.Marshal(a)
	if err != nil {
		return false
	}
	right, err := json.Marshal(b)
	if err != nil {
		return false
	}
	return string(left) == string(right)
}
