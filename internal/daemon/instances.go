package daemon

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/smile-minecraft/mc-dev-serve/internal/api"
	"github.com/smile-minecraft/mc-dev-serve/internal/cache"
	"github.com/smile-minecraft/mc-dev-serve/internal/downloader"
	"github.com/smile-minecraft/mc-dev-serve/internal/instance"
	"github.com/smile-minecraft/mc-dev-serve/internal/packhost"
	"github.com/smile-minecraft/mc-dev-serve/internal/runtime"
)

const (
	// maxDeployBytes bounds an uploaded artifact.
	maxDeployBytes = 512 << 20
	// maxMultipartMemory is how much of an upload is buffered in memory before
	// it is spilled to a temporary file.
	maxMultipartMemory = 32 << 20
	// maxStartBodyBytes bounds a start request body. A start request may carry
	// a base64 resource pack, so it shares the deploy bound instead of the
	// smaller control-plane limit.
	maxStartBodyBytes = maxDeployBytes
)

// newInstanceManager wires the shared cache, downloader, JRE manager and pack
// host into an instance manager.
func newInstanceManager(cfg Config, packs *packhost.Host) (*instance.Manager, error) {
	cacheMgr, err := cache.New(cfg.CacheDir)
	if err != nil {
		return nil, fmt.Errorf("prepare cache: %w", err)
	}
	dl, err := downloader.New(downloader.Options{Cache: cacheMgr})
	if err != nil {
		return nil, fmt.Errorf("prepare downloader: %w", err)
	}
	rt, err := runtime.New(runtime.Options{Cache: cacheMgr})
	if err != nil {
		return nil, fmt.Errorf("prepare runtime: %w", err)
	}
	var packHost instance.PackHost
	if packs != nil {
		packHost = packs
	}
	mgr, err := instance.New(instance.Options{
		WorkDir:   cfg.WorkDir,
		CacheDir:  cfg.CacheDir,
		Artifacts: instance.NewDownloaderArtifacts(dl),
		Runtimes:  instance.NewRuntimeJavas(rt),
		Packs:     packHost,
	})
	if err != nil {
		return nil, fmt.Errorf("prepare instance manager: %w", err)
	}
	return mgr, nil
}

// instancesReady returns the instance manager, or answers the request itself
// when the manager could not be prepared.
func (s *Server) instancesReady(w http.ResponseWriter) *instance.Manager {
	if s.instances != nil {
		return s.instances
	}
	message := "instance manager is unavailable"
	if s.instanceErr != nil {
		message = s.instanceErr.Error()
	}
	s.writeJSON(w, http.StatusServiceUnavailable, api.ErrorResponse{
		Code:    "instances_unavailable",
		Message: message,
	})
	return nil
}

// handleInstances serves POST (start) and GET (list) on /api/v1/instances.
func (s *Server) handleInstances(w http.ResponseWriter, r *http.Request) {
	mgr := s.instancesReady(w)
	if mgr == nil {
		return
	}
	switch r.Method {
	case http.MethodGet:
		views := mgr.List()
		s.writeJSON(w, http.StatusOK, api.ListInstancesResponse{
			Instances: views,
			Total:     len(views),
		})
	case http.MethodPost:
		s.startInstance(w, r, mgr)
	default:
		s.writeJSON(w, http.StatusMethodNotAllowed, api.ErrorResponse{
			Code:    "method_not_allowed",
			Message: "only GET and POST are supported",
		})
	}
}

func (s *Server) startInstance(w http.ResponseWriter, r *http.Request, mgr *instance.Manager) {
	var req api.StartInstanceRequest
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxStartBodyBytes))
	if err != nil {
		s.writeJSON(w, http.StatusBadRequest, api.ErrorResponse{
			Code:    "invalid_request",
			Message: "read request body: " + err.Error(),
		})
		return
	}
	if len(bytes.TrimSpace(body)) == 0 {
		s.writeJSON(w, http.StatusBadRequest, api.ErrorResponse{
			Code:    "invalid_request",
			Message: "request body is required",
		})
		return
	}
	if err := json.Unmarshal(body, &req); err != nil {
		s.writeJSON(w, http.StatusBadRequest, api.ErrorResponse{
			Code:    "invalid_request",
			Message: "invalid JSON body: " + err.Error(),
		})
		return
	}

	view, err := mgr.Start(r.Context(), req)
	if err != nil {
		s.writeInstanceError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, view)
}

// handleInstance serves the per-instance routes below /api/v1/instances/.
func (s *Server) handleInstance(w http.ResponseWriter, r *http.Request) {
	mgr := s.instancesReady(w)
	if mgr == nil {
		return
	}

	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, api.InstancePathPrefix), "/")
	if rest == "" {
		s.writeJSON(w, http.StatusNotFound, api.ErrorResponse{
			Code:    "instance_not_found",
			Message: "instance id is required",
		})
		return
	}
	id, action, _ := strings.Cut(rest, "/")

	switch api.NormalizeAction(action) {
	case "":
		s.handleInstanceResource(w, r, mgr, id)
	case api.InstanceStopAction:
		if !s.requirePost(w, r) {
			return
		}
		view, err := mgr.Stop(r.Context(), id)
		if err != nil {
			s.writeInstanceError(w, err)
			return
		}
		s.writeJSON(w, http.StatusOK, view)
	case api.InstanceResetAction:
		if !s.requirePost(w, r) {
			return
		}
		resp, err := mgr.Reset(r.Context(), id)
		if err != nil {
			s.writeInstanceError(w, err)
			return
		}
		s.writeJSON(w, http.StatusOK, resp)
	case api.InstanceDeployAction:
		if !s.requirePost(w, r) {
			return
		}
		s.deployInstance(w, r, mgr, id)
	case api.InstanceExecAction:
		s.execInstance(w, r, mgr, id)
	case api.InstanceLogsAction:
		s.logsInstance(w, r, mgr, id)
	default:
		s.writeJSON(w, http.StatusNotFound, api.ErrorResponse{
			Code:    "not_found",
			Message: "unknown instance action " + action,
		})
	}
}

