package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smile-minecraft/mc-dev-serve/internal/api"
)

func TestRunVersion(t *testing.T) {
	var out bytes.Buffer
	code := run([]string{"version"}, &out)
	if code != 0 {
		t.Fatalf("expected exit code 0, got %d", code)
	}
	if !strings.Contains(out.String(), "mc-dev-serve") {
		t.Fatalf("expected version output to contain binary name, got %q", out.String())
	}
}

func TestRunDefaultHelp(t *testing.T) {
	for _, args := range [][]string{nil, {"help"}, {"--help"}} {
		var out bytes.Buffer
		code := run(args, &out)
		if code != 0 {
			t.Fatalf("args %v: expected exit code 0, got %d", args, code)
		}
		for _, want := range []string{"Commands:", "start", "deploy", "exec", "logs", "reset", "mcp"} {
			if !strings.Contains(out.String(), want) {
				t.Fatalf("args %v: help text is missing %q: %q", args, want, out.String())
			}
		}
	}
}

func TestRunMCPStdio(t *testing.T) {
	daemonURL := newStubDaemonURL(t)
	stdin := strings.NewReader(strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","clientInfo":{"name":"test","version":"1"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"dev_serve_list","arguments":{}}}`,
	}, "\n") + "\n")

	var out, errOut bytes.Buffer
	if code := runWithStreams(context.Background(), []string{"mcp", "--daemon-url", daemonURL}, stdin, &out, &errOut); code != 0 {
		t.Fatalf("expected exit code 0, got %d (stderr: %s)", code, errOut.String())
	}

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 responses (notifications are silent), got %d: %q", len(lines), out.String())
	}
	var init struct {
		Result struct {
			ProtocolVersion string `json:"protocolVersion"`
			ServerInfo      struct {
				Name string `json:"name"`
			} `json:"serverInfo"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[0]), &init); err != nil {
		t.Fatalf("decode initialize %q: %v", lines[0], err)
	}
	if init.Result.ProtocolVersion != "2024-11-05" || init.Result.ServerInfo.Name != "mc-dev-serve" {
		t.Fatalf("unexpected initialize result: %+v", init.Result)
	}

	var tools struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[1]), &tools); err != nil {
		t.Fatalf("decode tools/list %q: %v", lines[1], err)
	}
	if len(tools.Result.Tools) < 7 {
		t.Fatalf("expected at least 7 tools, got %d: %q", len(tools.Result.Tools), lines[1])
	}
	seen := make(map[string]bool, len(tools.Result.Tools))
	for _, tool := range tools.Result.Tools {
		seen[tool.Name] = true
	}
	for _, want := range []string{"dev_serve_start", "dev_serve_list", "dev_serve_deploy", "dev_serve_exec", "dev_serve_logs", "dev_serve_reset", "dev_serve_diff"} {
		if !seen[want] {
			t.Fatalf("expected tool %q in tools/list, got %q", want, lines[1])
		}
	}

	if !strings.Contains(lines[2], "structuredContent") {
		t.Fatalf("unexpected tools/call response: %q", lines[2])
	}
}

func TestRunMCPRejectsBadURL(t *testing.T) {
	var out, errOut bytes.Buffer
	code := runWithStreams(context.Background(), []string{"mcp", "--daemon-url", "ftp://daemon"}, strings.NewReader(""), &out, &errOut)
	if code == 0 {
		t.Fatal("expected a non-zero exit code for an invalid daemon URL")
	}
	if out.Len() != 0 {
		t.Fatalf("stdout must stay clean, got %q", out.String())
	}
	if !strings.Contains(errOut.String(), "scheme") {
		t.Fatalf("unexpected stderr: %q", errOut.String())
	}
}

// stubDaemonHandler answers the routes the CLI tests exercise.
func stubDaemonHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == api.InstancesPath && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(api.ListInstancesResponse{
				Instances: []api.InstanceView{{ID: "paper-1", Core: "paper", State: api.InstanceStateRunning, Port: 25565, Directory: "/work/paper-1"}},
				Total:     1,
			})
		case r.URL.Path == api.InstancesPath && r.Method == http.MethodPost:
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(api.InstanceView{
				ID: "paper-1", Core: "paper", State: api.InstanceStateRunning, Port: 25565,
				Directory: "/work/paper-1", Quota: api.ResourceQuota{MemoryMB: 1024, CPUs: 2, JVMArgs: []string{"-Xmx1024M"}},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(api.ErrorResponse{Code: "not_found", Message: "unknown route " + r.URL.Path})
		}
	}
}

// newStubDaemonURL starts a stub daemon for the CLI tests.
func newStubDaemonURL(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(stubDaemonHandler())
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestRunStartAndListJSON(t *testing.T) {
	daemonURL := newStubDaemonURL(t)

	var out, errOut bytes.Buffer
	code := runWithContext(context.Background(), []string{"start", "--core", "paper", "--memory", "1024", "--cpus", "2", "--daemon-url", daemonURL, "--json"}, &out, &errOut)
	if code != 0 {
		t.Fatalf("start exit code = %d, stderr: %s", code, errOut.String())
	}
	if errOut.Len() != 0 {
		t.Fatalf("start wrote to stderr: %q", errOut.String())
	}
	var started struct {
		Instance struct {
			ID       string `json:"id"`
			MemoryMB int    `json:"memoryMb"`
			CPUs     int    `json:"cpus"`
		} `json:"instance"`
	}
	if err := json.Unmarshal(out.Bytes(), &started); err != nil {
		t.Fatalf("decode start JSON %q: %v", out.String(), err)
	}
	if started.Instance.ID != "paper-1" || started.Instance.MemoryMB != 1024 || started.Instance.CPUs != 2 {
		t.Fatalf("unexpected start result: %+v", started)
	}

	out.Reset()
	errOut.Reset()
	if code := runWithContext(context.Background(), []string{"list", "--daemon-url", daemonURL, "--json"}, &out, &errOut); code != 0 {
		t.Fatalf("list exit code = %d, stderr: %s", code, errOut.String())
	}
	var listed struct {
		Instances []struct {
			ID string `json:"id"`
		} `json:"instances"`
		Total int `json:"total"`
	}
	if err := json.Unmarshal(out.Bytes(), &listed); err != nil {
		t.Fatalf("decode list JSON %q: %v", out.String(), err)
	}
	if listed.Total != 1 || len(listed.Instances) != 1 || listed.Instances[0].ID != "paper-1" {
		t.Fatalf("unexpected list result: %+v", listed)
	}
}

func TestRunJSONErrorKeepsStdoutClean(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	deadURL := "http://" + ln.Addr().String()
	_ = ln.Close()

	var out, errOut bytes.Buffer
	code := runWithContext(context.Background(), []string{"list", "--daemon-url", deadURL, "--json"}, &out, &errOut)
	if code == 0 {
		t.Fatal("expected a non-zero exit code for an unreachable daemon")
	}
	if out.Len() != 0 {
		t.Fatalf("stdout must stay clean on error, got %q", out.String())
	}
	if !strings.Contains(errOut.String(), "connect to daemon") {
		t.Fatalf("unexpected stderr: %q", errOut.String())
	}
}

func TestRunInstanceCommandDispatch(t *testing.T) {
	daemonURL := newStubDaemonURL(t)
	for _, args := range [][]string{
		{"logs", "paper-1", "--daemon-url", daemonURL, "--json"},
		{"reset", "paper-1", "--daemon-url", daemonURL, "--json"},
		{"stop", "paper-1", "--daemon-url", daemonURL, "--json"},
		{"exec", "paper-1", "--daemon-url", daemonURL, "--json", "say", "hi"},
	} {
		var out, errOut bytes.Buffer
		code := runWithContext(context.Background(), args, &out, &errOut)
		if code == 0 {
			t.Fatalf("args %v: expected a non-zero exit code for an unsupported stub route", args)
		}
		if out.Len() != 0 {
			t.Fatalf("args %v: stdout must stay clean, got %q", args, out.String())
		}
		if !strings.Contains(errOut.String(), "unknown route") {
			t.Fatalf("args %v: unexpected stderr: %q", args, errOut.String())
		}
	}
}

func TestRunHealthJSONAndFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != api.HealthPath {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(api.HealthResponse{
			Status:        api.StatusOK,
			Version:       version,
			UptimeSeconds: 42,
			Mounts: api.Mounts{
				Cache: api.MountStatus{Path: "/cache", Exists: true, Writable: true},
				Work:  api.MountStatus{Path: "/work", Exists: true, Writable: true, IsTmpfs: true},
			},
		})
	}))
	defer srv.Close()

	var out, errOut bytes.Buffer
	code := runWithContext(context.Background(), []string{"health", "--daemon-url", srv.URL, "--json"}, &out, &errOut)
	if code != 0 {
		t.Fatalf("expected exit code 0, got %d (stderr: %s)", code, errOut.String())
	}
	var health api.HealthResponse
	if err := json.Unmarshal(out.Bytes(), &health); err != nil {
		t.Fatalf("decode health JSON %q: %v", out.String(), err)
	}
	if health.Status != api.StatusOK || health.UptimeSeconds != 42 || !health.Mounts.Work.IsTmpfs {
		t.Fatalf("unexpected health: %+v", health)
	}

	degraded := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(api.HealthResponse{
			Status: api.StatusDegraded,
			Mounts: api.Mounts{
				Cache: api.MountStatus{Path: "/cache", Exists: true, Writable: true},
				Work:  api.MountStatus{Path: "/work", Exists: true, Writable: false},
			},
		})
	}))
	defer degraded.Close()
	out.Reset()
	errOut.Reset()
	if code := runWithContext(context.Background(), []string{"status", "--daemon-url", degraded.URL}, &out, &errOut); code == 0 {
		t.Fatal("expected non-zero exit code for degraded daemon")
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	deadURL := "http://" + ln.Addr().String()
	_ = ln.Close()
	out.Reset()
	errOut.Reset()
	if code := runWithContext(context.Background(), []string{"health", "--daemon-url", deadURL}, &out, &errOut); code == 0 {
		t.Fatal("expected non-zero exit code for unreachable daemon")
	}
}

func TestRunDaemonAndHealth(t *testing.T) {
	root := t.TempDir()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	ctx, cancel := context.WithCancel(context.Background())
	var out, errOut bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- runWithContext(ctx, []string{
			"daemon",
			"--addr", addr,
			"--cache-dir", filepath.Join(root, "cache"),
			"--work-dir", filepath.Join(root, "work"),
		}, &out, &errOut)
	}()

	daemonURL := "http://" + addr
	deadline := time.Now().Add(5 * time.Second)
	var health api.HealthResponse
	for {
		var outBuf, errBuf bytes.Buffer
		code := runWithContext(context.Background(), []string{"health", "--daemon-url", daemonURL, "--json"}, &outBuf, &errBuf)
		if code == 0 {
			if err := json.Unmarshal(outBuf.Bytes(), &health); err != nil {
				t.Fatalf("decode health JSON %q: %v", outBuf.String(), err)
			}
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("daemon did not become healthy: %s", errBuf.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	if health.Status != api.StatusOK || health.Version != version {
		t.Fatalf("unexpected health: %+v", health)
	}
	if !health.Mounts.Cache.Writable || !health.Mounts.Work.Writable {
		t.Fatalf("unexpected mounts: %+v", health.Mounts)
	}

	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("daemon exit code = %d, stderr: %s", code, errOut.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("daemon did not shut down")
	}
}

func TestRunDaemonEnvFlags(t *testing.T) {
	root := t.TempDir()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	t.Setenv("MC_DEV_SERVE_ADDR", addr)
	t.Setenv("MC_DEV_SERVE_CACHE_DIR", filepath.Join(root, "env-cache"))
	t.Setenv("MC_DEV_SERVE_WORK_DIR", filepath.Join(root, "env-work"))

	ctx, cancel := context.WithCancel(context.Background())
	var out, errOut bytes.Buffer
	done := make(chan int, 1)
	go func() { done <- runWithContext(ctx, []string{"daemon"}, &out, &errOut) }()

	url := fmt.Sprintf("http://%s", addr)
	deadline := time.Now().Add(5 * time.Second)
	for {
		var health api.HealthResponse
		var b, eb bytes.Buffer
		if code := runWithContext(context.Background(), []string{"health", "--daemon-url", url, "--json"}, &b, &eb); code == 0 {
			if err := json.Unmarshal(b.Bytes(), &health); err == nil {
				if health.Mounts.Cache.Path != filepath.Join(root, "env-cache") {
					t.Fatalf("unexpected cache path: %s", health.Mounts.Cache.Path)
				}
				break
			}
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("daemon env config did not become healthy: %s", eb.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	<-done
}

func TestRunHealthEnvURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(api.HealthResponse{
			Status:  api.StatusOK,
			Version: version,
			Mounts: api.Mounts{
				Cache: api.MountStatus{Path: "/cache", Exists: true, Writable: true},
				Work:  api.MountStatus{Path: "/work", Exists: true, Writable: true},
			},
		})
	}))
	defer srv.Close()
	t.Setenv("MC_DEV_SERVE_URL", srv.URL)

	var out bytes.Buffer
	if code := run([]string{"health", "--json"}, &out); code != 0 {
		t.Fatalf("expected exit code 0, got %d: %s", code, out.String())
	}
	if !strings.Contains(out.String(), api.StatusOK) {
		t.Fatalf("unexpected output: %q", out.String())
	}
}

func TestRunUnknownCommand(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := runWithContext(context.Background(), []string{"nope"}, &out, &errOut); code == 0 {
		t.Fatal("expected non-zero exit code for unknown command")
	}
	if !strings.Contains(errOut.String(), "unknown command") {
		t.Fatalf("unexpected stderr: %q", errOut.String())
	}
}
