package cli

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/smile-minecraft/mc-dev-serve/internal/api"
	"github.com/smile-minecraft/mc-dev-serve/internal/client"
)

// recorded is one request the fake daemon saw.
type recorded struct {
	Method string
	Path   string
	Query  string
	Body   string
}

// fakeDaemon answers the daemon routes the CLI exercises.
type fakeDaemon struct {
	mu       sync.Mutex
	requests []recorded
	logs     api.LogsResponse
	server   *httptest.Server
}

func newFakeDaemon(t *testing.T) *fakeDaemon {
	t.Helper()
	d := &fakeDaemon{
		logs: api.LogsResponse{
			Instance:         "paper-1",
			RawLogPath:       "/work/paper-1/logs/console.log",
			TotalLines:       120,
			FilteredLines:    40,
			TotalDiagnostics: 2,
			NoiseLines:       80,
			Counts:           map[string]int{"java-stacktrace": 2},
			Truncated:        true,
			Diagnostics: []api.Diagnostic{{
				Kind:      "java-stacktrace",
				Severity:  "error",
				Summary:   "java.lang.IllegalStateException: world state is broken",
				File:      "TickHandler.java",
				Line:      42,
				Count:     2,
				FirstLine: 3,
			}},
		},
	}
	d.server = httptest.NewServer(http.HandlerFunc(d.handle))
	t.Cleanup(d.server.Close)
	return d
}

func (d *fakeDaemon) handle(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	d.mu.Lock()
	d.requests = append(d.requests, recorded{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Body: string(body)})
	logs := d.logs
	d.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	view := api.InstanceView{
		ID: "paper-1", Core: "paper", Version: "1.21.4", State: api.InstanceStateRunning,
		Port: 25565, RconPort: 25575, Directory: "/work/paper-1", Seed: "1234", PID: 4242,
		Quota: api.ResourceQuota{MemoryMB: 1024, CPUs: 2, JVMArgs: []string{"-Xms512M", "-Xmx1024M"}},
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
				Path: "/work/paper-1/plugins/BloodCraft.jar", Bytes: 5, SHA256: "abc123",
				Command: "reload confirm", Reloaded: true,
			},
		})
	case strings.HasSuffix(r.URL.Path, "/"+api.InstanceExecAction):
		_ = json.NewEncoder(w).Encode(api.ExecResponse{
			Instance: "paper-1", Transport: api.TransportStdin, Command: "tick freeze",
			Output: "Frozen the tick loop", DurationMs: 12.5,
		})
	case strings.HasSuffix(r.URL.Path, "/"+api.InstanceLogsAction):
		_ = json.NewEncoder(w).Encode(logs)
	case strings.HasSuffix(r.URL.Path, "/"+api.InstanceResetAction):
		_ = json.NewEncoder(w).Encode(api.ResetResponse{Instance: view, RestoreDurationMs: 87.5, RestoredAt: "2026-01-01T00:00:00Z"})
	case strings.HasSuffix(r.URL.Path, "/"+api.InstanceStopAction):
		view.State = api.InstanceStateStopped
		_ = json.NewEncoder(w).Encode(view)
	default:
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(api.ErrorResponse{Code: "not_found", Message: "unknown route " + r.URL.Path})
	}
}

func (d *fakeDaemon) last(t *testing.T) recorded {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.requests) == 0 {
		t.Fatal("fake daemon received no request")
	}
	return d.requests[len(d.requests)-1]
}

// runCLI runs one invocation against the fake daemon and returns the buffers.
func runCLI(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut strings.Builder
	code := Run(context.Background(), args, Options{Version: "test", Stdout: &out, Stderr: &errOut})
	return code, out.String(), errOut.String()
}

func TestRunHelpAndVersion(t *testing.T) {
	code, out, errOut := runCLI(t, "help")
	if code != 0 || errOut != "" {
		t.Fatalf("help exit code = %d, stderr = %q", code, errOut)
	}
	for _, want := range []string{"start", "list", "deploy", "exec", "logs", "reset", "stop", "mcp"} {
		if !strings.Contains(out, want) {
			t.Fatalf("help text is missing %q", want)
		}
	}

	code, out, _ = runCLI(t, "version")
	if code != 0 || !strings.Contains(out, "test") {
		t.Fatalf("version output = %q (code %d)", out, code)
	}
}

func TestRunUnknownCommand(t *testing.T) {
	code, out, errOut := runCLI(t, "nope")
	if code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
	if out != "" {
		t.Fatalf("stdout = %q, want nothing", out)
	}
	if !strings.Contains(errOut, "unknown command") {
		t.Fatalf("stderr = %q", errOut)
	}
}

