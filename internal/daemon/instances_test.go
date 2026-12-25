package daemon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smile-minecraft/mc-dev-serve/internal/api"
	"github.com/smile-minecraft/mc-dev-serve/internal/instance"
	"github.com/smile-minecraft/mc-dev-serve/internal/world"
)

// Environment of the stub server process used by the API tests.
const daemonHelperEnv = "MC_DEV_SERVE_DAEMON_TEST_HELPER"

// TestHelperServerProcess acts as a lightweight game server for the API tests.
func TestHelperServerProcess(t *testing.T) {
	if os.Getenv(daemonHelperEnv) != "1" {
		return
	}
	os.Exit(runDaemonHelperServer())
}

func runDaemonHelperServer() int {
	dir, err := os.Getwd()
	if err != nil {
		fmt.Println("helper: getwd:", err)
		return 1
	}
	port, err := helperPort(dir)
	if err != nil {
		fmt.Println("helper: port:", err)
		return 1
	}
	fmt.Printf("helper: dir=%s port=%d\n", dir, port)

	levelDir := filepath.Join(dir, world.WorldDirName)
	if err := os.MkdirAll(levelDir, 0o755); err != nil {
		fmt.Println("helper: mkdir:", err)
		return 1
	}
	if err := os.WriteFile(filepath.Join(levelDir, "level.dat"), []byte("level"), 0o644); err != nil {
		fmt.Println("helper: write level:", err)
		return 1
	}
	fmt.Println("helper: ready")

	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		fmt.Printf("helper: command %s\n", line)
		if line == "stop" {
			return 0
		}
	}
	time.Sleep(2 * time.Minute)
	return 0
}

func helperPort(dir string) (int, error) {
	if data, err := os.ReadFile(filepath.Join(dir, world.ServerPropertiesName)); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
			if ok && key == "server-port" {
				return strconv.Atoi(strings.TrimSpace(value))
			}
		}
		return 0, fmt.Errorf("no server-port in %s", world.ServerPropertiesName)
	}
	data, err := os.ReadFile(filepath.Join(dir, world.PumpkinConfigName))
	if err != nil {
		return 0, err
	}
	for _, line := range strings.Split(string(data), "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if ok && strings.TrimSpace(key) == "port" {
			return strconv.Atoi(strings.TrimSpace(value))
		}
	}
	return 0, fmt.Errorf("no port in %s", world.PumpkinConfigName)
}

// daemonStubLauncher starts the test binary as the instance process.
type daemonStubLauncher struct{}

func (daemonStubLauncher) Command(ctx context.Context, spec instance.LaunchSpec) (*exec.Cmd, error) {
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=TestHelperServerProcess", "--")
	cmd.Dir = spec.Directory
	cmd.Env = append(os.Environ(), daemonHelperEnv+"=1")
	cmd.Env = append(cmd.Env, spec.Quota.Env()...)
	return cmd, nil
}

type daemonStubArtifacts struct {
	path string
}

func (s daemonStubArtifacts) FetchCore(_ context.Context, spec instance.CoreSpec) (instance.CoreArtifact, error) {
	version := spec.Version
	if version == "" {
		version = "1.21.4"
	}
	return instance.CoreArtifact{
		Core:       spec.Core,
		Version:    version,
		Build:      "1",
		Filename:   spec.Core + "-core.bin",
		Path:       s.path,
		Executable: spec.Core == world.CorePumpkin,
	}, nil
}

type daemonStubRuntimes struct{}

func (daemonStubRuntimes) EnsureJava(_ context.Context, _ string, _ int) (instance.JavaRuntime, error) {
	return instance.JavaRuntime{JavaPath: filepath.Join(os.TempDir(), "stub-java"), Major: 21}, nil
}

