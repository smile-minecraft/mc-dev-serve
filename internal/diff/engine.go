package diff

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/smile-minecraft/mc-dev-serve/internal/scenario"
)

// DefaultCommandTimeout bounds one runner invocation that carries no timeout
// of its own.
const DefaultCommandTimeout = 30 * time.Second

// Commander runs one console command against one side of the diff. The CLI
// implements it on top of the daemon, so the engine never talks to a server
// socket itself.
type Commander interface {
	// Command runs one console command on the oracle or the target side.
	Command(ctx context.Context, side, command string) (string, error)
}

// Options configures one diff engine. The engine is reusable: a caller runs
// every scenario of a suite through the same engine so the traces and reports
// land in one directory.
type Options struct {
	// Oracle and Target describe the two servers to compare.
	Oracle Side
	Target Side
	// OutDir receives the traces and the JSON reports.
	OutDir string
	// Top caps the number of differences a report carries.
	Top int
	// Runner drives one BloodCraft client. It is required.
	Runner BotRunner
	// Commander runs the server commands of a scenario. It is required as
	// soon as a scenario carries a server_command or tick_step step.
	Commander Commander
	// Timeout bounds one runner invocation.
	Timeout time.Duration
}

// Engine replays one scenario on both servers and compares the result.
type Engine struct {
	opts Options
}

// New validates the options and builds one engine.
func New(opts Options) (*Engine, error) {
	if opts.Runner == nil {
		return nil, errors.New("diff: a bot runner is required")
	}
	if strings.TrimSpace(opts.OutDir) == "" {
		return nil, errors.New("diff: an output directory is required")
	}
	if opts.Oracle.Port <= 0 {
		return nil, fmt.Errorf("diff: invalid oracle port %d", opts.Oracle.Port)
	}
	if opts.Target.Port <= 0 {
		return nil, fmt.Errorf("diff: invalid target port %d", opts.Target.Port)
	}
	if opts.Oracle.Host == "" {
		opts.Oracle.Host = "127.0.0.1"
	}
	if opts.Target.Host == "" {
		opts.Target.Host = "127.0.0.1"
	}
	if opts.Top <= 0 {
		opts.Top = DefaultTop
	}
	if opts.Timeout <= 0 {
		opts.Timeout = DefaultCommandTimeout
	}
	return &Engine{opts: opts}, nil
}

// Options returns the options the engine runs with.
func (e *Engine) Options() Options { return e.opts }

// Run replays one scenario on both servers, writes the traces and the report
// and returns the report.
func (e *Engine) Run(ctx context.Context, sc *scenario.Scenario) (Report, error) {
	if sc == nil {
		return Report{}, errors.New("diff: scenario is required")
	}
	if err := sc.Validate(); err != nil {
		return Report{}, fmt.Errorf("diff: %w", err)
	}
	if err := os.MkdirAll(e.opts.OutDir, 0o755); err != nil {
		return Report{}, fmt.Errorf("diff: create output directory %s: %w", e.opts.OutDir, err)
	}
	slug := slugify(sc.Name)
	oracleTrace := filepath.Join(e.opts.OutDir, slug+"-oracle.jsonl")
	targetTrace := filepath.Join(e.opts.OutDir, slug+"-target.jsonl")
	reportPath := filepath.Join(e.opts.OutDir, slug+"-report.json")
	for _, path := range []string{oracleTrace, targetTrace} {
		if err := os.WriteFile(path, nil, 0o644); err != nil {
			return Report{}, fmt.Errorf("diff: prepare trace %s: %w", path, err)
		}
	}

	start := time.Now()
	report := Report{
		Scenario:        sc.Name,
		Oracle:          e.opts.Oracle,
		Target:          e.opts.Target,
		OracleTracePath: oracleTrace,
		TargetTracePath: targetTrace,
		ReportPath:      reportPath,
	}

	// The setup commands run on both servers before the first phase, so the
	// scenario starts from the same world on both sides.
	for _, command := range sc.SetupCommands {
		if err := e.commandBoth(ctx, command); err != nil {
			return Report{}, err
		}
	}

	conditionDiffs := []Diff{}
	phases := splitPhases(sc.Steps)
	for index, current := range phases {
		phaseDiffs, err := e.runPhase(ctx, sc, index, len(phases), current, oracleTrace, targetTrace)
		if err != nil {
			return Report{}, err
		}
		conditionDiffs = append(conditionDiffs, phaseDiffs...)
	}

	oracleSnapshot, err := ParseTraceFile(oracleTrace)
	if err != nil {
		return Report{}, err
	}
	targetSnapshot, err := ParseTraceFile(targetTrace)
	if err != nil {
		return Report{}, err
	}

	diffs, counts := Compare(oracleSnapshot, targetSnapshot, sc.Tolerance)
	assertions := assertionDiffs(sc.Assertions, oracleSnapshot, targetSnapshot)
	diffs = append(diffs, assertions...)
	diffs = append(diffs, conditionDiffs...)
	counts.Conditions = len(assertions) + len(conditionDiffs)
	counts.Total = counts.Blocks + counts.Entities + counts.Pullbacks + counts.Packets + counts.Conditions

	report.Counts = counts
	report.TopDiffs, report.Truncated = topDiffs(diffs, e.opts.Top)
	report.Passed = counts.Total == 0
	report.Verdict = VerdictPass
	if !report.Passed {
		report.Verdict = VerdictFail
	}
	report.Metrics = metricsOf(oracleSnapshot, targetSnapshot)
	report.DurationMs = float64(time.Since(start).Microseconds()) / 1000
	if report.TopDiffs == nil {
		report.TopDiffs = []Diff{}
	}
	fullReport := report
	if diffs == nil {
		fullReport.Diffs = []Diff{}
	} else {
		fullReport.Diffs = append([]Diff(nil), diffs...)
	}
	if err := WriteReport(reportPath, fullReport); err != nil {
		return Report{}, fmt.Errorf("diff: %w", err)
	}
	return report, nil
}

