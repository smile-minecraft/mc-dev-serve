package diff

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smile-minecraft/mc-dev-serve/internal/scenario"
)

// stubRunner records the requests of one side and writes the trace lines a
// Minecraft server would have produced.
type stubRunner struct {
	mu       sync.Mutex
	requests []BotRequest
	delay    time.Duration
	err      error
	override func(req BotRequest) []string
	// afterReturn runs in its own goroutine once Run has returned, which
	// simulates a client that keeps writing its trace while the engine polls.
	afterReturn func(req BotRequest)
	inFlight    int
	maxLoad     int
}

func (r *stubRunner) Run(ctx context.Context, req BotRequest) (BotResult, error) {
	r.mu.Lock()
	r.requests = append(r.requests, req)
	r.inFlight++
	if r.inFlight > r.maxLoad {
		r.maxLoad = r.inFlight
	}
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		r.inFlight--
		r.mu.Unlock()
	}()

	if r.err != nil {
		return BotResult{Side: req.Side, TracePath: req.TracePath}, r.err
	}
	lines := traceLines(req)
	if r.override != nil {
		lines = r.override(req)
	}
	if r.delay > 0 {
		select {
		case <-ctx.Done():
			return BotResult{Side: req.Side, TracePath: req.TracePath}, ctx.Err()
		case <-time.After(r.delay):
		}
	}
	file, err := os.OpenFile(req.TracePath, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o644)
	if err != nil {
		return BotResult{Side: req.Side, TracePath: req.TracePath}, err
	}
	defer file.Close()
	if _, err := file.WriteString(strings.Join(lines, "\n") + "\n"); err != nil {
		return BotResult{Side: req.Side, TracePath: req.TracePath}, err
	}
	if r.afterReturn != nil {
		go r.afterReturn(req)
	}
	return BotResult{Side: req.Side, TracePath: req.TracePath, DurationMs: 1}, nil
}

// requestsFor returns the requests of one side.
func (r *stubRunner) requestsFor(side string) []BotRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	selected := []BotRequest{}
	for _, request := range r.requests {
		if request.Side == side {
			selected = append(selected, request)
		}
	}
	return selected
}

// stubCommander records the console commands of one side.
type stubCommander struct {
	mu       sync.Mutex
	commands map[string][]string
	err      error
}

func newStubCommander() *stubCommander {
	return &stubCommander{commands: map[string][]string{}}
}

func (c *stubCommander) Command(_ context.Context, side, command string) (string, error) {
	if c.err != nil {
		return "", c.err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.commands[side] = append(c.commands[side], command)
	return "ok", nil
}

func (c *stubCommander) commandsFor(side string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string{}, c.commands[side]...)
}

// traceLines renders the trace a well behaved server would produce for one
// request: one packet per bot action, an event for the condition the phase
// waits for and, on the final phase, one event per assertion.
func traceLines(req BotRequest) []string {
	lines := []string{}
	tick := 0
	for _, step := range req.Steps {
		if step.Type != scenario.StepBotAction {
			continue
		}
		tick++
		lines = append(lines, actionLines(step, tick)...)
	}
	if req.WaitFor != nil {
		if condition, err := scenario.ParseCondition(req.WaitFor.Condition); err == nil {
			lines = append(lines, conditionLines(condition, tick+1)...)
		}
	}
	if req.Final && req.Scenario != nil {
		for _, assertion := range req.Scenario.Assertions {
			condition, err := scenario.ParseCondition(assertion.Condition)
			if err != nil {
				continue
			}
			lines = append(lines, conditionLines(condition, tick+2)...)
		}
	}
	return lines
}

