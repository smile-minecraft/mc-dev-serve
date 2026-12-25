// Package console implements the unified control interface of a game server
// instance. One Executor abstraction delivers console commands over stdin,
// Source RCON or the PumpkinMC MSMP WebSocket control plane, and the
// deterministic test primitives (/tick freeze, /tick step, /op, /tp) are built
// on top of it.
//
// The package uses the standard library only so the daemon keeps building with
// CGO_ENABLED=0 and zero module dependencies.
package console

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Transport names one way of delivering a console command to a server.
type Transport string

const (
	// TransportAuto lets the router pick the transport of the core.
	TransportAuto Transport = "auto"
	// TransportStdin writes the command to the stdin of the server process.
	TransportStdin Transport = "stdin"
	// TransportRcon speaks the Source RCON protocol of the JVM cores.
	TransportRcon Transport = "rcon"
	// TransportMSMP speaks the PumpkinMC management protocol over WebSocket.
	TransportMSMP Transport = "msmp"
)

const (
	// DefaultTimeout bounds one console command that carries no timeout.
	DefaultTimeout = 5 * time.Second
	// MaxTimeout caps the timeout a caller may ask for.
	MaxTimeout = 5 * time.Minute
)

// Errors reported by the console backends.
var (
	// ErrEmptyCommand reports a request without a command.
	ErrEmptyCommand = errors.New("console: command is required")
	// ErrUnsupported reports a transport that is unknown or unavailable.
	ErrUnsupported = errors.New("console: transport is not supported")
	// ErrTimeout reports a command that outlived its timeout.
	ErrTimeout = errors.New("console: command timed out")
	// ErrAuthFailed reports a rejected RCON password or MSMP secret.
	ErrAuthFailed = errors.New("console: authentication failed")
	// ErrNotRunning reports a command for an instance that is not running.
	ErrNotRunning = errors.New("console: instance is not running")
)

// ExecRequest is one console command and how it should be delivered.
type ExecRequest struct {
	// Command is the console command, with or without a leading slash.
	Command string
	// Transport selects the backend; empty and "auto" walk the core order.
	Transport Transport
	// Timeout bounds the command; zero selects the backend default.
	Timeout time.Duration
}

// ExecResult is the outcome of one console command.
type ExecResult struct {
	Transport  string
	Command    string
	Output     string
	DurationMs float64
}

// Executor runs console commands against one server.
type Executor interface {
	Exec(ctx context.Context, req ExecRequest) (ExecResult, error)
}

// NormalizeTransport lowercases a transport name; empty means auto.
func NormalizeTransport(t Transport) (Transport, error) {
	switch Transport(strings.ToLower(strings.TrimSpace(string(t)))) {
	case "", TransportAuto:
		return TransportAuto, nil
	case TransportStdin:
		return TransportStdin, nil
	case TransportRcon:
		return TransportRcon, nil
	case TransportMSMP:
		return TransportMSMP, nil
	default:
		return "", fmt.Errorf("%w: %q", ErrUnsupported, string(t))
	}
}

// NormalizeTimeout returns the effective timeout of one command.
func NormalizeTimeout(d time.Duration) time.Duration {
	switch {
	case d <= 0:
		return DefaultTimeout
	case d > MaxTimeout:
		return MaxTimeout
	default:
		return d
	}
}

// ParseTimeout parses a timeout such as "5s" or "500ms". A bare number is read
// as seconds and an empty string selects the default.
func ParseTimeout(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return DefaultTimeout, nil
	}
	if seconds, err := strconv.ParseFloat(s, 64); err == nil {
		if seconds <= 0 {
			return 0, fmt.Errorf("console: timeout must be positive, got %q", s)
		}
		return NormalizeTimeout(time.Duration(seconds * float64(time.Second))), nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("console: invalid timeout %q: %w", s, err)
	}
	if d <= 0 {
		return 0, fmt.Errorf("console: timeout must be positive, got %q", s)
	}
	return NormalizeTimeout(d), nil
}

// NormalizeCommand trims a console command and drops a leading slash, because
// every backend delivers the bare command a server console expects.
func NormalizeCommand(cmd string) string {
	cmd = strings.TrimSpace(cmd)
	cmd = strings.TrimPrefix(cmd, "/")
	return strings.TrimSpace(cmd)
}

// millis converts a duration to fractional milliseconds.
func millis(d time.Duration) float64 {
	return float64(d) / float64(time.Millisecond)
}

// isTimeout reports whether err is a network timeout or a spent deadline.
func isTimeout(err error) bool {
	if err == nil {
		return false
	}
	var timeout interface{ Timeout() bool }
	if errors.As(err, &timeout) && timeout.Timeout() {
		return true
	}
	return errors.Is(err, context.DeadlineExceeded)
}