// newTestServerWithInstances builds a server whose instances run the stub
// process instead of a downloaded core.
func newTestServerWithInstances(t *testing.T) (*Server, *instance.Manager) {
	t.Helper()
	root := t.TempDir()
	artifact := filepath.Join(t.TempDir(), "core-artifact.bin")
	if err := os.WriteFile(artifact, []byte("core-bytes"), 0o644); err != nil {
		t.Fatalf("write artifact: %v", err)
	}
	mgr, err := instance.New(instance.Options{
		WorkDir:     filepath.Join(root, "work"),
		CacheDir:    filepath.Join(root, "cache"),
		Artifacts:   daemonStubArtifacts{path: artifact},
		Runtimes:    daemonStubRuntimes{},
		Launcher:    daemonStubLauncher{},
		StopTimeout: 3 * time.Second,
	})
	if err != nil {
		t.Fatalf("new instance manager: %v", err)
	}
	srv := New(Config{
		CacheDir:  filepath.Join(root, "cache"),
		WorkDir:   filepath.Join(root, "work"),
		Instances: mgr,
	})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = mgr.ShutdownAll(ctx)
	})
	return srv, mgr
}

func doRequest(t *testing.T, handler http.HandlerFunc, method, path, contentType string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	rec := httptest.NewRecorder()
	handler(rec, req)
	return rec
}

func decodeBody(t *testing.T, rec *httptest.ResponseRecorder, out any) {
	t.Helper()
	if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
		t.Fatalf("decode response %q: %v", rec.Body.String(), err)
	}
}

