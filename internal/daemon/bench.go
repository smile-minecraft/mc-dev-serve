package daemon

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"

	"github.com/smile-minecraft/mc-dev-serve/internal/api"
)

// maxBenchLockBodyBytes bounds the body of an acquire request. The request
// only carries an instance id and one flag.
const maxBenchLockBodyBytes = 8 << 10

// benchLock is the exclusive benchmark lock of the daemon. It is held for the
// whole run of one benchmark, so two benchmarks never measure the same
// container at once.
type benchLock struct {
	mu sync.Mutex
	// token is empty while no benchmark holds the lock.
	token          string
	instance       string
	exclusive      bool
	benchmarkValid bool
	warning        string
}

// handleBenchLock serves POST (acquire) and DELETE (release) on
// /api/v1/bench/lock.
func (s *Server) handleBenchLock(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost:
		s.acquireBenchLock(w, r)
	case http.MethodDelete:
		s.releaseBenchLock(w, r)
	default:
		s.writeJSON(w, http.StatusMethodNotAllowed, api.ErrorResponse{
			Code:    "method_not_allowed",
			Message: "only POST and DELETE are supported",
		})
	}
}

// acquireBenchLock grants the benchmark lock to one running instance. It
// refuses with 409 while another benchmark holds the lock and, by default,
// while any other instance of the container is still running or starting.
func (s *Server) acquireBenchLock(w http.ResponseWriter, r *http.Request) {
	var req api.BenchLockRequest
	if err := decodeBenchLockRequest(w, r, &req); err != nil {
		s.writeJSON(w, http.StatusBadRequest, api.ErrorResponse{
			Code:    "invalid_request",
			Message: err.Error(),
		})
		return
	}
	instance := strings.TrimSpace(req.Instance)
	if instance == "" {
		s.writeJSON(w, http.StatusBadRequest, api.ErrorResponse{
			Code:    "invalid_request",
			Message: "instance is required",
		})
		return
	}

	mgr := s.instancesReady(w)
	if mgr == nil {
		return
	}
	views := mgr.List()
	var target *api.InstanceView
	active := make([]string, 0, len(views))
	for i := range views {
		view := views[i]
		if view.ID == instance {
			target = &views[i]
			continue
		}
		if view.State == api.InstanceStateRunning || view.State == api.InstanceStateStarting {
			active = append(active, view.ID)
		}
	}
	if target == nil {
		s.writeJSON(w, http.StatusNotFound, api.ErrorResponse{
			Code:    "instance_not_found",
			Message: fmt.Sprintf("instance %s does not exist", instance),
		})
		return
	}
	if target.State != api.InstanceStateRunning {
		s.writeJSON(w, http.StatusConflict, api.ErrorResponse{
			Code:    "instance_not_running",
			Message: fmt.Sprintf("instance %s is %s; a benchmark needs a running instance", instance, target.State),
		})
		return
	}
	sort.Strings(active)

	lock := &s.bench
	lock.mu.Lock()
	defer lock.mu.Unlock()
	if lock.token != "" {
		s.writeJSON(w, http.StatusConflict, api.ErrorResponse{
			Code:    "bench_lock_conflict",
			Message: fmt.Sprintf("a benchmark already holds the lock on instance %s", lock.instance),
		})
		return
	}
	if len(active) > 0 && !req.AllowShared {
		listed := strings.Join(active, ", ")
		s.writeJSON(w, http.StatusConflict, api.ErrorResponse{
			Code: "bench_not_exclusive",
			Message: fmt.Sprintf(
				"a valid benchmark needs the whole container, but %s %s still active; stop them or rerun with --allow-shared",
				listed, activeVerb(len(active))),
		})
		return
	}
	token, err := newBenchToken()
	if err != nil {
		s.writeJSON(w, http.StatusInternalServerError, api.ErrorResponse{
			Code:    "bench_lock_failed",
			Message: fmt.Sprintf("generate the bench lock token: %v", err),
		})
		return
	}

	exclusive := len(active) == 0 && !req.AllowShared
	warning := ""
	if req.AllowShared {
		if len(active) > 0 {
			warning = fmt.Sprintf(
				"shared benchmark: %s %s still active, so these MSPT values are not a valid baseline",
				strings.Join(active, ", "), activeVerb(len(active)))
		} else {
			warning = "shared benchmark: --allow-shared was requested, so these MSPT values are not reported as a valid baseline"
		}
	}
	lock.token = token
	lock.instance = instance
	lock.exclusive = exclusive
	lock.benchmarkValid = exclusive
	lock.warning = warning

	s.writeJSON(w, http.StatusOK, api.BenchLockResponse{
		Token:           token,
		Instance:        instance,
		Exclusive:       exclusive,
		BenchmarkValid:  exclusive,
		ActiveInstances: active,
		Warning:         warning,
	})
}

// releaseBenchLock frees the lock of one token. A missing or foreign token is
// refused, so a stray call never releases a running benchmark.
func (s *Server) releaseBenchLock(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimSpace(r.URL.Query().Get("token"))
	if token == "" {
		s.writeJSON(w, http.StatusBadRequest, api.ErrorResponse{
			Code:    "invalid_request",
			Message: "token is required",
		})
		return
	}
	lock := &s.bench
	lock.mu.Lock()
	defer lock.mu.Unlock()
	if lock.token == "" {
		s.writeJSON(w, http.StatusConflict, api.ErrorResponse{
			Code:    "bench_lock_not_held",
			Message: "no benchmark lock is currently held",
		})
		return
	}
	if lock.token != token {
		s.writeJSON(w, http.StatusConflict, api.ErrorResponse{
			Code:    "bench_lock_token_mismatch",
			Message: "the bench lock token does not match the held lock",
		})
		return
	}
	released := api.BenchLockResponse{
		Instance:        lock.instance,
		Exclusive:       lock.exclusive,
		BenchmarkValid:  lock.benchmarkValid,
		ActiveInstances: []string{},
	}
	lock.token, lock.instance, lock.exclusive, lock.benchmarkValid, lock.warning = "", "", false, false, ""
	s.writeJSON(w, http.StatusOK, released)
}

// decodeBenchLockRequest reads one bounded acquire body. An empty body is the
// default, fully exclusive request.
func decodeBenchLockRequest(w http.ResponseWriter, r *http.Request, out *api.BenchLockRequest) error {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBenchLockBodyBytes))
	if err != nil {
		return fmt.Errorf("read request body: %w", err)
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return nil
	}
	if err := json.Unmarshal(body, out); err != nil {
		return errors.New("invalid JSON body")
	}
	return nil
}

// activeVerb keeps the conflict messages readable for one or many instances.
func activeVerb(count int) string {
	if count == 1 {
		return "is"
	}
	return "are"
}

// newBenchToken mints the token that authorizes one lock release.
func newBenchToken() (string, error) {
	buffer := make([]byte, 16)
	if _, err := rand.Read(buffer); err != nil {
		return "", err
	}
	return hex.EncodeToString(buffer), nil
}
