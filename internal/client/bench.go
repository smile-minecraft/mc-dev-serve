package client

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/smile-minecraft/mc-dev-serve/internal/api"
)

// AcquireBenchLock takes the benchmark lock through POST /api/v1/bench/lock.
// The daemon answers 409 when another benchmark holds the lock or when another
// instance of the container is still active while the request is exclusive.
func (c *Client) AcquireBenchLock(ctx context.Context, req api.BenchLockRequest) (api.BenchLockResponse, error) {
	var resp api.BenchLockResponse
	if err := c.post(ctx, api.BenchLockPath, req, &resp); err != nil {
		return api.BenchLockResponse{}, err
	}
	if resp.ActiveInstances == nil {
		resp.ActiveInstances = []string{}
	}
	return resp, nil
}

// ReleaseBenchLock releases one lock through DELETE /api/v1/bench/lock. An
// empty token never reaches the daemon.
func (c *Client) ReleaseBenchLock(ctx context.Context, token string) error {
	trimmed := strings.TrimSpace(token)
	if trimmed == "" {
		return errors.New("bench lock token is required")
	}
	path := api.BenchLockPath + "?token=" + url.QueryEscape(trimmed)
	return c.do(ctx, http.MethodDelete, path, nil, nil)
}