// handleInstanceResource serves GET and DELETE on /api/v1/instances/{id}.
func (s *Server) handleInstanceResource(w http.ResponseWriter, r *http.Request, mgr *instance.Manager, id string) {
	switch r.Method {
	case http.MethodGet:
		view, err := mgr.Get(id)
		if err != nil {
			s.writeInstanceError(w, err)
			return
		}
		s.writeJSON(w, http.StatusOK, view)
	case http.MethodDelete:
		view, err := mgr.Delete(r.Context(), id)
		if err != nil {
			s.writeInstanceError(w, err)
			return
		}
		// The pack of a deleted instance stops being served right away.
		if s.packs != nil {
			s.packs.Unregister(id)
		}
		s.writeJSON(w, http.StatusOK, view)
	default:
		s.writeJSON(w, http.StatusMethodNotAllowed, api.ErrorResponse{
			Code:    "method_not_allowed",
			Message: "only GET and DELETE are supported",
		})
	}
}

func (s *Server) deployInstance(w http.ResponseWriter, r *http.Request, mgr *instance.Manager, id string) {
	req, err := decodeDeployRequest(w, r)
	if err != nil {
		s.writeJSON(w, http.StatusBadRequest, api.ErrorResponse{
			Code:    "invalid_request",
			Message: err.Error(),
		})
		return
	}
	resp, err := mgr.Deploy(r.Context(), id, req)
	if err != nil {
		s.writeInstanceError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, resp)
}

// decodeDeployRequest accepts either a JSON body (base64 content or a path) or
// a multipart upload carrying the artifact.
func decodeDeployRequest(w http.ResponseWriter, r *http.Request) (api.DeployRequest, error) {
	var req api.DeployRequest
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err == nil && strings.HasPrefix(mediaType, "multipart/") {
		return decodeMultipartDeploy(w, r)
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxDeployBytes))
	if err != nil {
		return req, fmt.Errorf("read request body: %w", err)
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return req, errors.New("request body is required")
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return req, fmt.Errorf("invalid JSON body: %w", err)
	}
	return req, nil
}

func decodeMultipartDeploy(w http.ResponseWriter, r *http.Request) (api.DeployRequest, error) {
	var req api.DeployRequest
	r.Body = http.MaxBytesReader(w, r.Body, maxDeployBytes+maxMultipartMemory)
	if err := r.ParseMultipartForm(maxMultipartMemory); err != nil {
		return req, fmt.Errorf("invalid multipart body: %w", err)
	}
	req.Kind = r.FormValue("kind")
	req.Strategy = r.FormValue("strategy")
	req.Command = r.FormValue("command")
	req.Filename = r.FormValue("filename")

	file, header, err := r.FormFile("file")
	if err != nil {
		file, header, err = r.FormFile("artifact")
	}
	if err != nil {
		return req, errors.New("multipart body must carry a file or artifact part")
	}
	defer func() { _ = file.Close() }()

	if req.Filename == "" && header != nil {
		// Browsers and curl send a path for some clients; keep only the name.
		req.Filename = filepath.Base(strings.ReplaceAll(header.Filename, "\\", "/"))
	}
	data, err := io.ReadAll(io.LimitReader(file, maxDeployBytes+1))
	if err != nil {
		return req, fmt.Errorf("read upload: %w", err)
	}
	if int64(len(data)) > maxDeployBytes {
		return req, fmt.Errorf("upload exceeds %d bytes", int64(maxDeployBytes))
	}
	req.Content = base64.StdEncoding.EncodeToString(data)
	return req, nil
}

func (s *Server) requirePost(w http.ResponseWriter, r *http.Request) bool {
	if r.Method == http.MethodPost {
		return true
	}
	s.writeJSON(w, http.StatusMethodNotAllowed, api.ErrorResponse{
		Code:    "method_not_allowed",
		Message: "only POST is supported",
	})
	return false
}

// writeInstanceError maps the manager errors onto HTTP status codes.
func (s *Server) writeInstanceError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	code := "internal_error"
	switch {
	case errors.Is(err, instance.ErrInvalidRequest):
		status, code = http.StatusBadRequest, "invalid_request"
	case errors.Is(err, instance.ErrNotFound):
		status, code = http.StatusNotFound, "instance_not_found"
	case errors.Is(err, instance.ErrAlreadyRunning):
		status, code = http.StatusConflict, "instance_already_running"
	case errors.Is(err, instance.ErrClosed):
		status, code = http.StatusServiceUnavailable, "daemon_shutting_down"
	}
	s.writeJSON(w, status, api.ErrorResponse{Code: code, Message: err.Error()})
}
