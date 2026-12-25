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
		if !strings.Contains(out.String(), "Planned commands:") {
			t.Fatalf("args %v: expected default help text, got %q", args, out.String())
		}
	}
}

func TestRunMCP(t *testing.T) {
	var out bytes.Buffer
	code := run([]string{"mcp"}, &out)
	if code != 0 {
		t.Fatalf("expected exit code 0, got %d", code)
	}
	if !strings.Contains(out.String(), "not enabled yet") {
		t.Fatalf("unexpected mcp output: %q", out.String())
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