// actionLines renders the packets one bot action produces.
func actionLines(step scenario.Step, tick int) []string {
	position := scenario.Vec3{}
	if step.Position != nil {
		position = *step.Position
	}
	switch step.Action {
	case scenario.ActionPlaceBlock:
		return []string{
			traceLine(scenario.DirectionC2S, "use_item_on", tick, map[string]any{"position": position}),
			traceLine(scenario.DirectionS2C, "block_update", tick, map[string]any{"position": position, "block": step.Block}),
		}
	case scenario.ActionBreakBlock:
		return []string{
			traceLine(scenario.DirectionC2S, "player_action", tick, map[string]any{"position": position}),
			traceLine(scenario.DirectionS2C, "block_update", tick, map[string]any{"position": position, "block": "minecraft:air"}),
		}
	case scenario.ActionInteract:
		return []string{
			traceLine(scenario.DirectionC2S, "use_item_on", tick, map[string]any{"position": position}),
			traceLine(scenario.DirectionS2C, "open_screen", tick, map[string]any{"target": step.Target}),
		}
	case scenario.ActionSelectSlot:
		return []string{
			traceLine(scenario.DirectionC2S, "set_carried_item", tick, map[string]any{"slot": step.Slot}),
		}
	case scenario.ActionMoveItem:
		return []string{
			traceLine(scenario.DirectionC2S, "click_window", tick, map[string]any{"slot": step.Slot}),
			traceLine(scenario.DirectionS2C, "set_slot", tick, map[string]any{"slot": step.Slot, "count": step.Count}),
		}
	case scenario.ActionLook:
		return []string{traceLine(scenario.DirectionC2S, "look", tick, nil)}
	case scenario.ActionSneak, scenario.ActionSprint, scenario.ActionJump:
		return []string{
			traceLine(scenario.DirectionC2S, "move_player", tick, map[string]any{"position": position}),
			traceLine(scenario.DirectionS2C, "player_position", tick, map[string]any{"position": position}),
		}
	default:
		return []string{
			traceLine(scenario.DirectionC2S, "move_player", tick, map[string]any{"position": position}),
			traceLine(scenario.DirectionS2C, "player_position", tick, map[string]any{"position": position}),
		}
	}
}

// conditionLines renders the events that satisfy one condition.
func conditionLines(condition scenario.Condition, tick int) []string {
	switch condition.Kind() {
	case scenario.ConditionBlock:
		block := condition.Block()
		if condition.Negate() {
			if block == "minecraft:air" {
				block = "minecraft:stone"
			} else {
				block = "minecraft:air"
			}
		}
		return []string{traceLine(scenario.DirectionS2C, "block_update", tick,
			map[string]any{"position": condition.Position(), "block": block})}
	case scenario.ConditionEntity:
		if condition.Operator() == "within" {
			return []string{traceLine(scenario.DirectionS2C, "entity_position", tick,
				map[string]any{"id": condition.EntityID(), "type": "minecraft:player", "position": condition.Position()})}
		}
		if condition.EntityExists() {
			return []string{traceLine(scenario.DirectionS2C, "entity_position", tick,
				map[string]any{"id": condition.EntityID(), "type": "minecraft:player", "position": scenario.Vec3{}})}
		}
		return nil
	case scenario.ConditionPullback:
		lines := []string{}
		for i := 0; i < numericTarget(condition); i++ {
			lines = append(lines, traceLine(scenario.DirectionS2C, "pullback", tick+i, map[string]any{"position": scenario.Vec3{}}))
		}
		return lines
	case scenario.ConditionPacket:
		direction, name := condition.Packet()
		lines := []string{}
		for i := 0; i < numericTarget(condition); i++ {
			lines = append(lines, traceLine(direction, name, tick+i, nil))
		}
		return lines
	case scenario.ConditionTicks:
		return []string{traceLine(scenario.DirectionS2C, "keep_alive", tick+condition.Value(), nil)}
	default:
		return nil
	}
}

// numericTarget is how many events satisfy a numeric condition.
func numericTarget(condition scenario.Condition) int {
	switch condition.Operator() {
	case "==", ">=":
		return condition.Value()
	case ">":
		return condition.Value() + 1
	default:
		return 0
	}
}

// traceLine encodes one trace record.
func traceLine(direction, packet string, tick int, payload map[string]any) string {
	record := PacketRecord{Direction: direction, Packet: packet, Tick: tick, Payload: payload}
	encoded, err := json.Marshal(record)
	if err != nil {
		return ""
	}
	return string(encoded)
}

