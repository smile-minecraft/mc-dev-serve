// Package daemon implements the in-container HTTP control plane.
package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/smile-minecraft/mc-dev-serve/internal/api"
	"github.com/smile-minecraft/mc-dev-serve/internal/instance"
)

const (
	DefaultAddr     = ":7777"
	DefaultCacheDir = "/cache"
	DefaultWorkDir  = "/work"

	// DefaultShutdownTimeout bounds how long Start waits for in-flight requests
	// before the remaining connections are force-closed.
	DefaultShutdownTimeout = 3 * time.Second
)

// Config configures a daemon instance.
type Config struct {
	Addr     string
	CacheDir string
	WorkDir  string
	Version  string
	// ShutdownTimeout bounds graceful shutdown; zero selects the default.
	ShutdownTimeout time.Duration
	// Instances overrides the instance manager. Nil builds the default one
	// from the shared cache, the downloader and the JRE manager.
	Instances *instance.Manager
	// MSMPURL resolves the MSMP WebSocket endpoint of one instance. Nil keeps
	// MSMP disabled, so every core falls back to its console channel.
	MSMPURL func(instanceID string) string
	// MSMPSecret resolves the MSMP secret token of one instance.
	MSMPSecret func(instanceID string) string
}

// withDefaults fills unset fields with defaults.
func (c Config) withDefaults() Config {
	if c.Addr == "" {
		c.Addr = DefaultAddr
	}
	if c.CacheDir == "" {
		c.CacheDir = DefaultCacheDir
	}
	if c.WorkDir == "" {
		c.WorkDir = DefaultWorkDir
	}
	if c.Version == "" {
		c.Version = "0.0.1-dev"
	}
	if c.ShutdownTimeout <= 0 {
		c.ShutdownTimeout = DefaultShutdownTimeout
	}
	return c
}

// Server serves the daemon HTTP API.
type Server struct {
	cfg       Config
	startedAt time.Time
	httpSrv   *http.Server
	listener  net.Listener

	// instances runs the isolated game server processes. instanceErr keeps the
	// reason the manager could not be prepared, so the API can report it
	// instead of failing to start the whole daemon.
	instances   *instance.Manager
	instanceErr error

	mu     sync.Mutex
	closed bool
}

// New creates a daemon server with the given configuration.
func New(cfg Config) *Server {
	cfg = cfg.withDefaults()
	s := &Server{cfg: cfg, startedAt: time.Now().UTC()}
	if cfg.Instances != nil {
		s.instances = cfg.Instances
	} else {
		mgr, err := newInstanceManager(cfg)
		if err != nil {
			s.instanceErr = err
		} else {
			s.instances = mgr
		}
	}

	mux := http.NewServeMux()
	mux.HandleFunc(api.HealthPath, s.handleHealth)
	mux.HandleFunc(api.InfoPath, s.handleInfo)
	mux.HandleFunc(api.InstancesPath, s.handleInstances)
	mux.HandleFunc(api.InstancePathPrefix, s.handleInstance)
	mux.HandleFunc(api.DiagnosticsParsePath, s.handleDiagnosticsParse)
	s.httpSrv = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       30 * time.Second,
	}
	return s
}

// Addr returns the configured listen address.
func (s *Server) Addr() string { return s.cfg.Addr }

// Start ensures the configured directories exist, starts listening, and blocks
// until ctx is canceled or the HTTP server stops. Shutdown is called on cancel.
func (s *Server) Start(ctx context.Context) error {
	for _, dir := range []string{s.cfg.CacheDir, s.cfg.WorkDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("prepare directory %s: %w", dir, err)
		}
	}

	ln, err := net.Listen("tcp", s.cfg.Addr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", s.cfg.Addr, err)
	}
	s.mu.Lock()
	s.listener = ln
	s.mu.Unlock()

	errCh := make(chan error, 1)
	go func() {
		if err := s.httpSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
			return
		}
		errCh <- nil
	}()

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), s.cfg.ShutdownTimeout)
		defer cancel()
		if err := s.Shutdown(shutdownCtx); err != nil {
			// A peer may have opened a connection without sending a request:
			// such a connection only leaves the "new" state after
			// ReadHeaderTimeout, which outlives the shutdown grace period.
			// Force-close the remaining connections so shutdown stays bounded.
			_ = s.httpSrv.Close()
		}
		return nil
	case err := <-errCh:
		return err
	}
}