// phase is a run of steps that ends with an optional wait_for condition.
type phase struct {
	steps   []scenario.Step
	waitFor *scenario.Step
}

// splitPhases cuts the step list at every wait_for, because the engine has to
// let both servers converge before it continues with the next phase.
func splitPhases(steps []scenario.Step) []phase {
	phases := []phase{}
	current := phase{steps: []scenario.Step{}}
	for _, step := range steps {
		if step.Type == scenario.StepWaitFor {
			waitFor := step
			current.waitFor = &waitFor
			phases = append(phases, current)
			current = phase{steps: []scenario.Step{}}
			continue
		}
		current.steps = append(current.steps, step)
	}
	if len(current.steps) > 0 || current.waitFor != nil {
		phases = append(phases, current)
	}
	if len(phases) == 0 {
		phases = append(phases, phase{steps: []scenario.Step{}})
	}
	return phases
}

// phaseAction is one ordered step of a phase: either a console command or a
// batch of bot actions that share one runner invocation.
type phaseAction struct {
	command string
	steps   []scenario.Step
}

// runPhase executes one phase on both servers and waits for its condition.
func (e *Engine) runPhase(ctx context.Context, sc *scenario.Scenario, index, total int, current phase, oracleTrace, targetTrace string) ([]Diff, error) {
	actions := []phaseAction{}
	pending := []scenario.Step{}
	flush := func() {
		if len(pending) == 0 {
			return
		}
		actions = append(actions, phaseAction{steps: pending})
		pending = nil
	}
	for _, step := range current.steps {
		switch step.Type {
		case scenario.StepBotAction:
			pending = append(pending, step)
		case scenario.StepServerCommand:
			flush()
			actions = append(actions, phaseAction{command: step.Command})
		case scenario.StepTickStep:
			flush()
			actions = append(actions, phaseAction{command: tickStepCommand(step)})
		default:
			return nil, fmt.Errorf("diff: unsupported step type %q", step.Type)
		}
	}
	flush()

	lastBot := -1
	for i := range actions {
		if len(actions[i].steps) > 0 {
			lastBot = i
		}
	}

	for i, action := range actions {
		if action.command != "" {
			if err := e.commandBoth(ctx, action.command); err != nil {
				return nil, err
			}
			continue
		}
		oracleRequest := e.botRequest(SideOracle, sc, index, action.steps, oracleTrace)
		targetRequest := e.botRequest(SideTarget, sc, index, action.steps, targetTrace)
		if i == lastBot {
			oracleRequest.WaitFor = current.waitFor
			targetRequest.WaitFor = current.waitFor
			oracleRequest.Final = index == total-1
			targetRequest.Final = index == total-1
		}
		if _, _, err := runBoth(ctx, e.opts.Runner, oracleRequest, targetRequest); err != nil {
			return nil, fmt.Errorf("diff: scenario %s phase %d: %w", sc.Name, index+1, err)
		}
	}

	// A phase that waits for a condition without any bot action still needs
	// one runner call, because the runner is the side that watches the state
	// the condition talks about.
	if lastBot == -1 && current.waitFor != nil {
		oracleRequest := e.botRequest(SideOracle, sc, index, nil, oracleTrace)
		targetRequest := e.botRequest(SideTarget, sc, index, nil, targetTrace)
		oracleRequest.WaitFor, targetRequest.WaitFor = current.waitFor, current.waitFor
		oracleRequest.Final, targetRequest.Final = index == total-1, index == total-1
		if _, _, err := runBoth(ctx, e.opts.Runner, oracleRequest, targetRequest); err != nil {
			return nil, fmt.Errorf("diff: scenario %s phase %d: %w", sc.Name, index+1, err)
		}
	}

	if current.waitFor == nil {
		return nil, nil
	}
	return e.awaitCondition(ctx, sc, *current.waitFor, oracleTrace, targetTrace)
}

