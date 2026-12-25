package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/smile-minecraft/mc-dev-serve/internal/api"
	"github.com/smile-minecraft/mc-dev-serve/internal/console"
	"github.com/smile-minecraft/mc-dev-serve/internal/diagnostics"
	"github.com/smile-minecraft/mc-dev-serve/internal/instance"
	"github.com/smile-minecraft/mc-dev-serve/internal/logs"
	"github.com/smile-minecraft/mc-dev-serve/internal/world"
)

const (
	// maxExecBodyBytes bounds one console command request.
	maxExecBodyBytes = 1 << 20
	// maxParseBodyBytes bounds a diagnostics parse request; it carries build
	// output inline, so it is larger than the other request bodies.
	maxParseBodyBytes = 8 << 20
	// maxExecOutputRunes caps the output of one command so a chatty command
	// never floods a model context.
	maxExecOutputRunes = 4000
	// execWriteGrace is how long the response write may outlive the command.
	execWriteGrace = 5 * time.Second
)

// execInstance serves POST /api/v1/instances/{id}/exec.
func (s *Server) execInstance(w http.ResponseWriter, r *http.Request, mgr *instance.Manager, id string) {
	if !s.requirePost(w, r) {
		return
	}
	var req api.ExecRequest
	if err := decodeJSONBody(w, r, maxExecBodyBytes, &req); err != nil {
		s.writeJSON(w, http.StatusBadRequest, api.ErrorResponse{
			Code:    "invalid_request",
			Message: err.Error(),
		})
		return
	}
	timeout, err := console.ParseTimeout(req.Timeout)
	if err != nil {
		s.writeJSON(w, http.StatusBadRequest, api.ErrorResponse{
			Code:    "invalid_request",
			Message: err.Error(),
		})
		return
	}

	router, err := s.consoleRouter(mgr, id)
	if err != nil {
		s.writeConsoleError(w, err)
		return
	}

	// A command may legitimately outlive the default write timeout of the
	// HTTP server, so the response deadline follows the command timeout.
	if ctrl := http.NewResponseController(w); ctrl != nil {
		_ = ctrl.SetWriteDeadline(time.Now().Add(timeout + execWriteGrace))
	}

	res, err := router.Exec(r.Context(), console.ExecRequest{
		Command:   req.Command,
		Transport: console.Transport(req.Transport),
		Timeout:   timeout,
	})
	if err != nil {
		s.writeConsoleError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, api.ExecResponse{
		Instance:   id,
		Transport:  res.Transport,
		Command:    res.Command,
		Output:     clipOutput(res.Output, maxExecOutputRunes),
		DurationMs: res.DurationMs,
	})
}

// consoleRouter builds the transport router of one instance. The stdin backend
// is always available; RCON is wired for the JVM cores and MSMP for the cores
// whose endpoint the daemon knows.
func (s *Server) consoleRouter(mgr *instance.Manager, id string) (*console.Router, error) {
	view, err := mgr.Get(id)
	if err != nil {
		return nil, err
	}
	if view.State != api.InstanceStateRunning {
		return nil, fmt.Errorf("%w: instance %s is %s", console.ErrNotRunning, id, view.State)
	}

	stdin, err := console.NewStdinExecutor(console.StdinOptions{
		Write:   func(_ context.Context, line string) error { return mgr.SendCommand(id, line) },
		LogPath: func() (string, error) { return mgr.LogPath(id) },
	})
	if err != nil {
		return nil, err
	}

	opts := console.RouteOptions{Core: view.Core, Stdin: stdin}
	if rconOpts, ok := s.rconOptions(view); ok {
		if exec, err := console.NewRCONExecutor(rconOpts); err == nil {
			opts.RCON = exec
		}
	}
	if msmpOpts, ok := s.msmpOptions(id); ok {
		if exec, err := console.NewMSMPExecutor(msmpOpts); err == nil {
			opts.MSMP = exec
		}
	}
	return console.NewRouter(opts)
}

// rconOptions reads the RCON endpoint of an instance from its configuration.
// The pumpkin core speaks MSMP instead, so it never gets an RCON backend.
func (s *Server) rconOptions(view api.InstanceView) (console.RCONOptions, bool) {
	if console.IsPumpkinCore(view.Core) || view.RconPort <= 0 {
		return console.RCONOptions{}, false
	}
	return console.RCONOptions{
		Addr:     net.JoinHostPort("127.0.0.1", strconv.Itoa(view.RconPort)),
		Password: rconPassword(view.Directory),
		Timeout:  console.DefaultTimeout,
	}, true
}

// rconPassword reads rcon.password from the server.properties of an instance
// and falls back to the deterministic default when the file does not set it.
func rconPassword(dir string) string {
	data, err := os.ReadFile(filepath.Join(dir, world.ServerPropertiesName))
	if err != nil {
		return world.DefaultRconPassword
	}
	for _, line := range strings.Split(string(data), "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if ok && strings.TrimSpace(key) == "rcon.password" {
			if password := strings.TrimSpace(value); password != "" {
				return password
			}
		}
	}
	return world.DefaultRconPassword
}