func TestRunStartJSONAndHumanOutput(t *testing.T) {
	d := newFakeDaemon(t)
	code, out, errOut := runCLI(t, "start", "--core", "paper", "--memory", "1024", "--cpus", "2", "--daemon-url", d.server.URL, "--json")
	if code != 0 || errOut != "" {
		t.Fatalf("start exit code = %d, stderr = %q", code, errOut)
	}
	var result StartResult
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("decode start JSON %q: %v", out, err)
	}
	if result.Instance.ID != "paper-1" || result.Instance.MemoryMB != 1024 || result.Instance.CPUs != 2 {
		t.Fatalf("unexpected start result: %+v", result)
	}
	if len(result.Instance.JVMArgs) != 2 || result.Instance.JVMArgs[1] != "-Xmx1024M" {
		t.Fatalf("jvm args = %v, want the -Xmx quota flag", result.Instance.JVMArgs)
	}
	if got := d.last(t); got.Method != http.MethodPost || got.Path != api.InstancesPath {
		t.Fatalf("start request = %+v", got)
	}

	code, out, errOut = runCLI(t, "start", "--core", "paper", "--daemon-url", d.server.URL)
	if code != 0 || errOut != "" {
		t.Fatalf("start human exit code = %d, stderr = %q", code, errOut)
	}
	for _, want := range []string{"instance paper-1 is running", "core:", "-Xmx1024M"} {
		if !strings.Contains(out, want) {
			t.Fatalf("human start output is missing %q: %q", want, out)
		}
	}
}

func TestRunStartDeploysPlugins(t *testing.T) {
	d := newFakeDaemon(t)
	dir := t.TempDir()
	first := filepath.Join(dir, "BloodCraft.jar")
	second := filepath.Join(dir, "Util.jar")
	for _, path := range []string{first, second} {
		if err := os.WriteFile(path, []byte("bytes"), 0o644); err != nil {
			t.Fatalf("write plugin: %v", err)
		}
	}

	code, out, errOut := runCLI(t, "start", "--core", "paper", "--plugin", first, "--plugin", second, "--daemon-url", d.server.URL, "--json")
	if code != 0 || errOut != "" {
		t.Fatalf("start exit code = %d, stderr = %q", code, errOut)
	}
	var result StartResult
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("decode start JSON %q: %v", out, err)
	}
	if len(result.Deployed) != 2 {
		t.Fatalf("deployed = %+v, want 2 deployments", result.Deployed)
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.requests) != 3 {
		t.Fatalf("requests = %+v, want one start and two deploys", d.requests)
	}
	var deployReq api.DeployRequest
	if err := json.Unmarshal([]byte(d.requests[1].Body), &deployReq); err != nil {
		t.Fatalf("decode deploy request: %v", err)
	}
	if deployReq.Filename != "BloodCraft.jar" || deployReq.Kind != api.DeployKindPlugin || deployReq.Strategy != api.DeployStrategyReload {
		t.Fatalf("deploy request = %+v", deployReq)
	}
	payload, err := base64.StdEncoding.DecodeString(deployReq.Content)
	if err != nil {
		t.Fatalf("decode upload: %v", err)
	}
	if string(payload) != "bytes" {
		t.Fatalf("uploaded payload = %q", payload)
	}
}

func TestRunDeployPositionalInstance(t *testing.T) {
	d := newFakeDaemon(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "BloodCraft.jar")
	if err := os.WriteFile(path, []byte("bytes"), 0o644); err != nil {
		t.Fatalf("write plugin: %v", err)
	}

	// The instance id may come before the flags.
	code, out, errOut := runCLI(t, "deploy", "paper-1", "--file", path, "--strategy", "reload", "--daemon-url", d.server.URL, "--json")
	if code != 0 || errOut != "" {
		t.Fatalf("deploy exit code = %d, stderr = %q", code, errOut)
	}
	var result DeploySummary
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("decode deploy JSON %q: %v", out, err)
	}
	if result.Instance != "paper-1" || result.Filename != "BloodCraft.jar" || !result.Reloaded {
		t.Fatalf("unexpected deploy result: %+v", result)
	}
	if got := d.last(t); got.Path != api.InstanceActionPath("paper-1", api.InstanceDeployAction) {
		t.Fatalf("deploy request = %+v", got)
	}

	// --artifact is an alias of --file and --instance may be a flag.
	code, _, errOut = runCLI(t, "deploy", "--instance", "paper-1", "--artifact", path, "--daemon-url", d.server.URL)
	if code != 0 || errOut != "" {
		t.Fatalf("deploy alias exit code = %d, stderr = %q", code, errOut)
	}
}

