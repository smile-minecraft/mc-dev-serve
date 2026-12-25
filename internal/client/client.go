// Package client provides an HTTP client for the mc-dev-serve daemon.
package client

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/smile-minecraft/mc-dev-serve/internal/api"
)

const (
	DefaultURL = "http://127.0.0.1:7777"
	EnvURL     = "MC_DEV_SERVE_URL"
)

// Error represents a non-2xx response or a structured daemon error.
type Error struct {
	StatusCode int
	Code       string
	Message    string
}

func (e *Error) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("daemon error (%d, %s): %s", e.StatusCode, e.Code, e.Message)
	}
	return fmt.Sprintf("daemon error (%d): %s", e.StatusCode, e.Message)
}

// Client talks to one daemon instance.
type Client struct {
	baseURL string
	http    *http.Client
}

// New constructs a client from an explicit URL (or empty for the default/env).
func New(baseURL string) (*Client, error) {
	if baseURL == "" {
		baseURL = os.Getenv(EnvURL)
	}
	if baseURL == "" {
		baseURL = DefaultURL
	}
	if _, err := url.Parse(baseURL); err != nil {
		return nil, fmt.Errorf("invalid daemon URL %q: %w", baseURL, err)
	}
	return &Client{
		baseURL: strings.TrimRight(baseURL, "/"),
		http:    &http.Client{Timeout: 10 * time.Second},
	}, nil
}

// NewWithHTTPClient allows injecting a custom HTTP client (useful for tests).
func NewWithHTTPClient(baseURL string, httpClient *http.Client) (*Client, error) {
	c, err := New(baseURL)
	if err != nil {
		return nil, err
	}
	if httpClient != nil {
		c.http = httpClient
	}
	return c, nil
}

// BaseURL returns the resolved daemon base URL.
func (c *Client) BaseURL() string { return c.baseURL }

func (c *Client) get(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return fmt.Errorf("build daemon request: %w", err)
	}
	req.Header.Set("Accept", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("connect to daemon %s: %w", c.baseURL, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("read daemon response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		var apiErr api.ErrorResponse
		_ = json.Unmarshal(body, &apiErr)
		msg := apiErr.Message
		if msg == "" {
			msg = strings.TrimSpace(string(body))
		}
		if msg == "" {
			msg = http.StatusText(resp.StatusCode)
		}
		return &Error{StatusCode: resp.StatusCode, Code: apiErr.Code, Message: msg}
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("decode daemon response: %w", err)
	}
	return nil
}

// Health fetches GET /healthz.
func (c *Client) Health(ctx context.Context) (api.HealthResponse, error) {
	var resp api.HealthResponse
	err := c.get(ctx, api.HealthPath, &resp)
	return resp, err
}

// Info fetches GET /api/v1/info.
func (c *Client) Info(ctx context.Context) (api.InfoResponse, error) {
	var resp api.InfoResponse
	err := c.get(ctx, api.InfoPath, &resp)
	return resp, err
}