// msmpOptions resolves the MSMP endpoint of an instance. MSMP stays disabled
// when the daemon carries no resolver or the resolver answers with no address,
// which leaves the pumpkin core on stdin.
func (s *Server) msmpOptions(id string) (console.MSMPOptions, bool) {
	if s.cfg.MSMPURL == nil {
		return console.MSMPOptions{}, false
	}
	endpoint := strings.TrimSpace(s.cfg.MSMPURL(id))
	if endpoint == "" {
		return console.MSMPOptions{}, false
	}
	secret := ""
	if s.cfg.MSMPSecret != nil {
		secret = s.cfg.MSMPSecret(id)
	}
	return console.MSMPOptions{URL: endpoint, Secret: secret, Timeout: console.DefaultTimeout}, true
}

// logsInstance serves GET /api/v1/instances/{id}/logs.
func (s *Server) logsInstance(w http.ResponseWriter, r *http.Request, mgr *instance.Manager, id string) {
	if r.Method != http.MethodGet {
		s.writeJSON(w, http.StatusMethodNotAllowed, api.ErrorResponse{
			Code:    "method_not_allowed",
			Message: "only GET is supported",
		})
		return
	}
	path, err := mgr.LogPath(id)
	if err != nil {
		s.writeInstanceError(w, err)
		return
	}

	query := r.URL.Query()
	if _, _, err := logs.ParseSince(query.Get("since"), time.Now()); err != nil {
		s.writeJSON(w, http.StatusBadRequest, api.ErrorResponse{
			Code:    "invalid_request",
			Message: err.Error(),
		})
		return
	}
	q := logs.Query{Path: path, Since: query.Get("since")}
	if raw := strings.TrimSpace(query.Get("limit")); raw != "" {
		n, convErr := strconv.Atoi(raw)
		if convErr != nil || n < 0 {
			s.writeJSON(w, http.StatusBadRequest, api.ErrorResponse{
				Code:    "invalid_request",
				Message: "limit must be a non-negative integer",
			})
			return
		}
		q.TopN = n
	}
	if raw := strings.TrimSpace(query.Get("tail")); raw != "" {
		n, convErr := strconv.Atoi(raw)
		if convErr != nil || n < 0 {
			s.writeJSON(w, http.StatusBadRequest, api.ErrorResponse{
				Code:    "invalid_request",
				Message: "tail must be a non-negative integer",
			})
			return
		}
		q.TailLines = n
	}

	res, err := logs.Read(q)
	if err != nil {
		s.writeLogError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, api.LogsResponse{
		Instance:         id,
		RawLogPath:       res.RawLogPath,
		Since:            res.Since,
		TotalLines:       res.TotalLines,
		FilteredLines:    res.FilteredLines,
		Diagnostics:      apiDiagnostics(res.Diagnostics),
		TotalDiagnostics: res.TotalDiagnostics,
		NoiseLines:       res.NoiseLines,
		Counts:           res.Counts,
		Truncated:        res.Truncated,
		Tail:             res.Tail,
		TailTruncated:    res.TailTruncated,
	})
}

// handleDiagnosticsParse serves POST /api/v1/diagnostics/parse. It parses build
// output or a log the caller passes inline or by path, and answers with the
// same compact Top-N summary the log endpoint returns.
func (s *Server) handleDiagnosticsParse(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.writeJSON(w, http.StatusMethodNotAllowed, api.ErrorResponse{
			Code:    "method_not_allowed",
			Message: "only POST is supported",
		})
		return
	}
	var req api.DiagnosticsParseRequest
	if err := decodeJSONBody(w, r, maxParseBodyBytes, &req); err != nil {
		s.writeJSON(w, http.StatusBadRequest, api.ErrorResponse{
			Code:    "invalid_request",
			Message: err.Error(),
		})
		return
	}
	if req.TopN < 0 || req.TailLines < 0 {
		s.writeJSON(w, http.StatusBadRequest, api.ErrorResponse{
			Code:    "invalid_request",
			Message: "topN and tailLines must not be negative",
		})
		return
	}

	if path := strings.TrimSpace(req.Path); path != "" {
		abs, err := s.allowedReadPath(path)
		if err != nil {
			s.writeJSON(w, http.StatusBadRequest, api.ErrorResponse{
				Code:    "invalid_path",
				Message: err.Error(),
			})
			return
		}
		res, err := logs.Read(logs.Query{Path: abs, TopN: req.TopN, TailLines: req.TailLines})
		if err != nil {
			s.writeLogError(w, err)
			return
		}
		s.writeJSON(w, http.StatusOK, api.DiagnosticsParseResponse{
			SourcePath:       res.RawLogPath,
			Diagnostics:      apiDiagnostics(res.Diagnostics),
			TotalDiagnostics: res.TotalDiagnostics,
			TotalLines:       res.TotalLines,
			NoiseLines:       res.NoiseLines,
			Counts:           res.Counts,
			Truncated:        res.Truncated,
			Tail:             res.Tail,
			TailTruncated:    res.TailTruncated,
		})
		return
	}

	if strings.TrimSpace(req.Text) == "" {
		s.writeJSON(w, http.StatusBadRequest, api.ErrorResponse{
			Code:    "invalid_request",
			Message: "text or path is required",
		})
		return
	}
	summary := diagnostics.Parse(req.Text, diagnostics.Options{TopN: req.TopN})
	resp := api.DiagnosticsParseResponse{
		Diagnostics:      apiDiagnostics(summary.Diagnostics),
		TotalDiagnostics: summary.TotalDiagnostics,
		TotalLines:       summary.TotalLines,
		NoiseLines:       summary.NoiseLines,
		Counts:           summary.Counts,
		Truncated:        summary.Truncated,
	}
	if req.TailLines > 0 {
		resp.Tail, resp.TailTruncated = tailText(req.Text, req.TailLines)
	}
	s.writeJSON(w, http.StatusOK, resp)
}

