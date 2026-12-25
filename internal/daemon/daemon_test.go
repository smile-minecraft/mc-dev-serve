package daemon

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/smile-minecraft/mc-dev-serve/internal/api"
)

func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("allocate port: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func getJSON(t *testing.T, url string, out any) int {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
		t.Fatalf("expected application/json, got %q", ct)
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	return resp.StatusCode
}

func httptestRecorder(path string, handler http.HandlerFunc, method ...string) *httptest.ResponseRecorder {
	m := http.MethodGet
	if len(method) > 0 {
		m = method[0]
	}
	req := httptest.NewRequest(m, path, nil)
	rec := httptest.NewRecorder()
	handler(rec, req)
	return rec
}

func TestStartHealthAndInfo(t *testing.T) {
	cacheDir := t.TempDir()
	workDir := t.TempDir()
	addr := freeAddr(t)

	srv := New(Config{
		Addr:     addr,
		CacheDir: cacheDir,
		WorkDir:  workDir,
		Version:  "test-version",
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Start(ctx) }()

	base := "http://" + addr
	var health api.HealthResponse
	deadline := time.Now().Add(3 * time.Second)
	for {
		resp, err := http.Get(base + api.HealthPath)
		if err == nil {
			_ = resp.Body.Close()
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("daemon did not start: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}

	if code := getJSON(t, base+api.HealthPath, &health); code != http.StatusOK {
		t.Fatalf("health status code = %d", code)
	}
	if health.Status != api.StatusOK {
		t.Fatalf("expected ok, got %q", health.Status)
	}
	if health.Version != "test-version" || health.GoVersion == "" || health.OS == "" || health.Arch == "" {
		t.Fatalf("unexpected health metadata: %+v", health)
	}
	if !health.Mounts.Cache.Exists || !health.Mounts.Cache.Writable || health.Mounts.Cache.Path != cacheDir {
		t.Fatalf("unexpected cache mount: %+v", health.Mounts.Cache)
	}
	if !health.Mounts.Work.Exists || !health.Mounts.Work.Writable || health.Mounts.Work.Path != workDir {
		t.Fatalf("unexpected work mount: %+v", health.Mounts.Work)
	}
	if health.UptimeSeconds < 0 {
		t.Fatalf("negative uptime: %d", health.UptimeSeconds)
	}

	var info api.InfoResponse
	if code := getJSON(t, base+api.InfoPath, &info); code != http.StatusOK {
		t.Fatalf("info status code = %d", code)
	}
	if info.Version != "test-version" || info.CacheDir != cacheDir || info.WorkDir != workDir {
		t.Fatalf("unexpected info: %+v", info)
	}
	if info.Addr == "" || info.StartedAt == "" || info.GoVersion == "" || info.OS == "" || info.Arch == "" {
		t.Fatalf("missing info fields: %+v", info)
	}
	if _, err := time.Parse(time.RFC3339Nano, info.StartedAt); err != nil {
		t.Fatalf("invalid startedAt %q: %v", info.StartedAt, err)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Start returned error on shutdown: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("daemon did not shut down gracefully")
	}
}

func TestHealthDegradedWhenReadOnlyMount(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permissions")
	}
	cacheDir := t.TempDir()
	workDir := t.TempDir()
	if err := os.Chmod(workDir, 0o555); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(workDir, 0o755) })

	srv := New(Config{Addr: "127.0.0.1:0", CacheDir: cacheDir, WorkDir: workDir})
	rec := httptestRecorder(api.HealthPath, srv.handleHealth)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for degraded health, got %d", rec.Code)
	}
	var health api.HealthResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &health); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if health.Status != api.StatusDegraded {
		t.Fatalf("expected degraded, got %q", health.Status)
	}
	if health.Mounts.Work.Writable || !health.Mounts.Cache.Writable {
		t.Fatalf("unexpected mounts: %+v", health.Mounts)
	}
}

func TestStartCreatesMissingDirectories(t *testing.T) {
	root := t.TempDir()
	cacheDir := filepath.Join(root, "nested", "cache")
	workDir := filepath.Join(root, "nested", "work")
	srv := New(Config{Addr: freeAddr(t), CacheDir: cacheDir, WorkDir: workDir})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Start(ctx) }()
	defer func() {
		cancel()
		<-done
	}()

	base := "http://" + srv.Addr()
	deadline := time.Now().Add(3 * time.Second)
	for {
		resp, err := http.Get(base + api.HealthPath)
		if err == nil {
			_ = resp.Body.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("daemon did not start: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}

	var health api.HealthResponse
	getJSON(t, base+api.HealthPath, &health)
	if health.Status != api.StatusOK {
		t.Fatalf("expected ok after mkdir, got %q (%+v)", health.Status, health.Mounts)
	}
}

func TestHealthMissingDirectory(t *testing.T) {
	root := t.TempDir()
	cacheDir := filepath.Join(root, "cache")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	workDir := filepath.Join(root, "missing-work")

	srv := New(Config{Addr: "127.0.0.1:0", CacheDir: cacheDir, WorkDir: workDir})
	rec := httptestRecorder(api.HealthPath, srv.handleHealth)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	var health api.HealthResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &health); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if health.Status != api.StatusDegraded {
		t.Fatalf("expected degraded, got %q", health.Status)
	}
	if health.Mounts.Work.Exists || health.Mounts.Work.Writable || health.Mounts.Work.Error == "" {
		t.Fatalf("unexpected work mount: %+v", health.Mounts.Work)
	}
	if !health.Mounts.Cache.Exists || !health.Mounts.Cache.Writable {
		t.Fatalf("unexpected cache mount: %+v", health.Mounts.Cache)
	}
}

func TestStartForceClosesLingeringConnection(t *testing.T) {
	addr := freeAddr(t)
	srv := New(Config{
		Addr:            addr,
		CacheDir:        t.TempDir(),
		WorkDir:         t.TempDir(),
		ShutdownTimeout: 200 * time.Millisecond,
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Start(ctx) }()

	base := "http://" + addr
	deadline := time.Now().Add(3 * time.Second)
	for {
		resp, err := http.Get(base + api.HealthPath)
		if err == nil {
			_ = resp.Body.Close()
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("daemon did not start: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}

	// A peer that connects but never sends a request stays in the "new"
	// connection state until ReadHeaderTimeout, so shutdown must not block on it.
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		cancel()
		t.Fatalf("dial: %v", err)
	}
	defer func() { _ = conn.Close() }()

	start := time.Now()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Start returned error on shutdown: %v", err)
		}
		if elapsed := time.Since(start); elapsed > 3*time.Second {
			t.Fatalf("shutdown took %v, want it bounded by the shutdown timeout", elapsed)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("daemon did not shut down with a lingering connection")
	}
}

func TestMethodNotAllowed(t *testing.T) {
	srv := New(Config{Addr: "127.0.0.1:0", CacheDir: t.TempDir(), WorkDir: t.TempDir()})
	rec := httptestRecorder(api.InfoPath, srv.handleInfo, http.MethodPost)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", rec.Code)
	}
	var errResp api.ErrorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &errResp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if errResp.Code != "method_not_allowed" {
		t.Fatalf("unexpected error response: %+v", errResp)
	}
}