// Shutdown gracefully stops the HTTP server and every running instance, so no
// game server outlives the daemon.
func (s *Server) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.mu.Unlock()

	err := s.httpSrv.Shutdown(ctx)
	if s.instances != nil {
		stopCtx := ctx
		if ctx.Err() != nil {
			// The HTTP drain consumed the grace period. Give the instances
			// their own bounded window so they still stop cleanly.
			var cancel context.CancelFunc
			stopCtx, cancel = context.WithTimeout(context.Background(), DefaultShutdownTimeout)
			defer cancel()
		}
		if instanceErr := s.instances.ShutdownAll(stopCtx); instanceErr != nil && err == nil {
			err = instanceErr
		}
	}
	return err
}

func (s *Server) writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) handleInfo(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		s.writeJSON(w, http.StatusMethodNotAllowed, api.ErrorResponse{
			Code:    "method_not_allowed",
			Message: "only GET is supported",
		})
		return
	}
	s.writeJSON(w, http.StatusOK, api.InfoResponse{
		Version:   s.cfg.Version,
		GoVersion: runtime.Version(),
		OS:        runtime.GOOS,
		Arch:      runtime.GOARCH,
		Addr:      s.addr(),
		CacheDir:  s.cfg.CacheDir,
		WorkDir:   s.cfg.WorkDir,
		StartedAt: s.startedAt.Format(time.RFC3339Nano),
	})
}

func (s *Server) addr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.listener != nil {
		return s.listener.Addr().String()
	}
	return s.cfg.Addr
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		s.writeJSON(w, http.StatusMethodNotAllowed, api.ErrorResponse{
			Code:    "method_not_allowed",
			Message: "only GET is supported",
		})
		return
	}

	cache := inspectMount(s.cfg.CacheDir)
	work := inspectMount(s.cfg.WorkDir)
	status := api.StatusOK
	if !cache.Writable || !work.Writable {
		status = api.StatusDegraded
	}

	s.writeJSON(w, http.StatusOK, api.HealthResponse{
		Status:        status,
		Version:       s.cfg.Version,
		GoVersion:     runtime.Version(),
		OS:            runtime.GOOS,
		Arch:          runtime.GOARCH,
		UptimeSeconds: int64(time.Since(s.startedAt).Seconds()),
		Mounts: api.Mounts{
			Cache: cache,
			Work:  work,
		},
	})
}

// inspectMount checks that a directory exists and is writable using a temporary
// probe file, and reports whether it is a tmpfs mount on a best-effort basis.
func inspectMount(dir string) api.MountStatus {
	st := api.MountStatus{Path: dir}
	info, err := os.Stat(dir)
	if err != nil {
		st.Error = err.Error()
		return st
	}
	st.Exists = info.IsDir()
	if !st.Exists {
		st.Error = "not a directory"
		return st
	}

	probe, err := os.CreateTemp(dir, ".mc-dev-serve-probe-*")
	if err != nil {
		st.Error = err.Error()
		return st
	}
	name := probe.Name()
	if _, err := probe.WriteString("ok"); err != nil {
		_ = probe.Close()
		_ = os.Remove(name)
		st.Error = err.Error()
		return st
	}
	if err := probe.Close(); err != nil {
		_ = os.Remove(name)
		st.Error = err.Error()
		return st
	}
	if err := os.Remove(name); err != nil {
		st.Error = err.Error()
		return st
	}
	st.Writable = true
	st.IsTmpfs = isTmpfs(dir)
	return st
}

// isTmpfs checks /proc/mounts on Linux; elsewhere it simply returns false.
func isTmpfs(dir string) bool {
	if runtime.GOOS != "linux" {
		return false
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return false
	}
	f, err := os.Open("/proc/mounts")
	if err != nil {
		return false
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 3 || fields[2] != "tmpfs" {
			continue
		}
		mountPoint, err := filepath.Abs(unescapeMountPath(fields[1]))
		if err == nil && (abs == mountPoint || strings.HasPrefix(abs, mountPoint+string(filepath.Separator))) {
			return true
		}
	}
	return false
}

func unescapeMountPath(s string) string {
	replacer := strings.NewReplacer(
		`\040`, " ",
		`\011`, "\t",
		`\012`, "\n",
		`\134`, "\\",
	)
	return replacer.Replace(s)
}