func startViaAPI(t *testing.T, srv *Server, body string) api.InstanceView {
	t.Helper()
	rec := doRequest(t, srv.handleInstances, http.MethodPost, api.InstancesPath, "application/json", []byte(body))
	if rec.Code != http.StatusCreated {
		t.Fatalf("start status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var view api.InstanceView
	decodeBody(t, rec, &view)
	return view
}

func waitForDaemon(t *testing.T, timeout time.Duration, what string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestInstancesAPILifecycle(t *testing.T) {
	srv, _ := newTestServerWithInstances(t)

	paper := startViaAPI(t, srv, `{"id":"paper-1","core":"paper","version":"1.21.4","memoryMb":768,"cpus":2}`)
	if paper.State != api.InstanceStateRunning {
		t.Fatalf("state = %q", paper.State)
	}
	if paper.Quota.MemoryMB != 768 || paper.Quota.CPUs != 2 {
		t.Fatalf("quota = %+v", paper.Quota)
	}
	if paper.Seed != world.DefaultSeed {
		t.Fatalf("seed = %q", paper.Seed)
	}

	// A second core runs beside the first one.
	pumpkin := startViaAPI(t, srv, `{"id":"pumpkin-1","core":"pumpkin"}`)
	if pumpkin.Port == paper.Port || pumpkin.Directory == paper.Directory {
		t.Fatalf("instances are not isolated: %+v / %+v", paper, pumpkin)
	}

	// GET /api/v1/instances lists both.
	rec := doRequest(t, srv.handleInstances, http.MethodGet, api.InstancesPath, "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list status = %d", rec.Code)
	}
	var list api.ListInstancesResponse
	decodeBody(t, rec, &list)
	if list.Total != 2 || len(list.Instances) != 2 {
		t.Fatalf("list = %+v", list)
	}

	// GET /api/v1/instances/{id} returns one instance.
	rec = doRequest(t, srv.handleInstance, http.MethodGet, api.InstancePath("paper-1"), "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("get status = %d", rec.Code)
	}
	var fetched api.InstanceView
	decodeBody(t, rec, &fetched)
	if fetched.ID != "paper-1" || fetched.Port != paper.Port {
		t.Fatalf("fetched = %+v", fetched)
	}

	// POST deploy as multipart upload.
	pluginBytes := []byte("plugin-bytes")
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("kind", api.DeployKindPlugin); err != nil {
		t.Fatalf("write field: %v", err)
	}
	if err := writer.WriteField("strategy", api.DeployStrategyReload); err != nil {
		t.Fatalf("write field: %v", err)
	}
	part, err := writer.CreateFormFile("file", "multipart-plugin.jar")
	if err != nil {
		t.Fatalf("create form file: %v", err)
	}
	if _, err := part.Write(pluginBytes); err != nil {
		t.Fatalf("write part: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close writer: %v", err)
	}
	rec = doRequest(t, srv.handleInstance, http.MethodPost, api.InstanceActionPath("paper-1", api.InstanceDeployAction), writer.FormDataContentType(), body.Bytes())
	if rec.Code != http.StatusOK {
		t.Fatalf("deploy status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var deployed api.DeployResponse
	decodeBody(t, rec, &deployed)
	if deployed.Deployed.Filename != "multipart-plugin.jar" || !deployed.Deployed.Reloaded {
		t.Fatalf("deploy = %+v", deployed.Deployed)
	}
	if got := string(readInstanceFile(t, filepath.Join(paper.Directory, instance.PluginsDirName, "multipart-plugin.jar"))); got != string(pluginBytes) {
		t.Fatalf("plugin content = %q", got)
	}

	// POST deploy as JSON base64 with a fast restart.
	coreBytes := []byte("core-v2")
	payload, err := json.Marshal(api.DeployRequest{
		Kind:     api.DeployKindCore,
		Strategy: api.DeployStrategyRestart,
		Filename: "paper.jar",
		Content:  base64.StdEncoding.EncodeToString(coreBytes),
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	rec = doRequest(t, srv.handleInstance, http.MethodPost, api.InstanceActionPath("paper-1", api.InstanceDeployAction), "application/json", payload)
	if rec.Code != http.StatusOK {
		t.Fatalf("core deploy status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var coreDeployed api.DeployResponse
	decodeBody(t, rec, &coreDeployed)
	if !coreDeployed.Deployed.Restarted || coreDeployed.Instance.State != api.InstanceStateRunning {
		t.Fatalf("core deploy = %+v", coreDeployed)
	}

	// POST reset restores the clean world quickly.
	logPath := filepath.Join(paper.Directory, instance.LogDirName, instance.ConsoleLogName)
	waitForDaemon(t, 10*time.Second, "instance boot", func() bool {
		data, readErr := os.ReadFile(logPath)
		return readErr == nil && strings.Contains(string(data), "helper: ready")
	})
	junk := filepath.Join(paper.Directory, "world", "junk.dat")
	if err := os.WriteFile(junk, []byte("junk"), 0o644); err != nil {
		t.Fatalf("write junk: %v", err)
	}
	rec = doRequest(t, srv.handleInstance, http.MethodPost, api.InstanceActionPath("paper-1", api.InstanceResetAction), "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("reset status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var reset api.ResetResponse
	decodeBody(t, rec, &reset)
	if reset.RestoreDurationMs <= 0 || reset.RestoreDurationMs >= 500 {
		t.Fatalf("restoreDurationMs = %v, want (0, 500)", reset.RestoreDurationMs)
	}
	if reset.Instance.State != api.InstanceStateRunning {
		t.Fatalf("state after reset = %q", reset.Instance.State)
	}
	if _, err := os.Stat(junk); !os.IsNotExist(err) {
		t.Fatalf("junk survived the reset (err=%v)", err)
	}

	// POST stop terminates the instance.
	rec = doRequest(t, srv.handleInstance, http.MethodPost, api.InstanceActionPath("paper-1", api.InstanceStopAction), "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("stop status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var stopped api.InstanceView
	decodeBody(t, rec, &stopped)
	if stopped.State != api.InstanceStateStopped {
		t.Fatalf("state after stop = %q", stopped.State)
	}

	// DELETE removes the instance and its directory.
	rec = doRequest(t, srv.handleInstance, http.MethodDelete, api.InstancePath("paper-1"), "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(paper.Directory); !os.IsNotExist(err) {
		t.Fatalf("instance directory survived delete (err=%v)", err)
	}
	rec = doRequest(t, srv.handleInstance, http.MethodGet, api.InstancePath("paper-1"), "", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("get after delete status = %d", rec.Code)
	}
}

func TestInstancesAPIRejectsBadRequests(t *testing.T) {
	srv, _ := newTestServerWithInstances(t)

	cases := []struct {
		name   string
		method string
		path   string
		body   []byte
		want   int
	}{
		{"invalid json", http.MethodPost, api.InstancesPath, []byte("{"), http.StatusBadRequest},
		{"empty body", http.MethodPost, api.InstancesPath, nil, http.StatusBadRequest},
		{"missing core", http.MethodPost, api.InstancesPath, []byte(`{"id":"x"}`), http.StatusBadRequest},
		{"traversal id", http.MethodPost, api.InstancesPath, []byte(`{"id":"../x","core":"paper"}`), http.StatusBadRequest},
		{"bad quota", http.MethodPost, api.InstancesPath, []byte(`{"core":"paper","memoryMb":-5}`), http.StatusBadRequest},
		{"method not allowed", http.MethodPut, api.InstancesPath, nil, http.StatusMethodNotAllowed},
		{"unknown instance", http.MethodGet, api.InstancePath("nope"), nil, http.StatusNotFound},
		{"unknown action", http.MethodPost, api.InstanceActionPath("paper-1", "explode"), nil, http.StatusNotFound},
		{"stop requires post", http.MethodGet, api.InstanceActionPath("paper-1", api.InstanceStopAction), nil, http.StatusMethodNotAllowed},
		{"reset requires post", http.MethodGet, api.InstanceActionPath("paper-1", api.InstanceResetAction), nil, http.StatusMethodNotAllowed},
		{"deploy requires post", http.MethodGet, api.InstanceActionPath("paper-1", api.InstanceDeployAction), nil, http.StatusMethodNotAllowed},
		{"empty id", http.MethodGet, api.InstancePathPrefix, nil, http.StatusNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			handler := srv.handleInstances
			if tc.path != api.InstancesPath {
				handler = srv.handleInstance
			}
			rec := doRequest(t, handler, tc.method, tc.path, "application/json", tc.body)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d, body = %s", rec.Code, tc.want, rec.Body.String())
			}
		})
	}

	// Deploy validation against a running instance.
	startViaAPI(t, srv, `{"id":"paper-1","core":"paper"}`)
	rec := doRequest(t, srv.handleInstance, http.MethodPost, api.InstanceActionPath("paper-1", api.InstanceDeployAction), "application/json", []byte(`{"filename":"a.jar"}`))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("deploy without content status = %d", rec.Code)
	}
	rec = doRequest(t, srv.handleInstance, http.MethodPost, api.InstanceActionPath("paper-1", api.InstanceDeployAction), "application/json", []byte(`{"kind":"plugin","filename":"../x.jar","content":"eA=="}`))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("deploy with traversal filename status = %d", rec.Code)
	}
	// A second start of the same instance conflicts.
	rec = doRequest(t, srv.handleInstances, http.MethodPost, api.InstancesPath, "application/json", []byte(`{"id":"paper-1","core":"paper"}`))
	if rec.Code != http.StatusConflict {
		t.Fatalf("duplicate start status = %d", rec.Code)
	}
}

func TestShutdownStopsRunningInstances(t *testing.T) {
	srv, mgr := newTestServerWithInstances(t)
	startViaAPI(t, srv, `{"id":"paper-1","core":"paper"}`)
	startViaAPI(t, srv, `{"id":"pumpkin-1","core":"pumpkin"}`)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	for _, view := range mgr.List() {
		if view.State != api.InstanceStateStopped {
			t.Fatalf("%s state after shutdown = %q", view.ID, view.State)
		}
	}
}

func TestInstancesUnavailableWithoutManager(t *testing.T) {
	srv, _ := newTestServerWithInstances(t)
	srv.instances = nil
	srv.instanceErr = fmt.Errorf("no instance manager")

	rec := doRequest(t, srv.handleInstances, http.MethodGet, api.InstancesPath, "", nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d", rec.Code)
	}
	var payload api.ErrorResponse
	decodeBody(t, rec, &payload)
	if payload.Code != "instances_unavailable" {
		t.Fatalf("code = %q", payload.Code)
	}
}

func TestDefaultConfigBuildsInstanceManager(t *testing.T) {
	root := t.TempDir()
	srv := New(Config{
		CacheDir: filepath.Join(root, "cache"),
		WorkDir:  filepath.Join(root, "work"),
	})
	if srv.instanceErr != nil {
		t.Fatalf("instance manager error: %v", srv.instanceErr)
	}
	if srv.instances == nil {
		t.Fatal("expected a default instance manager")
	}
	rec := doRequest(t, srv.handleInstances, http.MethodGet, api.InstancesPath, "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var list api.ListInstancesResponse
	decodeBody(t, rec, &list)
	if list.Total != 0 {
		t.Fatalf("expected no instances, got %+v", list)
	}
}

func readInstanceFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return data
}
