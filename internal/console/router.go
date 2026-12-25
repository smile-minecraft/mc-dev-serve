package console

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// CorePumpkin is the non-JVM core with its own configuration layout and an
// MSMP control plane.
const CorePumpkin = "pumpkin"

// RouteOptions describes the transports available for one instance.
type RouteOptions struct {
	// Core is the core name of the instance; the pumpkin core prefers MSMP.
	Core string
	// Stdin is the fallback backend; required.
	Stdin Executor
	// RCON is the Source RCON backend; nil when RCON is not configured.
	RCON Executor
	// MSMP is the PumpkinMC MSMP backend; nil when MSMP is not configured.
	MSMP Executor
}

// Router picks the transport of one command. The caller may name a transport
// explicitly; "auto" walks the preference order of the core and falls back to
// stdin when the preferred backend fails.
type Router struct {
	backends  map[Transport]Executor
	preferred []Transport
}

// NewRouter builds the router of one instance.
func NewRouter(opts RouteOptions) (*Router, error) {
	if opts.Stdin == nil {
		return nil, errors.New("console: stdin backend is required")
	}
	backends := map[Transport]Executor{TransportStdin: opts.Stdin}
	if opts.RCON != nil {
		backends[TransportRcon] = opts.RCON
	}
	if opts.MSMP != nil {
		backends[TransportMSMP] = opts.MSMP
	}
	return &Router{backends: backends, preferred: CoreTransportOrder(opts.Core, backends)}, nil
}

// CoreTransportOrder returns the transports tried for a core, most preferred
// first. JVM cores prefer RCON and the pumpkin core prefers MSMP; stdin is
// always the last resort.
func CoreTransportOrder(core string, available map[Transport]Executor) []Transport {
	preferred := TransportRcon
	if IsPumpkinCore(core) {
		preferred = TransportMSMP
	}
	order := make([]Transport, 0, 2)
	if available[preferred] != nil {
		order = append(order, preferred)
	}
	if available[TransportStdin] != nil {
		order = append(order, TransportStdin)
	}
	return order
}

// IsPumpkinCore reports whether a core name is the non-JVM pumpkin core.
func IsPumpkinCore(core string) bool {
	switch strings.ToLower(strings.TrimSpace(core)) {
	case CorePumpkin, "pumpkinmc", "pumpkin-mc":
		return true
	}
	return false
}

// Preferred reports the transports this router tries for an automatic
// request, most preferred first.
func (r *Router) Preferred() []Transport {
	out := make([]Transport, len(r.preferred))
	copy(out, r.preferred)
	return out
}

// Available reports whether a transport has a backend on this router.
func (r *Router) Available(t Transport) bool {
	return r.backends[t] != nil
}

// Exec runs one command. An explicit transport is used as given; "auto" walks
// the preference order and falls back to the next backend when one fails.
func (r *Router) Exec(ctx context.Context, req ExecRequest) (ExecResult, error) {
	transport, err := NormalizeTransport(req.Transport)
	if err != nil {
		return ExecResult{}, err
	}
	cmd := NormalizeCommand(req.Command)
	if cmd == "" {
		return ExecResult{}, ErrEmptyCommand
	}

	if transport != TransportAuto {
		backend := r.backends[transport]
		if backend == nil {
			return ExecResult{}, fmt.Errorf("%w: %s", ErrUnsupported, transport)
		}
		return backend.Exec(ctx, ExecRequest{Command: cmd, Transport: transport, Timeout: req.Timeout})
	}

	var firstErr error
	for _, candidate := range r.preferred {
		backend := r.backends[candidate]
		if backend == nil {
			continue
		}
		res, execErr := backend.Exec(ctx, ExecRequest{Command: cmd, Transport: candidate, Timeout: req.Timeout})
		if execErr == nil {
			return res, nil
		}
		if firstErr == nil {
			firstErr = execErr
		}
		if errors.Is(execErr, ErrEmptyCommand) || ctx.Err() != nil {
			return res, execErr
		}
	}
	if firstErr == nil {
		return ExecResult{}, fmt.Errorf("%w: no console backend is available", ErrUnsupported)
	}
	return ExecResult{}, firstErr
}
