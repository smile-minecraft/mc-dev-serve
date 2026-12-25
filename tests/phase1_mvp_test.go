package tests

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/smile-minecraft/mc-dev-serve/internal/api"
	"github.com/smile-minecraft/mc-dev-serve/internal/cli"
	"github.com/smile-minecraft/mc-dev-serve/internal/client"
	"github.com/smile-minecraft/mc-dev-serve/internal/mcp"
)

// TestPhase1DoD walks the whole Phase 1 loop on one daemon: two cores running
// side by side, a plugin deploy, console commands, a stacktrace the diagnostics
// parser compresses, a fixed plugin deploy, a fast snapshot reset, a health
// check and a graceful shutdown.
func TestPhase1DoD(t *testing.T) {
	d := startTestDaemon(t)
	ops := cli.NewOps(d.Client)
	ctx := context.Background()

	// 1. Paper and PumpkinMC start in the same daemon, fully isolated.
	paper, err := ops.Start(ctx, cli.StartParams{ID: "paper-1", Core: "paper", MemoryMB: 1024, CPUs: 2, Seed: "1234"})
	if err != nil {
		t.Fatalf("start paper: %v", err)
	}
	pumpkin, err := ops.Start(ctx, cli.StartParams{ID: "pumpkin-1", Core: "pumpkin", MemoryMB: 512, CPUs: 1})
	if err != nil {
		t.Fatalf("start pumpkin: %v", err)
	}
	if paper.Instance.State != api.InstanceStateRunning || pumpkin.Instance.State != api.InstanceStateRunning {
		t.Fatalf("instances are not running: paper=%+v pumpkin=%+v", paper.Instance, pumpkin.Instance)
	}
	if paper.Instance.Directory == pumpkin.Instance.Directory {
		t.Fatalf("both instances share the directory %s", paper.Instance.Directory)
	}
	if paper.Instance.Port == pumpkin.Instance.Port {
		t.Fatalf("both instances share the port %d", paper.Instance.Port)
	}
	if paper.Instance.PID == pumpkin.Instance.PID || paper.Instance.PID == 0 {
		t.Fatalf("instance pids are not distinct: paper=%d pumpkin=%d", paper.Instance.PID, pumpkin.Instance.PID)
	}
	if !contains(paper.Instance.JVMArgs, "-Xmx1024M") || !contains(paper.Instance.JVMArgs, "-XX:ActiveProcessorCount=2") {
		t.Fatalf("paper jvm args = %v, want the -Xmx and processor quota flags", paper.Instance.JVMArgs)
	}
	if paper.Instance.MemoryMB != 1024 || paper.Instance.CPUs != 2 {
		t.Fatalf("paper quota = %d MB / %d cpu", paper.Instance.MemoryMB, paper.Instance.CPUs)
	}
	pumpkinView, err := d.Client.GetInstance(ctx, "pumpkin-1")
	if err != nil {
		t.Fatalf("get pumpkin: %v", err)
	}
	if !contains(pumpkinView.Quota.Env, "MC_DEV_SERVE_MEMORY_MB=512") || !contains(pumpkinView.Quota.Env, "GOMAXPROCS=1") {
		t.Fatalf("pumpkin quota env = %v, want the memory and cpu quota", pumpkinView.Quota.Env)
	}

	listed, err := ops.List(ctx)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if listed.Total != 2 {
		t.Fatalf("list total = %d, want 2", listed.Total)
	}

	// 2. Upload and deploy a plugin into the running paper instance.
	pluginPath := writePlugin(t, "BloodCraft.jar", []byte("PK\x03\x04bloodcraft-v1"))
	deployed, err := ops.Deploy(ctx, cli.DeployParams{Instance: "paper-1", File: pluginPath, Strategy: api.DeployStrategyReload})
	if err != nil {
		t.Fatalf("deploy plugin: %v", err)
	}
	if deployed.Kind != api.DeployKindPlugin || deployed.Filename != "BloodCraft.jar" || !deployed.Reloaded {
		t.Fatalf("deploy result = %+v", deployed)
	}
	if !strings.HasPrefix(deployed.Path, paper.Instance.Directory) {
		t.Fatalf("plugin path %s is outside the instance directory %s", deployed.Path, paper.Instance.Directory)
	}
	if !strings.HasPrefix(deployed.Path, paper.Instance.Directory+"/plugins/") {
		t.Fatalf("plugin path %s is not in the plugins directory", deployed.Path)
	}
	wantSHA := sha256.Sum256([]byte("PK\x03\x04bloodcraft-v1"))
	if deployed.SHA256 != hex.EncodeToString(wantSHA[:]) {
		t.Fatalf("deploy sha256 = %s, want %s", deployed.SHA256, hex.EncodeToString(wantSHA[:]))
	}
	if got, err := os.ReadFile(deployed.Path); err != nil || string(got) != "PK\x03\x04bloodcraft-v1" {
		t.Fatalf("installed plugin = %q (%v)", got, err)
	}

	// 3. Console commands: a chat line and the deterministic tick primitives.
	for _, command := range []string{"say hello from the sandbox", "/tick freeze", "/tick step 20"} {
		res, err := ops.Exec(ctx, cli.ExecParams{Instance: "paper-1", Command: command, Transport: api.TransportStdin, Timeout: "10s"})
		if err != nil {
			t.Fatalf("exec %q: %v", command, err)
		}
		want := "helper: command " + strings.TrimPrefix(command, "/")
		if !strings.Contains(res.Output, want) {
			t.Fatalf("exec %q output = %q, want it to contain %q", command, res.Output, want)
		}
		if res.Transport != api.TransportStdin || res.Instance != "paper-1" {
			t.Fatalf("exec %q result = %+v", command, res)
		}
	}

	// 4. The plugin throws: the raw stacktrace reaches the log, the API only
	// hands back the compressed Top-N diagnostics.
	logPath, err := d.Manager.LogPath("paper-1")
	if err != nil {
		t.Fatalf("log path: %v", err)
	}
	stacktrace := strings.Join([]string{
		"[12:00:01] [Server thread/ERROR]: java.lang.IllegalStateException: world state is broken",
		"\tat com.example.plugin.TickHandler.run(TickHandler.java:42)",
		"[12:00:02] [Server thread/ERROR]: java.lang.NullPointerException: null",
		"\tat com.example.plugin.WorldState.get(WorldState.java:88)",
		"[12:00:03] [Server thread/INFO]: Saved the game",
	}, "\n") + "\n"
	appendLog(t, logPath, stacktrace)

	logs, err := ops.Logs(ctx, cli.LogsParams{Instance: "paper-1", Limit: 1})
	if err != nil {
		t.Fatalf("logs: %v", err)
	}
	if logs.RawLogPath != logPath {
		t.Fatalf("raw log path = %q, want %q", logs.RawLogPath, logPath)
	}
	if len(logs.Diagnostics) != 1 {
		t.Fatalf("diagnostics = %+v, want the Top-1 summary", logs.Diagnostics)
	}
	if logs.TotalDiagnostics != 2 || !logs.Truncated {
		t.Fatalf("total diagnostics = %d, truncated = %v", logs.TotalDiagnostics, logs.Truncated)
	}
	diagnostic := logs.Diagnostics[0]
	if diagnostic.Kind != "java-stacktrace" || diagnostic.File != "TickHandler.java" || diagnostic.Line != 42 {
		t.Fatalf("diagnostic = %+v, want the file and line of the first frame", diagnostic)
	}
	if len(logs.Tail) != 0 {
		t.Fatalf("tail = %v, want raw lines only on request", logs.Tail)
	}
	encoded, err := json.Marshal(logs)
	if err != nil {
		t.Fatalf("encode logs: %v", err)
	}
	if strings.Contains(string(encoded), "at com.example.plugin") || strings.Contains(string(encoded), "Saved the game") {
		t.Fatalf("the diagnostic summary must not carry the raw log: %s", encoded)
	}

	// 5. The fixed plugin replaces the broken one.
	fixedPath := writePlugin(t, "BloodCraft.jar", []byte("PK\x03\x04bloodcraft-v2-fixed"))
	fixed, err := ops.Deploy(ctx, cli.DeployParams{Instance: "paper-1", File: fixedPath, Strategy: api.DeployStrategyReload})
	if err != nil {
		t.Fatalf("deploy fixed plugin: %v", err)
	}
	if fixed.SHA256 == deployed.SHA256 || fixed.Bytes == deployed.Bytes {
		t.Fatalf("the fixed plugin did not replace the broken one: %+v", fixed)
	}
	if got, err := os.ReadFile(fixed.Path); err != nil || string(got) != "PK\x03\x04bloodcraft-v2-fixed" {
		t.Fatalf("installed fixed plugin = %q (%v)", got, err)
	}

	// 6. The snapshot reset restores a clean world and stays fast.
	reset, err := ops.Reset(ctx, cli.ResetParams{Instance: "paper-1"})
	if err != nil {
		t.Fatalf("reset: %v", err)
	}
	if reset.Instance.State != api.InstanceStateRunning {
		t.Fatalf("instance state after reset = %s", reset.Instance.State)
	}
	if reset.RestoreDurationMs <= 0 || reset.RestoreDurationMs >= 500 {
		t.Fatalf("restore duration = %.3f ms, want a positive value below 500 ms", reset.RestoreDurationMs)
	}
	if reset.RestoredAt == "" {
		t.Fatal("reset reported no restore timestamp")
	}
	if _, err := os.Stat(fixed.Path); err != nil {
		t.Fatalf("the deployed plugin must survive a world reset: %v", err)
	}
	if _, err := os.Stat(logPath); err != nil {
		t.Fatalf("the console log must survive a world reset: %v", err)
	}

	// The reset instance answers console commands again.
	res, err := ops.Exec(ctx, cli.ExecParams{Instance: "paper-1", Command: "list", Transport: api.TransportStdin, Timeout: "10s"})
	if err != nil {
		t.Fatalf("exec after reset: %v", err)
	}
	if !strings.Contains(res.Output, "helper: command list") {
		t.Fatalf("exec after reset output = %q", res.Output)
	}

	// 7. The daemon is healthy and shuts down gracefully with its instances.
	health, err := d.Client.Health(ctx)
	if err != nil {
		t.Fatalf("health: %v", err)
	}
	if health.Status != api.StatusOK {
		t.Fatalf("health status = %s, want %s", health.Status, api.StatusOK)
	}

	for _, id := range []string{"paper-1", "pumpkin-1"} {
		stopped, err := ops.Stop(ctx, cli.StopParams{Instance: id})
		if err != nil {
			t.Fatalf("stop %s: %v", id, err)
		}
		if stopped.Instance.State != api.InstanceStateStopped {
			t.Fatalf("instance %s state = %s, want stopped", id, stopped.Instance.State)
		}
	}
	if err := d.shutdown(); err != nil {
		t.Fatalf("daemon shutdown: %v", err)
	}
}

