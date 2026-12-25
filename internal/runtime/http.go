package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

// maxJSONBytes bounds how much of a JSON API response is decoded.
const maxJSONBytes = 8 << 20

// RetryPolicy bounds how often a request is retried and how long the client
// waits between attempts.
type RetryPolicy struct {
	MaxAttempts int
	BaseDelay   time.Duration
	MaxDelay    time.Duration
}

func (p RetryPolicy) withDefaults() RetryPolicy {
	if p.MaxAttempts <= 0 {
		p.MaxAttempts = 4
	}
	if p.BaseDelay <= 0 {
		p.BaseDelay = 250 * time.Millisecond
	}
	if p.MaxDelay <= 0 {
		p.MaxDelay = 5 * time.Second
	}
	if p.MaxDelay < p.BaseDelay {
		p.MaxDelay = p.BaseDelay
	}
	return p
}

// StatusError reports a non-2xx HTTP response.
type StatusError struct {
	URL        string
	StatusCode int
	Status     string
	Body       string
}

func (e *StatusError) Error() string {
	if e.Body != "" {
		return fmt.Sprintf("runtime: GET %s: unexpected status %s: %s", e.URL, e.Status, e.Body)
	}
	return fmt.Sprintf("runtime: GET %s: unexpected status %s", e.URL, e.Status)
}

// ChecksumError reports that a downloaded archive disagreed with the checksum
// the Adoptium API published.
type ChecksumError struct {
	URL      string
	Expected string
	Actual   string
}

func (e *ChecksumError) Error() string {
	return fmt.Sprintf("runtime: checksum mismatch for %s (sha256): expected %s, got %s", e.URL, e.Expected, e.Actual)
}

// get performs a GET request with retries for transient failures. The caller
// owns the response body.
func (m *Manager) get(ctx context.Context, rawURL string) (*http.Response, error) {
	policy := m.retry
	delay := policy.BaseDelay
	var lastErr error

	for attempt := 1; attempt <= policy.MaxAttempts; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			return nil, fmt.Errorf("runtime: build request for %s: %w", rawURL, err)
		}
		req.Header.Set("User-Agent", m.userAgent)
		req.Header.Set("Accept", "application/json, */*")

		resp, err := m.client.Do(req)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			lastErr = fmt.Errorf("runtime: GET %s: %w", rawURL, err)
			if attempt == policy.MaxAttempts {
				break
			}
			if err := sleepCtx(ctx, delay); err != nil {
				return nil, err
			}
			delay = nextDelay(delay, policy.MaxDelay)
			continue
		}

		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return resp, nil
		}

		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		_ = resp.Body.Close()
		lastErr = &StatusError{
			URL:        rawURL,
			StatusCode: resp.StatusCode,
			Status:     resp.Status,
			Body:       strings.TrimSpace(string(body)),
		}
		if !retryableStatus(resp.StatusCode) || attempt == policy.MaxAttempts {
			break
		}
		if err := sleepCtx(ctx, delay); err != nil {
			return nil, err
		}
		delay = nextDelay(delay, policy.MaxDelay)
	}

	if lastErr == nil {
		lastErr = fmt.Errorf("runtime: GET %s: no attempt was made", rawURL)
	}
	return nil, lastErr
}

func retryableStatus(code int) bool {
	switch {
	case code == http.StatusRequestTimeout, code == http.StatusTooManyRequests:
		return true
	case code >= 500:
		return true
	default:
		return false
	}
}

func nextDelay(current, max time.Duration) time.Duration {
	next := current * 2
	if next > max {
		next = max
	}
	return next
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (m *Manager) getJSON(ctx context.Context, rawURL string, out any) error {
	resp, err := m.get(ctx, rawURL)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxJSONBytes)).Decode(out); err != nil {
		return fmt.Errorf("runtime: decode %s: %w", rawURL, err)
	}
	return nil
}

func defaultHTTPClient() *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			Proxy: http.ProxyFromEnvironment,
			DialContext: (&net.Dialer{
				Timeout:   15 * time.Second,
				KeepAlive: 30 * time.Second,
			}).DialContext,
			TLSHandshakeTimeout:   15 * time.Second,
			ResponseHeaderTimeout: 30 * time.Second,
			ExpectContinueTimeout: 5 * time.Second,
			MaxIdleConns:          8,
			IdleConnTimeout:       90 * time.Second,
		},
	}
}