func TestRunExecJoinsPositionalCommand(t *testing.T) {
	d := newFakeDaemon(t)
	code, out, errOut := runCLI(t, "exec", "paper-1", "--daemon-url", d.server.URL, "--json", "tick", "freeze")
	if code != 0 || errOut != "" {
		t.Fatalf("exec exit code = %d, stderr = %q", code, errOut)
	}
	var result ExecResult
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("decode exec JSON %q: %v", out, err)
	}
	if result.Command != "tick freeze" || result.Output == "" {
		t.Fatalf("unexpected exec result: %+v", result)
	}
	var req api.ExecRequest
	if err := json.Unmarshal([]byte(d.last(t).Body), &req); err != nil {
		t.Fatalf("decode exec request: %v", err)
	}
	if req.Command != "tick freeze" || req.Transport != api.TransportAuto {
		t.Fatalf("exec request = %+v", req)
	}
}

func TestRunLogsJSONAndHumanOutput(t *testing.T) {
	d := newFakeDaemon(t)
	code, out, errOut := runCLI(t, "logs", "paper-1", "--limit", "1", "--daemon-url", d.server.URL, "--json")
	if code != 0 || errOut != "" {
		t.Fatalf("logs exit code = %d, stderr = %q", code, errOut)
	}
	var result LogsResult
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("decode logs JSON %q: %v", out, err)
	}
	if result.Instance != "paper-1" || len(result.Diagnostics) != 1 {
		t.Fatalf("unexpected logs result: %+v", result)
	}
	if strings.Contains(out, "at com.example") {
		t.Fatalf("logs JSON must not carry raw log lines: %q", out)
	}
	if !strings.Contains(d.last(t).Query, "limit=1") {
		t.Fatalf("logs query = %q", d.last(t).Query)
	}

	code, out, errOut = runCLI(t, "logs", "paper-1", "--daemon-url", d.server.URL)
	if code != 0 || errOut != "" {
		t.Fatalf("logs human exit code = %d, stderr = %q", code, errOut)
	}
	for _, want := range []string{"TickHandler.java:42", "raw log: /work/paper-1/logs/console.log", "java-stacktrace"} {
		if !strings.Contains(out, want) {
			t.Fatalf("human logs output is missing %q: %q", want, out)
		}
	}
}

func TestRunResetAndStop(t *testing.T) {
	d := newFakeDaemon(t)
	code, out, errOut := runCLI(t, "reset", "paper-1", "--daemon-url", d.server.URL, "--json")
	if code != 0 || errOut != "" {
		t.Fatalf("reset exit code = %d, stderr = %q", code, errOut)
	}
	var reset ResetResult
	if err := json.Unmarshal([]byte(out), &reset); err != nil {
		t.Fatalf("decode reset JSON %q: %v", out, err)
	}
	if reset.RestoreDurationMs != 87.5 || reset.Instance.ID != "paper-1" {
		t.Fatalf("unexpected reset result: %+v", reset)
	}

	code, out, errOut = runCLI(t, "stop", "paper-1", "--daemon-url", d.server.URL, "--json")
	if code != 0 || errOut != "" {
		t.Fatalf("stop exit code = %d, stderr = %q", code, errOut)
	}
	var stop StopResult
	if err := json.Unmarshal([]byte(out), &stop); err != nil {
		t.Fatalf("decode stop JSON %q: %v", out, err)
	}
	if stop.Instance.State != api.InstanceStateStopped {
		t.Fatalf("unexpected stop result: %+v", stop)
	}
}

func TestRunListJSONAndEmptyTable(t *testing.T) {
	d := newFakeDaemon(t)
	code, out, errOut := runCLI(t, "list", "--daemon-url", d.server.URL, "--json")
	if code != 0 || errOut != "" {
		t.Fatalf("list exit code = %d, stderr = %q", code, errOut)
	}
	var result ListResult
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("decode list JSON %q: %v", out, err)
	}
	if result.Total != 1 || result.Instances[0].ID != "paper-1" {
		t.Fatalf("unexpected list result: %+v", result)
	}

	code, out, errOut = runCLI(t, "list", "--daemon-url", d.server.URL)
	if code != 0 || errOut != "" {
		t.Fatalf("list human exit code = %d, stderr = %q", code, errOut)
	}
	if !strings.Contains(out, "paper-1") || !strings.Contains(out, "1024 MB") {
		t.Fatalf("human list output = %q", out)
	}
}