// TestMCPStdioEndToEnd drives the real stdio MCP server against a real daemon
// over a pair of pipes, so the whole protocol path is exercised.
func TestMCPStdioEndToEnd(t *testing.T) {
	d := startTestDaemon(t)
	pluginPath := writePlugin(t, "BloodCraft.jar", []byte("PK\x03\x04bloodcraft-v1"))

	session := startMCPSession(t, d.Client)
	defer session.close(t)

	init := session.request(t, 1, "initialize", map[string]any{
		"protocolVersion": "2024-11-05",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "e2e", "version": "1"},
	})
	initResult, _ := init["result"].(map[string]any)
	if initResult["protocolVersion"] != mcp.ProtocolVersion {
		t.Fatalf("protocolVersion = %v", initResult["protocolVersion"])
	}
	serverInfo, _ := initResult["serverInfo"].(map[string]any)
	if serverInfo["name"] != mcp.ServerName {
		t.Fatalf("serverInfo = %v", serverInfo)
	}
	session.notify("notifications/initialized", map[string]any{})

	// Tool discovery reports exactly the Phase 1 tools plus the Phase 2 diff tool.
	list := session.request(t, 2, "tools/list", map[string]any{})
	listResult, _ := list["result"].(map[string]any)
	tools, _ := listResult["tools"].([]any)
	wantTools := []string{
		mcp.ToolStart, mcp.ToolList, mcp.ToolDeploy,
		mcp.ToolExec, mcp.ToolLogs, mcp.ToolReset,
		mcp.ToolDiff, mcp.ToolBench,
	}
	if len(tools) != len(wantTools) {
		t.Fatalf("tool count = %d, want %d", len(tools), len(wantTools))
	}
	for i, raw := range tools {
		tool, _ := raw.(map[string]any)
		if tool["name"] != wantTools[i] {
			t.Fatalf("tool %d = %v, want %s", i, tool["name"], wantTools[i])
		}
		schema, _ := tool["inputSchema"].(map[string]any)
		if schema["type"] != "object" {
			t.Fatalf("tool %s inputSchema = %v", wantTools[i], schema)
		}
	}

	// dev_serve_start
	started := session.callTool(t, 3, mcp.ToolStart, map[string]any{
		"id": "paper-1", "core": "paper", "memoryMb": 1024, "cpus": 2,
	})
	instance, _ := started["instance"].(map[string]any)
	if instance["id"] != "paper-1" || instance["state"] != api.InstanceStateRunning {
		t.Fatalf("dev_serve_start = %v", started)
	}
	if args, _ := instance["jvmArgs"].([]any); len(args) == 0 {
		t.Fatalf("dev_serve_start did not report the jvm quota args: %v", instance)
	}

	// dev_serve_list
	listed := session.callTool(t, 4, mcp.ToolList, map[string]any{})
	if total, _ := listed["total"].(float64); total != 1 {
		t.Fatalf("dev_serve_list = %v", listed)
	}

	// dev_serve_deploy
	deployed := session.callTool(t, 5, mcp.ToolDeploy, map[string]any{
		"instance": "paper-1", "file": pluginPath, "strategy": api.DeployStrategyReload,
	})
	if deployed["filename"] != "BloodCraft.jar" || deployed["reloaded"] != true {
		t.Fatalf("dev_serve_deploy = %v", deployed)
	}

	// dev_serve_exec
	executed := session.callTool(t, 6, mcp.ToolExec, map[string]any{
		"instance": "paper-1", "command": "tick freeze", "transport": api.TransportStdin, "timeout": "10s",
	})
	if output, _ := executed["output"].(string); !strings.Contains(output, "helper: command tick freeze") {
		t.Fatalf("dev_serve_exec = %v", executed)
	}

	// dev_serve_logs
	logPath, err := d.Manager.LogPath("paper-1")
	if err != nil {
		t.Fatalf("log path: %v", err)
	}
	appendLog(t, logPath, strings.Join([]string{
		"[12:00:01] [Server thread/ERROR]: java.lang.IllegalStateException: world state is broken",
		"\tat com.example.plugin.TickHandler.run(TickHandler.java:42)",
	}, "\n")+"\n")
	logs := session.callTool(t, 7, mcp.ToolLogs, map[string]any{"instance": "paper-1", "limit": 1})
	diagnostics, _ := logs["diagnostics"].([]any)
	if len(diagnostics) != 1 {
		t.Fatalf("dev_serve_logs = %v", logs)
	}
	diagnostic, _ := diagnostics[0].(map[string]any)
	if diagnostic["kind"] != "java-stacktrace" || diagnostic["file"] != "TickHandler.java" || diagnostic["line"] != float64(42) {
		t.Fatalf("dev_serve_logs diagnostic = %v", diagnostic)
	}

	// dev_serve_reset
	reset := session.callTool(t, 8, mcp.ToolReset, map[string]any{"instance": "paper-1"})
	restoreMs, _ := reset["restoreDurationMs"].(float64)
	if restoreMs <= 0 || restoreMs >= 500 {
		t.Fatalf("dev_serve_reset restoreDurationMs = %v, want a positive value below 500", restoreMs)
	}

	// A tool that cannot succeed reports isError instead of a protocol error.
	failed := session.callToolRaw(t, 9, mcp.ToolReset, map[string]any{"instance": "ghost-1"})
	if failed["isError"] != true {
		t.Fatalf("resetting an unknown instance = %v, want isError", failed)
	}

	session.close(t)
	if err := d.shutdown(); err != nil {
		t.Fatalf("daemon shutdown: %v", err)
	}
}