// allowedReadPath confines a caller supplied path to the work or cache
// directory, so the parse endpoint never reads an arbitrary file.
func (s *Server) allowedReadPath(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolve %q: %w", path, err)
	}
	for _, root := range []string{s.cfg.WorkDir, s.cfg.CacheDir} {
		rootAbs, err := filepath.Abs(root)
		if err != nil {
			continue
		}
		rel, err := filepath.Rel(rootAbs, abs)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
			continue
		}
		return abs, nil
	}
	return "", fmt.Errorf("path %s is outside the work and cache directories", path)
}

// decodeJSONBody reads one bounded JSON request body.
func decodeJSONBody(w http.ResponseWriter, r *http.Request, limit int64, out any) error {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		return fmt.Errorf("read request body: %w", err)
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return errors.New("request body is required")
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("invalid JSON body: %w", err)
	}
	return nil
}

// writeConsoleError maps the console errors onto HTTP status codes.
func (s *Server) writeConsoleError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	code := "exec_failed"
	switch {
	case errors.Is(err, console.ErrEmptyCommand):
		status, code = http.StatusBadRequest, "invalid_request"
	case errors.Is(err, console.ErrUnsupported):
		status, code = http.StatusBadRequest, "unsupported_transport"
	case errors.Is(err, console.ErrTimeout):
		status, code = http.StatusGatewayTimeout, "exec_timeout"
	case errors.Is(err, console.ErrAuthFailed):
		status, code = http.StatusBadGateway, "console_auth_failed"
	case errors.Is(err, console.ErrNotRunning):
		status, code = http.StatusConflict, "instance_not_running"
	case errors.Is(err, instance.ErrNotFound):
		status, code = http.StatusNotFound, "instance_not_found"
	}
	s.writeJSON(w, status, api.ErrorResponse{Code: code, Message: err.Error()})
}

// writeLogError maps the log reader errors onto HTTP status codes.
func (s *Server) writeLogError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	code := "log_read_failed"
	if errors.Is(err, logs.ErrNotFound) {
		status, code = http.StatusNotFound, "log_not_found"
	}
	s.writeJSON(w, status, api.ErrorResponse{Code: code, Message: err.Error()})
}

// apiDiagnostics converts the parser findings into the wire type.
func apiDiagnostics(in []diagnostics.Diagnostic) []api.Diagnostic {
	out := make([]api.Diagnostic, 0, len(in))
	for _, diag := range in {
		conv := api.Diagnostic{
			Kind:      string(diag.Kind),
			Severity:  string(diag.Severity),
			Summary:   diag.Summary,
			File:      diag.File,
			Line:      diag.Line,
			Column:    diag.Column,
			Count:     diag.Count,
			FirstLine: diag.FirstLine,
		}
		if len(diag.Frames) > 0 {
			conv.Frames = make([]api.DiagnosticFrame, 0, len(diag.Frames))
			for _, frame := range diag.Frames {
				conv.Frames = append(conv.Frames, api.DiagnosticFrame{
					Class:  frame.Class,
					Method: frame.Method,
					File:   frame.File,
					Line:   frame.Line,
				})
			}
		}
		out = append(out, conv)
	}
	return out
}

// clipOutput shortens a command output to at most max runes, marking the cut.
func clipOutput(out string, max int) string {
	runes := []rune(out)
	if len(runes) <= max {
		return out
	}
	return string(runes[:max]) + "\n... (output truncated)"
}

// tailText returns the last n lines of text, bounded by the log tail cap.
func tailText(text string, n int) ([]string, bool) {
	truncated := false
	if n > logs.MaxTailLines {
		n = logs.MaxTailLines
		truncated = true
	}
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	if len(lines) <= n {
		return lines, truncated
	}
	return lines[len(lines)-n:], truncated
}
