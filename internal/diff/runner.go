package diff

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/smile-minecraft/mc-dev-serve/internal/scenario"
)

// Side names of the two servers of one diff run.
const (
	SideOracle = "oracle"
	SideTarget = "target"
)

// EnvBloodCraftBin overrides the BloodCraft CLI the diff engine drives.
const EnvBloodCraftBin = "BLOODCRAFT_BIN"

// DefaultBloodCraftBin is the CLI looked up on PATH when nothing else is set.
const DefaultBloodCraftBin = "bloodcraft"

// BotRequest is one phase of one scenario on one side. The engine drives both
// sides concurrently, so an oracle request and a target request only differ in
// their side, port and trace file.
type BotRequest struct {
	// Side is SideOracle or SideTarget.
	Side string
	// Host and Port address the server instance of this side.
	Host string
	Port int
	// Scenario is the scenario being replayed.
	Scenario *scenario.Scenario
	// Phase is the zero based index of this phase inside the scenario.
	Phase int
	// Steps are the bot actions of this phase, in order.
	Steps []scenario.Step
	// WaitFor is the state condition that ends the phase, when it has one.
	WaitFor *scenario.Step
	// Final marks the last phase of the scenario.
	Final bool
	// TracePath is the JSONL packet trace this side appends to.
	TracePath string
	// Timeout bounds one runner invocation.
	Timeout time.Duration
}

// BotResult reports what one runner invocation did.
type BotResult struct {
	Side       string  `json:"side"`
	TracePath  string  `json:"tracePath"`
	DurationMs float64 `json:"durationMs"`
	Output     string  `json:"output,omitempty"`
}

// BotRunner drives one BloodCraft client through a phase of a scenario. The
// engine only ever talks to this interface, so a test can replay traces
// without a Minecraft server.
type BotRunner interface {
	Run(ctx context.Context, req BotRequest) (BotResult, error)
}

// BloodCraftRunner runs the BloodCraft CLI. Every invocation connects one
// client to one server port, replays the steps of the phase and appends the
// packets it sees to the trace file, which is the only packet source the diff
// engine uses: no proxy sits between the client and the server.
type BloodCraftRunner struct {
	// Bin is the BloodCraft CLI to execute.
	Bin string
	// Args are extra arguments placed before the standard ones.
	Args []string
}

// NewBloodCraftRunner resolves the BloodCraft CLI from an explicit path, the
// BLOODCRAFT_BIN environment variable or the PATH lookup of "bloodcraft".
func NewBloodCraftRunner(bin string) *BloodCraftRunner {
	resolved := strings.TrimSpace(bin)
	if resolved == "" {
		resolved = strings.TrimSpace(os.Getenv(EnvBloodCraftBin))
	}
	if resolved == "" {
		resolved = DefaultBloodCraftBin
	}
	return &BloodCraftRunner{Bin: resolved}
}

// bloodcraftSteps is the document handed to the BloodCraft CLI for one phase.
type bloodcraftSteps struct {
	Scenario    string          `json:"scenario"`
	Side        string          `json:"side"`
	Phase       int             `json:"phase"`
	Final       bool            `json:"final"`
	Steps       []scenario.Step `json:"steps"`
	WaitFor     *scenario.Step  `json:"waitFor,omitempty"`
	TimeoutMs   int             `json:"timeoutMs"`
	PullbackKey string          `json:"pullbackKey,omitempty"`
}

// Run executes one phase against one server.
func (r *BloodCraftRunner) Run(ctx context.Context, req BotRequest) (BotResult, error) {
	if strings.TrimSpace(req.TracePath) == "" {
		return BotResult{}, errors.New("bloodcraft: a trace path is required")
	}
	if req.Scenario == nil {
		return BotResult{}, errors.New("bloodcraft: a scenario is required")
	}
	if req.Port <= 0 {
		return BotResult{}, fmt.Errorf("bloodcraft: invalid port %d", req.Port)
	}
	bin := strings.TrimSpace(r.Bin)
	if bin == "" {
		bin = NewBloodCraftRunner("").Bin
	}

	tracePath, err := filepath.Abs(req.TracePath)
	if err != nil {
		return BotResult{}, fmt.Errorf("bloodcraft: resolve trace path %s: %w", req.TracePath, err)
	}
	stepsPath := fmt.Sprintf("%s.phase%d.json", tracePath, req.Phase)
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	document := bloodcraftSteps{
		Scenario:  req.Scenario.Name,
		Side:      req.Side,
		Phase:     req.Phase,
		Final:     req.Final,
		Steps:     append([]scenario.Step{}, req.Steps...),
		WaitFor:   req.WaitFor,
		TimeoutMs: int(timeout / time.Millisecond),
	}
	encoded, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		return BotResult{}, fmt.Errorf("bloodcraft: encode steps: %w", err)
	}
	if err := os.WriteFile(stepsPath, append(encoded, '\n'), 0o644); err != nil {
		return BotResult{}, fmt.Errorf("bloodcraft: write steps %s: %w", stepsPath, err)
	}

	host := strings.TrimSpace(req.Host)
	if host == "" {
		host = "127.0.0.1"
	}
	args := append([]string{}, r.Args...)
	args = append(args,
		"run",
		"--host", host,
		"--port", strconv.Itoa(req.Port),
		"--trace-packets", tracePath,
		"--scenario", req.Scenario.Name,
		"--steps", stepsPath,
	)

	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, bin, args...)
	cmd.Dir = filepath.Dir(tracePath)
	start := time.Now()
	output, err := cmd.CombinedOutput()
	result := BotResult{
		Side:       req.Side,
		TracePath:  tracePath,
		DurationMs: float64(time.Since(start).Microseconds()) / 1000,
		Output:     strings.TrimSpace(string(output)),
	}
	if err != nil {
		return result, fmt.Errorf("bloodcraft %s: %w: %s", bin, err, result.Output)
	}
	return result, nil
}

// runBoth drives the oracle and the target side concurrently, so both clients
// see the same server ticks.
func runBoth(ctx context.Context, runner BotRunner, oracle, target BotRequest) (BotResult, BotResult, error) {
	var (
		wg                   sync.WaitGroup
		oracleResult         BotResult
		targetResult         BotResult
		oracleErr, targetErr error
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		oracleResult, oracleErr = runner.Run(ctx, oracle)
	}()
	go func() {
		defer wg.Done()
		targetResult, targetErr = runner.Run(ctx, target)
	}()
	wg.Wait()
	if oracleErr != nil {
		return oracleResult, targetResult, fmt.Errorf("oracle: %w", oracleErr)
	}
	if targetErr != nil {
		return oracleResult, targetResult, fmt.Errorf("target: %w", targetErr)
	}
	return oracleResult, targetResult, nil
}