// mcpSession is a minimal MCP client bound to the pipes of a stdio server.
type mcpSession struct {
	t      *testing.T
	in     *io.PipeWriter
	out    *bufio.Reader
	done   chan error
	closed bool
}

// startMCPSession starts a stdio server on a pair of pipes.
func startMCPSession(t *testing.T, cl *client.Client) *mcpSession {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()

	srv, err := mcp.New(mcp.Options{
		Version: "e2e",
		Ops:     cli.NewOps(cl),
		In:      inR,
		Out:     outW,
		Err:     io.Discard,
	})
	if err != nil {
		t.Fatalf("mcp.New: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx) }()

	session := &mcpSession{t: t, in: inW, out: bufio.NewReader(outR), done: done}
	t.Cleanup(func() {
		cancel()
		session.close(t)
	})
	return session
}

// notify sends one notification, which never carries a response.
func (s *mcpSession) notify(method string, params any) {
	s.t.Helper()
	message := map[string]any{"jsonrpc": "2.0", "method": method}
	if params != nil {
		message["params"] = params
	}
	s.write(message)
}

// request sends one JSON-RPC request and returns the decoded response.
func (s *mcpSession) request(t *testing.T, id int, method string, params any) map[string]any {
	t.Helper()
	message := map[string]any{"jsonrpc": "2.0", "id": id, "method": method}
	if params != nil {
		message["params"] = params
	}
	s.write(message)
	return s.read(t)
}

// callTool runs one tool and returns its structured content.
func (s *mcpSession) callTool(t *testing.T, id int, name string, args map[string]any) map[string]any {
	t.Helper()
	result := s.callToolRaw(t, id, name, args)
	if result["isError"] == true {
		t.Fatalf("tool %s reported an error: %v", name, result)
	}
	structured, ok := result["structuredContent"].(map[string]any)
	if !ok {
		t.Fatalf("tool %s returned no structuredContent: %v", name, result)
	}
	return structured
}

// callToolRaw runs one tool and returns the whole CallToolResult.
func (s *mcpSession) callToolRaw(t *testing.T, id int, name string, args map[string]any) map[string]any {
	t.Helper()
	response := s.request(t, id, "tools/call", map[string]any{"name": name, "arguments": args})
	if response["error"] != nil {
		t.Fatalf("tool %s failed with a protocol error: %v", name, response["error"])
	}
	result, ok := response["result"].(map[string]any)
	if !ok {
		t.Fatalf("tool %s response has no result: %v", name, response)
	}
	content, _ := result["content"].([]any)
	if len(content) != 1 {
		t.Fatalf("tool %s content = %v", name, content)
	}
	block, _ := content[0].(map[string]any)
	text, _ := block["text"].(string)
	if block["type"] != "text" || text == "" {
		t.Fatalf("tool %s content block = %v", name, block)
	}
	if result["isError"] != true {
		var fromText map[string]any
		if err := json.Unmarshal([]byte(text), &fromText); err != nil {
			t.Fatalf("tool %s text is not JSON: %q", name, text)
		}
		structured, _ := result["structuredContent"].(map[string]any)
		left, _ := json.Marshal(fromText)
		right, _ := json.Marshal(structured)
		if string(left) != string(right) {
			t.Fatalf("tool %s text and structuredContent differ:\n%s\n%s", name, left, right)
		}
	}
	return result
}

// write sends one newline-delimited JSON message to the server.
func (s *mcpSession) write(message map[string]any) {
	s.t.Helper()
	data, err := json.Marshal(message)
	if err != nil {
		s.t.Fatalf("encode MCP message: %v", err)
	}
	if _, err := s.in.Write(append(data, '\n')); err != nil {
		s.t.Fatalf("write MCP message: %v", err)
	}
}

// read returns the next response line.
func (s *mcpSession) read(t *testing.T) map[string]any {
	t.Helper()
	lines := make(chan string, 1)
	errs := make(chan error, 1)
	go func() {
		line, err := s.out.ReadString('\n')
		if err != nil {
			errs <- err
			return
		}
		lines <- line
	}()
	select {
	case line := <-lines:
		var response map[string]any
		if err := json.Unmarshal([]byte(line), &response); err != nil {
			t.Fatalf("decode MCP response %q: %v", line, err)
		}
		return response
	case err := <-errs:
		t.Fatalf("read MCP response: %v", err)
	case <-time.After(20 * time.Second):
		t.Fatal("timed out waiting for an MCP response")
	}
	return nil
}

// close ends the session once.
func (s *mcpSession) close(t *testing.T) {
	if s.closed {
		return
	}
	s.closed = true
	_ = s.in.Close()
	select {
	case err := <-s.done:
		if err != nil && !strings.Contains(err.Error(), "closed pipe") {
			t.Logf("mcp server returned: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Log("mcp server did not stop within 10s")
	}
}

// appendLog appends text to an instance console log.
func appendLog(t *testing.T, path, text string) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatalf("open log %s: %v", path, err)
	}
	defer func() { _ = file.Close() }()
	if _, err := file.WriteString(text); err != nil {
		t.Fatalf("write log %s: %v", path, err)
	}
}

// contains reports whether a slice holds an exact value.
func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
