// Package client provides an HTTP client for the mc-dev-serve daemon.
package client

import (
	"bytes"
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

	// DefaultTimeout bounds one daemon request. Instance commands are bounded
	// by their own console timeout, which is far below this value.
	DefaultTimeout = 60 * time.Second
	// maxResponseBytes bounds a daemon response body. The diagnostic endpoints
	// already cap what they return, so the limit only guards against a broken
	// daemon flooding the client.
	maxResponseBytes = 8 << 20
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
	normalized, err := normalizeBaseURL(baseURL)
	if err != nil {
		return nil, err
	}
	return &Client{
		baseURL: normalized,
		http:    &http.Client{Timeout: DefaultTimeout},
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

// normalizeBaseURL validates the scheme and host of a daemon URL and drops the
// trailing slash, so every route is joined the same way.
func normalizeBaseURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("invalid daemon URL %q: %w", raw, err)
	}
	switch parsed.Scheme {
	case "http", "https":
	default:
		return "", fmt.Errorf("invalid daemon URL %q: scheme must be http or https", raw)
	}
	if parsed.Host == "" {
		return "", fmt.Errorf("invalid daemon URL %q: host is required", raw)
	}
	return strings.TrimRight(trimmed, "/"), nil
}

// BaseURL returns the resolved daemon base URL.
func (c *Client) BaseURL() string { return c.baseURL }

// do performs one daemon request and decodes the JSON response into out. A nil
// out discards the response body.
func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("encode daemon request: %w", err)
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reader)
	if err != nil {
		return fmt.Errorf("build daemon request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("connect to daemon %s: %w", c.baseURL, err)
	}
	defer func() { _ = resp.Body.Close() }()

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return fmt.Errorf("read daemon response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var apiErr api.ErrorResponse
		_ = json.Unmarshal(data, &apiErr)
		msg := apiErr.Message
		if msg == "" {
			msg = strings.TrimSpace(string(data))
		}
		if msg == "" {
			msg = http.StatusText(resp.StatusCode)
		}
		return &Error{StatusCode: resp.StatusCode, Code: apiErr.Code, Message: msg}
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("decode daemon response: %w", err)
	}
	return nil
}

// get fetches one daemon route.
func (c *Client) get(ctx context.Context, path string, out any) error {
	return c.do(ctx, http.MethodGet, path, nil, out)
}

// post sends one JSON body to a daemon route.
func (c *Client) post(ctx context.Context, path string, body, out any) error {
	return c.do(ctx, http.MethodPost, path, body, out)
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