func TestRunJSONErrorKeepsStdoutClean(t *testing.T) {
	d := newFakeDaemon(t)
	code, out, errOut := runCLI(t, "deploy", "paper-1", "--file", filepath.Join(t.TempDir(), "missing.jar"), "--daemon-url", d.server.URL, "--json")
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if out != "" {
		t.Fatalf("stdout must stay clean, got %q", out)
	}
	if !strings.Contains(errOut, "read artifact") {
		t.Fatalf("stderr = %q", errOut)
	}
}

func TestRunRejectsInvalidDaemonURL(t *testing.T) {
	code, out, errOut := runCLI(t, "list", "--daemon-url", "ftp://daemon", "--json")
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if out != "" {
		t.Fatalf("stdout must stay clean, got %q", out)
	}
	if !strings.Contains(errOut, "scheme") {
		t.Fatalf("stderr = %q", errOut)
	}
}

func TestOpsValidation(t *testing.T) {
	cl, err := client.New("http://127.0.0.1:1")
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	ops := NewOps(cl)
	ctx := context.Background()

	if _, err := ops.Start(ctx, StartParams{}); err == nil || !strings.Contains(err.Error(), "core is required") {
		t.Fatalf("Start without core: %v", err)
	}
	if _, err := ops.Start(ctx, StartParams{Core: "paper", MemoryMB: -1}); err == nil {
		t.Fatal("Start with a negative memory quota must fail")
	}
	if _, err := ops.Deploy(ctx, DeployParams{File: "x.jar"}); err == nil || !strings.Contains(err.Error(), "instance is required") {
		t.Fatalf("Deploy without instance: %v", err)
	}
	if _, err := ops.Deploy(ctx, DeployParams{Instance: "paper-1"}); err == nil || !strings.Contains(err.Error(), "artifact file is required") {
		t.Fatalf("Deploy without file: %v", err)
	}
	if _, err := ops.Deploy(ctx, DeployParams{Instance: "paper-1", File: "x.jar", Kind: "mod"}); err == nil || !strings.Contains(err.Error(), "unsupported kind") {
		t.Fatalf("Deploy with a bad kind: %v", err)
	}
	if _, err := ops.Deploy(ctx, DeployParams{Instance: "paper-1", File: "x.jar", Strategy: "hot"}); err == nil || !strings.Contains(err.Error(), "unsupported strategy") {
		t.Fatalf("Deploy with a bad strategy: %v", err)
	}
	if _, err := ops.Exec(ctx, ExecParams{Instance: "paper-1"}); err == nil || !strings.Contains(err.Error(), "command is required") {
		t.Fatalf("Exec without command: %v", err)
	}
	if _, err := ops.Exec(ctx, ExecParams{Instance: "paper-1", Command: "list", Transport: "carrier-pigeon"}); err == nil || !strings.Contains(err.Error(), "unsupported transport") {
		t.Fatalf("Exec with a bad transport: %v", err)
	}
	if _, err := ops.Logs(ctx, LogsParams{Instance: "paper-1", Limit: -1}); err == nil {
		t.Fatal("Logs with a negative limit must fail")
	}
	if _, err := ops.Reset(ctx, ResetParams{}); err == nil || !strings.Contains(err.Error(), "instance is required") {
		t.Fatalf("Reset without instance: %v", err)
	}
	if _, err := ops.Stop(ctx, StopParams{}); err == nil || !strings.Contains(err.Error(), "instance is required") {
		t.Fatalf("Stop without instance: %v", err)
	}
}

func TestSplitArgs(t *testing.T) {
	flags, positional := splitArgs([]string{"paper-1", "--file", "a.jar", "--json", "extra"})
	if len(flags) != 3 || flags[0] != "--file" || flags[1] != "a.jar" || flags[2] != "--json" {
		t.Fatalf("flags = %v", flags)
	}
	if len(positional) != 2 || positional[0] != "paper-1" || positional[1] != "extra" {
		t.Fatalf("positional = %v", positional)
	}

	flags, positional = splitArgs([]string{"exec", "paper-1", "--", "--not-a-flag", "value"})
	if len(flags) != 0 {
		t.Fatalf("flags = %v", flags)
	}
	if len(positional) != 4 || positional[2] != "--not-a-flag" {
		t.Fatalf("positional = %v", positional)
	}

	flags, _ = splitArgs([]string{"--limit=3", "--tail=2"})
	if len(flags) != 2 || flags[0] != "--limit=3" {
		t.Fatalf("flags = %v", flags)
	}
}
