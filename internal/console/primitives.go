package console

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// The deterministic test primitives wrap the console commands a server needs
// to run a test on a fixed clock: freeze the tick loop, step it by an exact
// number of ticks, grant operator rights and place a player at exact
// coordinates.

// TickFreezeCommand freezes the tick loop of a running server.
func TickFreezeCommand() string { return "tick freeze" }

// TickUnfreezeCommand resumes a frozen tick loop.
func TickUnfreezeCommand() string { return "tick unfreeze" }

// TickStepCommand advances a frozen tick loop by a number of ticks.
func TickStepCommand(ticks int) string { return "tick step " + strconv.Itoa(ticks) }

// OpCommand grants operator rights to a player.
func OpCommand(player string) string { return "op " + strings.TrimSpace(player) }

// TeleportCommand moves a target to exact coordinates.
func TeleportCommand(target string, x, y, z float64) string {
	return fmt.Sprintf("tp %s %s %s %s", strings.TrimSpace(target), formatCoord(x), formatCoord(y), formatCoord(z))
}

// formatCoord renders a coordinate without trailing zeros, so 100 stays 100
// and 64.5 stays 64.5.
func formatCoord(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}

// Primitives issues the deterministic test primitives of one instance.
type Primitives struct {
	exec      Executor
	timeout   time.Duration
	transport Transport
}

// NewPrimitives builds the primitive helper on top of an executor. An empty
// transport lets the executor pick the transport of the core.
func NewPrimitives(exec Executor, timeout time.Duration, transport Transport) *Primitives {
	return &Primitives{exec: exec, timeout: timeout, transport: transport}
}

// TickFreeze freezes the tick loop so the world stops advancing.
func (p *Primitives) TickFreeze(ctx context.Context) (ExecResult, error) {
	return p.run(ctx, TickFreezeCommand())
}

// TickUnfreeze resumes a frozen tick loop.
func (p *Primitives) TickUnfreeze(ctx context.Context) (ExecResult, error) {
	return p.run(ctx, TickUnfreezeCommand())
}

// TickStep advances a frozen tick loop by a number of ticks.
func (p *Primitives) TickStep(ctx context.Context, ticks int) (ExecResult, error) {
	if ticks <= 0 {
		return ExecResult{}, fmt.Errorf("console: tick step needs a positive tick count, got %d", ticks)
	}
	return p.run(ctx, TickStepCommand(ticks))
}

// Op grants operator rights to a player.
func (p *Primitives) Op(ctx context.Context, player string) (ExecResult, error) {
	player = strings.TrimSpace(player)
	if player == "" {
		return ExecResult{}, errors.New("console: player name is required")
	}
	return p.run(ctx, OpCommand(player))
}

// Teleport moves a target to exact coordinates.
func (p *Primitives) Teleport(ctx context.Context, target string, x, y, z float64) (ExecResult, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return ExecResult{}, errors.New("console: teleport target is required")
	}
	return p.run(ctx, TeleportCommand(target, x, y, z))
}

// run delivers one primitive command through the wrapped executor.
func (p *Primitives) run(ctx context.Context, command string) (ExecResult, error) {
	if p.exec == nil {
		return ExecResult{}, errors.New("console: primitive runner has no executor")
	}
	return p.exec.Exec(ctx, ExecRequest{
		Command:   command,
		Transport: p.transport,
		Timeout:   p.timeout,
	})
}