// botRequest builds one runner request for one side.
func (e *Engine) botRequest(side string, sc *scenario.Scenario, index int, steps []scenario.Step, tracePath string) BotRequest {
	server := e.opts.Oracle
	if side == SideTarget {
		server = e.opts.Target
	}
	return BotRequest{
		Side:      side,
		Host:      server.Host,
		Port:      server.Port,
		Scenario:  sc,
		Phase:     index,
		Steps:     steps,
		TracePath: tracePath,
		Timeout:   e.opts.Timeout,
	}
}

// awaitCondition polls both traces until the condition holds on both servers,
// so the next phase only starts once the two sides have converged.
func (e *Engine) awaitCondition(ctx context.Context, sc *scenario.Scenario, step scenario.Step, oracleTrace, targetTrace string) ([]Diff, error) {
	condition, err := scenario.ParseCondition(step.Condition)
	if err != nil {
		return nil, fmt.Errorf("diff: scenario %s: %w", sc.Name, err)
	}
	timeout := time.Duration(step.TimeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = scenario.DefaultTimeoutMs * time.Millisecond
	}
	poll := time.Duration(step.PollIntervalMs) * time.Millisecond
	if poll <= 0 {
		poll = scenario.DefaultPollIntervalMs * time.Millisecond
	}

	deadline := time.Now().Add(timeout)
	oracleOK, targetOK := false, false
	for {
		oracleOK = conditionHolds(condition, oracleTrace)
		targetOK = conditionHolds(condition, targetTrace)
		if oracleOK && targetOK {
			return nil, nil
		}
		if !time.Now().Before(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(poll):
		}
	}

	detail := &ConditionDiff{
		Source:          "wait_for",
		Condition:       step.Condition,
		Step:            step.Name,
		OracleSatisfied: oracleOK,
		TargetSatisfied: targetOK,
		Reason:          conditionReason(oracleOK, targetOK),
	}
	return []Diff{{
		Kind: DiffCondition,
		Summary: fmt.Sprintf("wait_for %q did not converge (%s): oracle %t, target %t",
			step.Condition, detail.Reason, oracleOK, targetOK),
		Condition: detail,
	}}, nil
}

// conditionHolds evaluates one condition against the trace of one side. A
// trace that is still being written reads as "not yet".
func conditionHolds(condition scenario.Condition, tracePath string) bool {
	snapshot, err := ParseTraceFile(tracePath)
	if err != nil {
		return false
	}
	return condition.Match(snapshot)
}

// commandBoth runs one console command on both servers.
func (e *Engine) commandBoth(ctx context.Context, command string) error {
	trimmed := strings.TrimSpace(command)
	if trimmed == "" {
		return errors.New("diff: console command is empty")
	}
	if e.opts.Commander == nil {
		return fmt.Errorf("diff: command %q needs a daemon connection", trimmed)
	}
	for _, side := range []string{SideOracle, SideTarget} {
		if _, err := e.opts.Commander.Command(ctx, side, trimmed); err != nil {
			return fmt.Errorf("diff: %s command %q: %w", side, trimmed, err)
		}
	}
	return nil
}

// tickStepCommand renders the console command of one tick_step.
func tickStepCommand(step scenario.Step) string {
	if command := strings.TrimSpace(step.Command); command != "" {
		return command
	}
	ticks := step.Ticks
	if ticks <= 0 {
		ticks = scenario.DefaultTickStep
	}
	return fmt.Sprintf("tick step %d", ticks)
}

// slugify turns a scenario name into a file name.
func slugify(name string) string {
	var builder strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			builder.WriteRune(r)
			lastDash = false
		case !lastDash:
			builder.WriteByte('-')
			lastDash = true
		}
	}
	slug := strings.Trim(builder.String(), "-")
	if slug == "" {
		return "scenario"
	}
	return slug
}