// newTestEngine builds one engine over a temp directory.
func newTestEngine(t *testing.T, runner BotRunner, commander Commander) (*Engine, string) {
	t.Helper()
	dir := t.TempDir()
	engine, err := New(Options{
		Oracle:    Side{Instance: "paper-1", Core: "paper", Host: "127.0.0.1", Port: 25565},
		Target:    Side{Instance: "pumpkin-1", Core: "pumpkin", Host: "127.0.0.1", Port: 25566},
		OutDir:    dir,
		Top:       DefaultTop,
		Runner:    runner,
		Commander: commander,
		Timeout:   5 * time.Second,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return engine, dir
}

// speedUp shortens the wait_for timeouts of a scenario, so a test never sits
// through the production defaults.
func speedUp(sc *scenario.Scenario) *scenario.Scenario {
	for i := range sc.Steps {
		if sc.Steps[i].Type == scenario.StepWaitFor {
			sc.Steps[i].TimeoutMs = 200
			sc.Steps[i].PollIntervalMs = 10
		}
	}
	return sc
}

func TestEngineRunPassesBuiltinScenarios(t *testing.T) {
	for _, name := range scenario.ListBuiltins() {
		t.Run(name, func(t *testing.T) {
			builtin, err := scenario.Builtin(name)
			if err != nil {
				t.Fatalf("Builtin(%q): %v", name, err)
			}
			speedUp(builtin)
			runner := &stubRunner{}
			commander := newStubCommander()
			engine, dir := newTestEngine(t, runner, commander)

			report, err := engine.Run(context.Background(), builtin)
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if !report.Passed || report.Verdict != VerdictPass {
				t.Fatalf("report = %+v", report)
			}
			if report.Counts.Total != 0 || len(report.TopDiffs) != 0 {
				t.Fatalf("counts = %+v, top diffs = %v", report.Counts, report.TopDiffs)
			}
			if report.Scenario != name {
				t.Fatalf("scenario = %q", report.Scenario)
			}

			// Both sides ran the scenario and produced a trace.
			if len(runner.requestsFor(SideOracle)) == 0 || len(runner.requestsFor(SideTarget)) == 0 {
				t.Fatalf("runner requests: oracle %d, target %d",
					len(runner.requestsFor(SideOracle)), len(runner.requestsFor(SideTarget)))
			}
			for _, request := range runner.requestsFor(SideOracle) {
				if request.Port != 25565 {
					t.Fatalf("oracle request port = %d, want 25565", request.Port)
				}
			}
			for _, request := range runner.requestsFor(SideTarget) {
				if request.Port != 25566 {
					t.Fatalf("target request port = %d, want 25566", request.Port)
				}
			}

			// The setup commands and the tick steps reached both servers.
			if len(commander.commandsFor(SideOracle)) != len(commander.commandsFor(SideTarget)) {
				t.Fatalf("commands differ: oracle %v, target %v",
					commander.commandsFor(SideOracle), commander.commandsFor(SideTarget))
			}
			if len(commander.commandsFor(SideOracle)) == 0 {
				t.Fatal("no console command reached the servers")
			}

			// The report and both traces are on disk and readable.
			stored, err := ReadReport(report.ReportPath)
			if err != nil {
				t.Fatalf("ReadReport: %v", err)
			}
			if stored.Scenario != name || !stored.Passed || stored.Verdict != VerdictPass {
				t.Fatalf("stored report = %+v", stored)
			}
			for _, path := range []string{report.ReportPath, report.OracleTracePath, report.TargetTracePath} {
				if _, err := os.Stat(path); err != nil {
					t.Fatalf("stat %s: %v", path, err)
				}
				if filepath.Dir(path) != dir {
					t.Fatalf("%s is not inside %s", path, dir)
				}
			}
			if report.Metrics.OraclePackets == 0 || report.Metrics.TargetPackets == 0 {
				t.Fatalf("metrics = %+v", report.Metrics)
			}
			if report.DurationMs <= 0 {
				t.Fatalf("duration = %v", report.DurationMs)
			}
		})
	}
}

func TestEngineReportsInjectedDifferences(t *testing.T) {
	builtin, err := scenario.Builtin("block-place-break")
	if err != nil {
		t.Fatalf("Builtin: %v", err)
	}
	speedUp(builtin)
	runner := &stubRunner{}
	// The target never clears the broken block and reports one extra pullback.
	runner.override = func(req BotRequest) []string {
		lines := traceLines(req)
		if req.Side != SideTarget {
			return lines
		}
		adjusted := make([]string, 0, len(lines))
		for _, line := range lines {
			if strings.Contains(line, "minecraft:air") {
				line = strings.Replace(line, "minecraft:air", "minecraft:cobblestone", 1)
			}
			adjusted = append(adjusted, line)
		}
		adjusted = append(adjusted, traceLine(scenario.DirectionS2C, "pullback", 99, map[string]any{"position": scenario.Vec3{}}))
		return adjusted
	}

	engine, _ := newTestEngine(t, runner, newStubCommander())
	report, err := engine.Run(context.Background(), builtin)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if report.Passed || report.Verdict != VerdictFail {
		t.Fatalf("report = %+v, want a failure", report)
	}
	if report.Counts.Blocks == 0 || report.Counts.Pullbacks == 0 {
		t.Fatalf("counts = %+v", report.Counts)
	}
	kinds := map[string]bool{}
	for _, diff := range report.TopDiffs {
		kinds[diff.Kind] = true
	}
	if !kinds[DiffBlock] || !kinds[DiffPullback] {
		t.Fatalf("top diffs = %v", report.TopDiffs)
	}
}

func TestEngineTruncatesTopDiffs(t *testing.T) {
	builtin, err := scenario.Builtin("block-place-break")
	if err != nil {
		t.Fatalf("Builtin: %v", err)
	}
	speedUp(builtin)
	runner := &stubRunner{}
	runner.override = func(req BotRequest) []string {
		if req.Side != SideTarget {
			return traceLines(req)
		}
		lines := []string{}
		// Forty differing blocks against an oracle that reports none.
		for i := 0; i < 40; i++ {
			lines = append(lines, traceLine(scenario.DirectionS2C, "block_update", i+1,
				map[string]any{"position": scenario.Vec3{X: float64(i), Y: 64, Z: 0}, "block": "minecraft:stone"}))
		}
		lines = append(lines, traceLines(req)...)
		return lines
	}

	dir := t.TempDir()
	engine, err := New(Options{
		Oracle:    Side{Instance: "paper-1", Host: "127.0.0.1", Port: 25565},
		Target:    Side{Instance: "pumpkin-1", Host: "127.0.0.1", Port: 25566},
		OutDir:    dir,
		Top:       5,
		Runner:    runner,
		Commander: newStubCommander(),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	report, err := engine.Run(context.Background(), builtin)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(report.TopDiffs) != 5 {
		t.Fatalf("top diffs = %d, want 5", len(report.TopDiffs))
	}
	if !report.Truncated {
		t.Fatal("the report must be marked truncated")
	}
	if report.Counts.Total <= 5 {
		t.Fatalf("counts = %+v, want more than the top diffs", report.Counts)
	}
	stored, err := ReadReport(report.ReportPath)
	if err != nil {
		t.Fatalf("ReadReport: %v", err)
	}
	if stored.Counts.Total != report.Counts.Total || len(stored.TopDiffs) != 5 || !stored.Truncated {
		t.Fatalf("stored report = %+v", stored)
	}
}

// pollScenario is a minimal scenario whose wait_for condition is only met
// once the trace carries one block update.
func pollScenario(timeoutMs int) *scenario.Scenario {
	return &scenario.Scenario{
		Name: "wait-for-poll",
		Steps: []scenario.Step{
			{Type: scenario.StepBotAction, Action: scenario.ActionMove, Position: &scenario.Vec3{Y: 64}},
			{
				Type:           scenario.StepWaitFor,
				Condition:      "block 0,64,0 is minecraft:stone",
				TimeoutMs:      timeoutMs,
				PollIntervalMs: 10,
			},
		},
		Assertions: []scenario.Assertion{{Condition: "pullbacks == 0"}},
		Tolerance:  scenario.Tolerance{Position: 0.1},
	}
}

func TestEnginePollsUntilTheConditionConverges(t *testing.T) {
	runner := &stubRunner{override: func(BotRequest) []string { return nil }}
	// The trace only gains the block update once the client has written it,
	// which is what the polling loop has to wait for.
	runner.afterReturn = func(req BotRequest) {
		time.Sleep(50 * time.Millisecond)
		line := traceLine(scenario.DirectionS2C, "block_update", 1,
			map[string]any{"position": scenario.Vec3{Y: 64}, "block": "minecraft:stone"})
		file, err := os.OpenFile(req.TracePath, os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			return
		}
		defer file.Close()
		_, _ = file.WriteString(line + "\n")
	}

	engine, _ := newTestEngine(t, runner, newStubCommander())
	start := time.Now()
	report, err := engine.Run(context.Background(), pollScenario(2000))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !report.Passed {
		t.Fatalf("report = %+v", report)
	}
	if report.Counts.Conditions != 0 {
		t.Fatalf("counts = %+v, want no condition difference", report.Counts)
	}
	if elapsed := time.Since(start); elapsed < 50*time.Millisecond {
		t.Fatalf("elapsed = %s, want the engine to wait for the trace", elapsed)
	}
}

func TestEngineReportsUnconvergedCondition(t *testing.T) {
	runner := &stubRunner{override: func(BotRequest) []string { return nil }}
	engine, _ := newTestEngine(t, runner, newStubCommander())
	start := time.Now()
	report, err := engine.Run(context.Background(), pollScenario(60))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	elapsed := time.Since(start)
	if report.Passed {
		t.Fatalf("report = %+v, want a failure", report)
	}
	if report.Counts.Conditions != 1 {
		t.Fatalf("counts = %+v, want one condition difference", report.Counts)
	}
	if elapsed < 60*time.Millisecond {
		t.Fatalf("elapsed = %s, want the engine to poll until the timeout", elapsed)
	}
	found := false
	for _, diff := range report.TopDiffs {
		if diff.Kind == DiffCondition && diff.Condition != nil && diff.Condition.Reason == "both-unmet" {
			found = true
		}
	}
	if !found {
		t.Fatalf("top diffs = %v, want an unconverged wait_for", report.TopDiffs)
	}
}

func TestEngineReportsUnmetAssertion(t *testing.T) {
	builtin, err := scenario.Builtin("block-place-break")
	if err != nil {
		t.Fatalf("Builtin: %v", err)
	}
	speedUp(builtin)
	runner := &stubRunner{}
	runner.override = func(req BotRequest) []string {
		lines := traceLines(req)
		if req.Side != SideTarget {
			return lines
		}
		// The target never reports the grass block under the player.
		adjusted := []string{}
		for _, line := range lines {
			if strings.Contains(line, "grass_block") {
				continue
			}
			adjusted = append(adjusted, line)
		}
		return adjusted
	}
	engine, _ := newTestEngine(t, runner, newStubCommander())
	report, err := engine.Run(context.Background(), builtin)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if report.Passed {
		t.Fatalf("report = %+v, want a failure", report)
	}
	found := false
	for _, diff := range report.TopDiffs {
		if diff.Kind == DiffCondition && diff.Condition != nil &&
			diff.Condition.Source == "assertion" && diff.Condition.Reason == "target-unmet" {
			found = true
		}
	}
	if !found {
		t.Fatalf("top diffs = %v, want an unmet assertion", report.TopDiffs)
	}
}

func TestEngineDrivesBothSidesConcurrently(t *testing.T) {
	builtin, err := scenario.Builtin("block-place-break")
	if err != nil {
		t.Fatalf("Builtin: %v", err)
	}
	speedUp(builtin)
	runner := &stubRunner{delay: 40 * time.Millisecond}
	engine, _ := newTestEngine(t, runner, newStubCommander())
	if _, err := engine.Run(context.Background(), builtin); err != nil {
		t.Fatalf("Run: %v", err)
	}
	oracle := runner.requestsFor(SideOracle)
	target := runner.requestsFor(SideTarget)
	if len(oracle) == 0 || len(oracle) != len(target) {
		t.Fatalf("requests: oracle %d, target %d", len(oracle), len(target))
	}
	if runner.maxLoad < 2 {
		t.Fatalf("max concurrent runner calls = %d, want the two sides to overlap", runner.maxLoad)
	}
}

func TestEngineRequiresACommanderForServerCommands(t *testing.T) {
	builtin, err := scenario.Builtin("block-place-break")
	if err != nil {
		t.Fatalf("Builtin: %v", err)
	}
	speedUp(builtin)
	engine, _ := newTestEngine(t, &stubRunner{}, nil)
	_, err = engine.Run(context.Background(), builtin)
	if err == nil {
		t.Fatal("expected an error without a daemon connection")
	}
	if !strings.Contains(err.Error(), "needs a daemon connection") {
		t.Fatalf("error = %v", err)
	}
}

func TestEnginePropagatesRunnerFailure(t *testing.T) {
	builtin, err := scenario.Builtin("block-place-break")
	if err != nil {
		t.Fatalf("Builtin: %v", err)
	}
	speedUp(builtin)
	runner := &stubRunner{err: errors.New("bloodcraft exited with code 1")}
	engine, _ := newTestEngine(t, runner, newStubCommander())
	if _, err := engine.Run(context.Background(), builtin); err == nil {
		t.Fatal("expected the runner failure to surface")
	}
}

func TestEngineRejectsBadOptions(t *testing.T) {
	cases := map[string]Options{
		"no runner":     {OutDir: "x", Oracle: Side{Port: 1}, Target: Side{Port: 2}},
		"no output dir": {Runner: &stubRunner{}, Oracle: Side{Port: 1}, Target: Side{Port: 2}},
		"oracle port":   {Runner: &stubRunner{}, OutDir: "x", Target: Side{Port: 2}},
		"target port":   {Runner: &stubRunner{}, OutDir: "x", Oracle: Side{Port: 1}},
	}
	for name, options := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := New(options); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
	engine, err := New(Options{Runner: &stubRunner{}, OutDir: "x", Oracle: Side{Port: 1}, Target: Side{Port: 2}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if engine.Options().Top != DefaultTop || engine.Options().Oracle.Host != "127.0.0.1" {
		t.Fatalf("options = %+v", engine.Options())
	}
	if _, err := engine.Run(context.Background(), nil); err == nil {
		t.Fatal("expected an error for a nil scenario")
	}
}

func TestSplitPhases(t *testing.T) {
	steps := []scenario.Step{
		{Type: scenario.StepServerCommand, Command: "tick freeze"},
		{Type: scenario.StepBotAction, Action: scenario.ActionMove},
		{Type: scenario.StepWaitFor, Condition: "ticks >= 1"},
		{Type: scenario.StepTickStep, Ticks: 2},
	}
	phases := splitPhases(steps)
	if len(phases) != 2 {
		t.Fatalf("phases = %d, want 2", len(phases))
	}
	if len(phases[0].steps) != 2 || phases[0].waitFor == nil {
		t.Fatalf("phase 0 = %+v", phases[0])
	}
	if len(phases[1].steps) != 1 || phases[1].waitFor != nil {
		t.Fatalf("phase 1 = %+v", phases[1])
	}
	if phases := splitPhases(nil); len(phases) != 1 {
		t.Fatalf("an empty step list must still produce one phase, got %d", len(phases))
	}
}

func TestSlugify(t *testing.T) {
	cases := map[string]string{
		"movement-zero-pullback": "movement-zero-pullback",
		"  My Scenario  ":        "my-scenario",
		"a/b/c":                  "a-b-c",
		"":                       "scenario",
		"___":                    "scenario",
	}
	for input, want := range cases {
		if got := slugify(input); got != want {
			t.Fatalf("slugify(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestTickStepCommand(t *testing.T) {
	if got := tickStepCommand(scenario.Step{Ticks: 4}); got != "tick step 4" {
		t.Fatalf("command = %q", got)
	}
	if got := tickStepCommand(scenario.Step{Command: "custom"}); got != "custom" {
		t.Fatalf("command = %q", got)
	}
	if got := tickStepCommand(scenario.Step{}); got != "tick step 1" {
		t.Fatalf("command = %q", got)
	}
}

func TestNewBloodCraftRunnerResolution(t *testing.T) {
	t.Setenv(EnvBloodCraftBin, "")
	if got := NewBloodCraftRunner("").Bin; got != DefaultBloodCraftBin {
		t.Fatalf("bin = %q, want %q", got, DefaultBloodCraftBin)
	}
	if got := NewBloodCraftRunner("/opt/bloodcraft").Bin; got != "/opt/bloodcraft" {
		t.Fatalf("bin = %q", got)
	}
	t.Setenv(EnvBloodCraftBin, "/usr/local/bin/bloodcraft")
	if got := NewBloodCraftRunner("").Bin; got != "/usr/local/bin/bloodcraft" {
		t.Fatalf("bin = %q, want the environment value", got)
	}
}

func TestBloodCraftRunnerInvocation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stub CLI is a shell script")
	}
	dir := t.TempDir()
	argsPath := filepath.Join(dir, "args.txt")
	tracePath := filepath.Join(dir, "trace.jsonl")
	script := filepath.Join(dir, "bloodcraft")
	body := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$@" > %s
printf '%%s\n' '{"direction":"C2S","packet":"move_player","tick":1,"payload":{"position":[0,64,0]}}' > %s
`, argsPath, tracePath)
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatalf("write stub: %v", err)
	}

	builtin, err := scenario.Builtin("block-place-break")
	if err != nil {
		t.Fatalf("Builtin: %v", err)
	}
	speedUp(builtin)
	runner := NewBloodCraftRunner(script)
	result, err := runner.Run(context.Background(), BotRequest{
		Side:      SideTarget,
		Host:      "127.0.0.1",
		Port:      25566,
		Scenario:  builtin,
		Phase:     0,
		Steps:     []scenario.Step{{Type: scenario.StepBotAction, Action: scenario.ActionMove}},
		TracePath: tracePath,
		Timeout:   5 * time.Second,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.Side != SideTarget || result.TracePath != tracePath {
		t.Fatalf("result = %+v", result)
	}

	rawArgs, err := os.ReadFile(argsPath)
	if err != nil {
		t.Fatalf("read args: %v", err)
	}
	args := strings.Fields(string(rawArgs))
	for _, want := range []string{"run", "--host", "127.0.0.1", "--port", "25566", "--trace-packets", tracePath, "--scenario", "block-place-break"} {
		if !contains(args, want) {
			t.Fatalf("args %v do not contain %q", args, want)
		}
	}
	stepsPath := args[indexOf(args, "--steps")+1]
	encoded, err := os.ReadFile(stepsPath)
	if err != nil {
		t.Fatalf("read steps file %s: %v", stepsPath, err)
	}
	var document bloodcraftSteps
	if err := json.Unmarshal(encoded, &document); err != nil {
		t.Fatalf("decode steps: %v", err)
	}
	if document.Scenario != "block-place-break" || document.Side != SideTarget || len(document.Steps) != 1 {
		t.Fatalf("steps document = %+v", document)
	}
}

func TestBloodCraftRunnerRejectsBadRequests(t *testing.T) {
	runner := NewBloodCraftRunner("/nonexistent/bloodcraft")
	builtin, err := scenario.Builtin("block-place-break")
	if err != nil {
		t.Fatalf("Builtin: %v", err)
	}
	speedUp(builtin)
	if _, err := runner.Run(context.Background(), BotRequest{Scenario: builtin, Port: 1}); err == nil {
		t.Fatal("expected an error without a trace path")
	}
	if _, err := runner.Run(context.Background(), BotRequest{TracePath: filepath.Join(t.TempDir(), "t.jsonl"), Port: 1}); err == nil {
		t.Fatal("expected an error without a scenario")
	}
	if _, err := runner.Run(context.Background(), BotRequest{TracePath: filepath.Join(t.TempDir(), "t.jsonl"), Scenario: builtin}); err == nil {
		t.Fatal("expected an error without a port")
	}
	_, err = runner.Run(context.Background(), BotRequest{
		TracePath: filepath.Join(t.TempDir(), "t.jsonl"),
		Scenario:  builtin,
		Port:      25566,
	})
	if err == nil {
		t.Fatal("expected the missing binary to surface")
	}
}

func TestEnginePersistsCompleteDiffsWhileReturningCompactTopN(t *testing.T) {
	sc := &scenario.Scenario{
		Name: "many-diffs",
		Steps: []scenario.Step{
			{Type: scenario.StepBotAction, Action: "move", Position: &scenario.Vec3{X: 1, Y: 64, Z: 0}},
		},
	}
	runner := &stubRunner{
		override: func(req BotRequest) []string {
			out := traceLines(req)
			if req.Side == SideTarget {
				for i := 0; i < 6; i++ {
					out = append(out, traceLine(scenario.DirectionS2C, "block_update", i+1, map[string]any{
						"position": scenario.Vec3{X: float64(i), Y: 64, Z: 0},
						"block":    "minecraft:stone",
					}))
				}
			}
			return out
		},
	}
	dir := t.TempDir()
	engine, err := New(Options{
		Oracle:    Side{Instance: "paper-1", Core: "paper", Host: "127.0.0.1", Port: 25565},
		Target:    Side{Instance: "pumpkin-1", Core: "pumpkin", Host: "127.0.0.1", Port: 25566},
		OutDir:    dir,
		Top:       2,
		Runner:    runner,
		Commander: newStubCommander(),
		Timeout:   5 * time.Second,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	report, err := engine.Run(context.Background(), sc)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if report.Passed || !report.Truncated {
		t.Fatalf("expected truncated failing report, got passed=%v truncated=%v counts=%+v", report.Passed, report.Truncated, report.Counts)
	}
	if len(report.TopDiffs) != 2 {
		t.Fatalf("expected compact topDiffs len 2, got %d", len(report.TopDiffs))
	}
	if len(report.Diffs) != 0 {
		t.Fatalf("expected in-memory compact report to omit full diffs, got %d", len(report.Diffs))
	}
	stored, err := ReadReport(report.ReportPath)
	if err != nil {
		t.Fatalf("ReadReport: %v", err)
	}
	if len(stored.Diffs) != stored.Counts.Total || len(stored.Diffs) <= len(report.TopDiffs) {
		t.Fatalf("expected persisted report to contain all %d diffs, got %d", stored.Counts.Total, len(stored.Diffs))
	}
}

func TestBloodCraftRunnerResolvesRelativeTracePath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script stub requires POSIX sh")
	}
	tmp := t.TempDir()
	prev, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}
	if err := os.Chdir(tmp); err != nil {
		t.Fatalf("Chdir: %v", err)
	}
	t.Cleanup(func() { _ = os.Chdir(prev) })

	if err := os.MkdirAll("relout", 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	script := filepath.Join(tmp, "bloodcraft")
	body := `#!/bin/sh
trace=""
while [ $# -gt 0 ]; do
  if [ "$1" = "--trace-packets" ]; then
    trace="$2"
    shift 2
    continue
  fi
  shift
done
printf '%s\n' '{"direction":"C2S","packet":"move_player","tick":1,"payload":{"position":[0,64,0]}}' > "$trace"
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatalf("write stub: %v", err)
	}

	builtin, err := scenario.Builtin("block-place-break")
	if err != nil {
		t.Fatalf("Builtin: %v", err)
	}
	speedUp(builtin)

	runner := NewBloodCraftRunner(script)
	res, err := runner.Run(context.Background(), BotRequest{
		Side:      SideOracle,
		Host:      "127.0.0.1",
		Port:      25565,
		Scenario:  builtin,
		Phase:     0,
		Steps:     builtin.Steps[:1],
		TracePath: filepath.Join("relout", "oracle.jsonl"),
		Timeout:   5 * time.Second,
	})
	if err != nil {
		t.Fatalf("Run with relative trace path: %v", err)
	}
	if !filepath.IsAbs(res.TracePath) {
		t.Fatalf("expected absolute trace path, got %q", res.TracePath)
	}
	if _, err := os.Stat(res.TracePath); err != nil {
		t.Fatalf("expected trace file at %s: %v", res.TracePath, err)
	}
	if _, err := os.Stat(filepath.Join(tmp, "relout", "relout")); err == nil {
		t.Fatal("unexpected nested relout/relout directory created")
	}
}

// contains reports whether a list holds a value.
func contains(values []string, want string) bool {
	return indexOf(values, want) >= 0
}

// indexOf returns the position of a value or -1.
func indexOf(values []string, want string) int {
	for i, value := range values {
		if value == want {
			return i
		}
	}
	return -1
}
