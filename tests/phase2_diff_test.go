package tests

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/smile-minecraft/mc-dev-serve/internal/api"
	"github.com/smile-minecraft/mc-dev-serve/internal/cli"
	"github.com/smile-minecraft/mc-dev-serve/internal/diff"
	"github.com/smile-minecraft/mc-dev-serve/internal/mcp"
	"github.com/smile-minecraft/mc-dev-serve/internal/scenario"
)

// The stub BloodCraft CLI is the test binary re-entered as a child process, so
// the diff engine drives a real executable without a game client installed.
const (
	bloodcraftHelperEnv = "MC_DEV_SERVE_TESTS_BLOODCRAFT"
	bloodcraftFaultEnv  = "MC_DEV_SERVE_TESTS_BLOODCRAFT_FAULT"
)

// Faults the stub BloodCraft CLI injects into the target trace.
const (
	faultBlock    = "block"
	faultEntity   = "entity"
	faultPullback = "pullback"
	faultPacket   = "packet"
	faultFlood    = "flood"
)

// floodBlocks is how many extra block states the flood fault reports.
const floodBlocks = 12

// TestHelperBloodCraftProcess acts as the BloodCraft CLI of the diff tests.
func TestHelperBloodCraftProcess(t *testing.T) {
	if os.Getenv(bloodcraftHelperEnv) != "1" {
		return
	}
	os.Exit(runStubBloodCraft())
}

// stubBloodCraftRequest is the phase document the diff engine hands to the CLI.
type stubBloodCraftRequest struct {
	Scenario string          `json:"scenario"`
	Side     string          `json:"side"`
	Phase    int             `json:"phase"`
	Final    bool            `json:"final"`
	Steps    []scenario.Step `json:"steps"`
	WaitFor  *scenario.Step  `json:"waitFor,omitempty"`
}

// stubTraceRecord is one JSONL trace line.
type stubTraceRecord struct {
	Direction string         `json:"direction"`
	Packet    string         `json:"packet"`
	Tick      int            `json:"tick"`
	Payload   map[string]any `json:"payload,omitempty"`
}

// runStubBloodCraft replays one phase into the trace file the engine watches.
func runStubBloodCraft() int {
	values := stubBloodCraftFlags(os.Args)
	tracePath := values["--trace-packets"]
	stepsPath := values["--steps"]
	if tracePath == "" || stepsPath == "" {
		fmt.Println("stub bloodcraft: --trace-packets and --steps are required")
		return 2
	}
	port, err := strconv.Atoi(values["--port"])
	if err != nil || port <= 0 {
		fmt.Println("stub bloodcraft: invalid port", values["--port"])
		return 2
	}
	encoded, err := os.ReadFile(stepsPath)
	if err != nil {
		fmt.Println("stub bloodcraft: read steps:", err)
		return 1
	}
	var request stubBloodCraftRequest
	if err := json.Unmarshal(encoded, &request); err != nil {
		fmt.Println("stub bloodcraft: decode steps:", err)
		return 1
	}

	lines := stubTraceLines(request)
	if fault := strings.TrimSpace(os.Getenv(bloodcraftFaultEnv)); fault != "" && request.Side == diff.SideTarget {
		lines = injectStubFault(lines, fault)
	}
	file, err := os.OpenFile(tracePath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		fmt.Println("stub bloodcraft: open trace:", err)
		return 1
	}
	defer file.Close()
	for _, line := range lines {
		if _, err := file.WriteString(line + "\n"); err != nil {
			fmt.Println("stub bloodcraft: write trace:", err)
			return 1
		}
	}
	fmt.Printf("stub bloodcraft: port=%d side=%s phase=%d lines=%d\n",
		port, request.Side, request.Phase, len(lines))
	return 0
}

// stubBloodCraftFlags reads the --flag value pairs that follow the "--"
// separator, so the flags never collide with the test binary flags.
func stubBloodCraftFlags(args []string) map[string]string {
	for i, arg := range args {
		if arg == "--" {
			args = args[i+1:]
			break
		}
	}
	values := map[string]string{}
	for i := 0; i < len(args)-1; i++ {
		if strings.HasPrefix(args[i], "--") {
			values[args[i]] = args[i+1]
			i++
		}
	}
	return values
}

// stubTraceLines renders the trace a well behaved client records for one
// phase: the packets of every bot action, the event the wait_for condition
// waits for and, on the final phase, the events of the scenario assertions.
func stubTraceLines(request stubBloodCraftRequest) []string {
	lines := []string{}
	tick := 0
	for _, step := range request.Steps {
		if step.Type != scenario.StepBotAction {
			continue
		}
		tick++
		lines = append(lines, stubActionLines(step, tick)...)
	}
	if request.WaitFor != nil {
		if condition, err := scenario.ParseCondition(request.WaitFor.Condition); err == nil {
			lines = append(lines, stubConditionLines(condition, tick+1)...)
		}
	}
	if request.Final && request.Scenario != "" {
		if builtin, err := scenario.Builtin(request.Scenario); err == nil {
			for _, assertion := range builtin.Assertions {
				condition, err := scenario.ParseCondition(assertion.Condition)
				if err != nil {
					continue
				}
				lines = append(lines, stubConditionLines(condition, tick+2)...)
			}
		}
	}
	return lines
}

// stubActionLines renders the packets one bot action produces.
func stubActionLines(step scenario.Step, tick int) []string {
	position := scenario.Vec3{}
	if step.Position != nil {
		position = *step.Position
	}
	switch step.Action {
	case scenario.ActionPlaceBlock:
		return []string{
			stubTraceLine(scenario.DirectionC2S, "use_item_on", tick, map[string]any{"position": position}),
			stubTraceLine(scenario.DirectionS2C, "block_update", tick, map[string]any{"position": position, "block": step.Block}),
		}
	case scenario.ActionBreakBlock:
		return []string{
			stubTraceLine(scenario.DirectionC2S, "player_action", tick, map[string]any{"position": position}),
			stubTraceLine(scenario.DirectionS2C, "block_update", tick, map[string]any{"position": position, "block": "minecraft:air"}),
		}
	case scenario.ActionInteract:
		return []string{
			stubTraceLine(scenario.DirectionC2S, "use_item_on", tick, map[string]any{"position": position}),
			stubTraceLine(scenario.DirectionS2C, "open_screen", tick, map[string]any{"target": step.Target}),
		}
	case scenario.ActionSelectSlot:
		return []string{
			stubTraceLine(scenario.DirectionC2S, "set_carried_item", tick, map[string]any{"slot": step.Slot}),
		}
	case scenario.ActionMoveItem:
		return []string{
			stubTraceLine(scenario.DirectionC2S, "click_window", tick, map[string]any{"slot": step.Slot}),
			stubTraceLine(scenario.DirectionS2C, "set_slot", tick, map[string]any{"slot": step.Slot, "count": step.Count}),
		}
	case scenario.ActionLook:
		return []string{stubTraceLine(scenario.DirectionC2S, "look", tick, nil)}
	default:
		return []string{
			stubTraceLine(scenario.DirectionC2S, "move_player", tick, map[string]any{"position": position}),
			stubTraceLine(scenario.DirectionS2C, "player_position", tick, map[string]any{"position": position}),
		}
	}
}

// stubConditionLines renders the events that satisfy one condition.
func stubConditionLines(condition scenario.Condition, tick int) []string {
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
		return []string{stubTraceLine(scenario.DirectionS2C, "block_update", tick,
			map[string]any{"position": condition.Position(), "block": block})}
	case scenario.ConditionEntity:
		if condition.Operator() == "within" {
			return []string{stubTraceLine(scenario.DirectionS2C, "entity_position", tick,
				map[string]any{"id": condition.EntityID(), "type": "minecraft:player", "position": condition.Position()})}
		}
		if condition.EntityExists() {
			return []string{stubTraceLine(scenario.DirectionS2C, "entity_position", tick,
				map[string]any{"id": condition.EntityID(), "type": "minecraft:player", "position": scenario.Vec3{}})}
		}
		return nil
	case scenario.ConditionPullback:
		lines := []string{}
		for i := 0; i < stubNumericTarget(condition); i++ {
			lines = append(lines, stubTraceLine(scenario.DirectionS2C, "pullback", tick+i,
				map[string]any{"position": scenario.Vec3{}}))
		}
		return lines
	case scenario.ConditionPacket:
		direction, name := condition.Packet()
		lines := []string{}
		for i := 0; i < stubNumericTarget(condition); i++ {
			lines = append(lines, stubTraceLine(direction, name, tick+i, nil))
		}
		return lines
	case scenario.ConditionTicks:
		return []string{stubTraceLine(scenario.DirectionS2C, "keep_alive", tick+condition.Value(), nil)}
	default:
		return nil
	}
}

// stubNumericTarget is how many events satisfy a numeric condition.
func stubNumericTarget(condition scenario.Condition) int {
	switch condition.Operator() {
	case "==", ">=":
		return condition.Value()
	case ">":
		return condition.Value() + 1
	default:
		return 0
	}
}

// stubTraceLine encodes one trace record.
func stubTraceLine(direction, packet string, tick int, payload map[string]any) string {
	record := stubTraceRecord{Direction: direction, Packet: packet, Tick: tick, Payload: payload}
	encoded, err := json.Marshal(record)
	if err != nil {
		return ""
	}
	return string(encoded)
}

// injectStubFault makes the target trace disagree with the oracle the way a
// parity bug would.
func injectStubFault(lines []string, fault string) []string {
	switch fault {
	case faultBlock:
		adjusted := make([]string, 0, len(lines))
		for _, line := range lines {
			var record stubTraceRecord
			if err := json.Unmarshal([]byte(line), &record); err == nil && record.Packet == "block_update" {
				if _, ok := record.Payload["block"]; ok {
					record.Payload["block"] = "minecraft:cobblestone"
					if encoded, err := json.Marshal(record); err == nil {
						line = string(encoded)
					}
				}
			}
			adjusted = append(adjusted, line)
		}
		return adjusted
	case faultEntity:
		adjusted := make([]string, 0, len(lines))
		for _, line := range lines {
			var record struct {
				Direction string `json:"direction"`
				Packet    string `json:"packet"`
				Tick      int    `json:"tick"`
				Payload   struct {
					ID       string        `json:"id"`
					Type     string        `json:"type"`
					Position scenario.Vec3 `json:"position"`
				} `json:"payload"`
			}
			if err := json.Unmarshal([]byte(line), &record); err == nil && record.Packet == "entity_position" {
				record.Payload.Position.X += 1
				if encoded, err := json.Marshal(record); err == nil {
					line = string(encoded)
				}
			}
			adjusted = append(adjusted, line)
		}
		return adjusted
	case faultPullback:
		return append(lines, stubTraceLine(scenario.DirectionS2C, "pullback", 999,
			map[string]any{"position": scenario.Vec3{}}))
	case faultPacket:
		return append(lines, stubTraceLine(scenario.DirectionS2C, "keep_alive", 999, nil))
	case faultFlood:
		flooded := append([]string{}, lines...)
		for i := 0; i < floodBlocks; i++ {
			flooded = append(flooded, stubTraceLine(scenario.DirectionS2C, "block_update", 900+i,
				map[string]any{"position": scenario.Vec3{X: float64(100 + i), Y: 64, Z: 0}, "block": "minecraft:stone"}))
		}
		return flooded
	default:
		return lines
	}
}

// writeStubBloodCraft writes the shell script that re-enters the test binary
// as the BloodCraft CLI.
func writeStubBloodCraft(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the stub BloodCraft CLI is a shell script")
	}
	path := filepath.Join(t.TempDir(), "bloodcraft")
	body := strings.Join([]string{
		"#!/bin/sh",
		"export " + bloodcraftHelperEnv + "=1",
		fmt.Sprintf("exec %q -test.run=TestHelperBloodCraftProcess -- \"$@\"", os.Args[0]),
		"",
	}, "\n")
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatalf("write stub bloodcraft: %v", err)
	}
	return path
}

// diffFixture is one daemon with an oracle and a target instance plus the stub
// BloodCraft CLI the diff engine drives.
type diffFixture struct {
	daemon *testDaemon
	ops    *cli.Ops
	script string
}

// newDiffFixture boots one daemon with a paper oracle and a pumpkin target on
// two different ports.
func newDiffFixture(t *testing.T) *diffFixture {
	t.Helper()
	daemon := startTestDaemon(t)
	ops := cli.NewOps(daemon.Client)
	ctx := context.Background()
	oracle, err := ops.Start(ctx, cli.StartParams{ID: "paper-1", Core: "paper", MemoryMB: 1024, CPUs: 2, Seed: "1234"})
	if err != nil {
		t.Fatalf("start oracle: %v", err)
	}
	target, err := ops.Start(ctx, cli.StartParams{ID: "pumpkin-1", Core: "pumpkin", MemoryMB: 512, CPUs: 1})
	if err != nil {
		t.Fatalf("start target: %v", err)
	}
	if oracle.Instance.Port <= 0 || target.Instance.Port <= 0 {
		t.Fatalf("ports = %d and %d, want two provisioned ports", oracle.Instance.Port, target.Instance.Port)
	}
	if oracle.Instance.Port == target.Instance.Port {
		t.Fatalf("oracle and target share port %d", oracle.Instance.Port)
	}
	if oracle.Instance.State != api.InstanceStateRunning || target.Instance.State != api.InstanceStateRunning {
		t.Fatalf("states = %s and %s, want both running", oracle.Instance.State, target.Instance.State)
	}
	return &diffFixture{daemon: daemon, ops: ops, script: writeStubBloodCraft(t)}
}

// runDiff runs one scenario through the shared Ops entry point.
func (f *diffFixture) runDiff(t *testing.T, params cli.DiffParams) cli.DiffResult {
	t.Helper()
	if params.Oracle == "" {
		params.Oracle = "paper-1"
	}
	if params.Target == "" {
		params.Target = "pumpkin-1"
	}
	if params.Out == "" {
		params.Out = t.TempDir()
	}
	params.BloodCraftBin = f.script
	result, err := f.ops.Diff(context.Background(), params)
	if err != nil {
		t.Fatalf("diff %s: %v", params.Scenario, err)
	}
	return result
}

// TestPhase2DiffBuiltinScenariosPass replays every builtin parity scenario on
// one daemon with an oracle and a target on different ports.
func TestPhase2DiffBuiltinScenariosPass(t *testing.T) {
	fixture := newDiffFixture(t)
	t.Setenv(bloodcraftFaultEnv, "")

	names := scenario.ListBuiltins()
	if len(names) < 5 {
		t.Fatalf("builtin scenarios = %v, want at least five", names)
	}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			result := fixture.runDiff(t, cli.DiffParams{Scenario: name, Top: 5})
			if !result.Passed || result.Verdict != diff.VerdictPass {
				t.Fatalf("diff %s = %+v, want a pass", name, result)
			}
			if result.Counts.Total != 0 || len(result.TopDiffs) != 0 || result.Truncated {
				t.Fatalf("diff %s reported differences: %+v", name, result)
			}
			if result.DurationMs <= 0 {
				t.Fatalf("diff %s duration = %v", name, result.DurationMs)
			}
			if result.Metrics.OraclePackets == 0 || result.Metrics.TargetPackets == 0 {
				t.Fatalf("diff %s metrics = %+v, want packets on both sides", name, result.Metrics)
			}
			if result.Oracle.Port == result.Target.Port || result.Oracle.Instance != "paper-1" || result.Target.Instance != "pumpkin-1" {
				t.Fatalf("diff %s sides = %+v vs %+v", name, result.Oracle, result.Target)
			}

			// The complete report and both traces are on disk and readable.
			stored, err := diff.ReadReport(result.ReportPath)
			if err != nil {
				t.Fatalf("read report %s: %v", result.ReportPath, err)
			}
			if stored.Scenario != name || !stored.Passed || stored.Verdict != diff.VerdictPass {
				t.Fatalf("stored report = %+v", stored)
			}
			if stored.Counts.Total != 0 || stored.OracleTracePath != result.OracleTracePath {
				t.Fatalf("stored report = %+v", stored)
			}
			for _, path := range []string{result.ReportPath, result.OracleTracePath, result.TargetTracePath} {
				info, err := os.Stat(path)
				if err != nil {
					t.Fatalf("stat %s: %v", path, err)
				}
				if info.Size() == 0 {
					t.Fatalf("%s is empty", path)
				}
			}
		})
	}
}

// TestPhase2DiffDetectsInjectedDifferences checks that a block, entity,
// pullback or packet difference on the target fails the scenario.
func TestPhase2DiffDetectsInjectedDifferences(t *testing.T) {
	fixture := newDiffFixture(t)
	// The probe scenario is loaded from a file, so the fault cases also cover
	// the file path a scenario author writes.
	probe := writeFaultProbe(t)
	cases := []struct {
		name     string
		scenario string
		fault    string
		count    func(cli.DiffResult) int
	}{
		{"block state", probe, faultBlock, func(r cli.DiffResult) int { return r.Counts.Blocks }},
		{"entity position", probe, faultEntity, func(r cli.DiffResult) int { return r.Counts.Entities }},
		{"pullback count", probe, faultPullback, func(r cli.DiffResult) int { return r.Counts.Pullbacks }},
		{"packet stream", probe, faultPacket, func(r cli.DiffResult) int { return r.Counts.Packets }},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Setenv(bloodcraftFaultEnv, testCase.fault)
			result := fixture.runDiff(t, cli.DiffParams{Scenario: testCase.scenario, Top: 10})
			if result.Passed || result.Verdict != diff.VerdictFail {
				t.Fatalf("diff = %+v, want a failure", result)
			}
			if result.Counts.Total == 0 || len(result.TopDiffs) == 0 {
				t.Fatalf("diff reported no differences: %+v", result)
			}
			if got := testCase.count(result); got == 0 {
				t.Fatalf("counts = %+v, want a %s difference", result.Counts, testCase.name)
			}
			stored, err := diff.ReadReport(result.ReportPath)
			if err != nil {
				t.Fatalf("read report: %v", err)
			}
			if stored.Passed || stored.Counts.Total != result.Counts.Total || len(stored.TopDiffs) != len(result.TopDiffs) {
				t.Fatalf("stored report = %+v, want it to match %+v", stored, result)
			}
		})
	}
}

// writeFaultProbe writes a scenario file with short wait_for timeouts, so a
// fault case fails fast instead of waiting for the default timeout.
func writeFaultProbe(t *testing.T) string {
	t.Helper()
	document := strings.Join([]string{
		"name: fault-probe",
		"description: Minimal scenario used to probe injected parity differences.",
		"steps:",
		"  - type: server_command",
		"    command: tick freeze",
		"  - type: bot_action",
		"    action: move",
		"    position: [0, 64, 0]",
		"  - type: bot_action",
		"    action: place_block",
		"    position: [0, 64, 0]",
		"    block: minecraft:stone",
		"  - type: wait_for",
		"    name: the block shows up",
		"    condition: block 0,64,0 is minecraft:stone",
		"    timeoutMs: 300",
		"    pollIntervalMs: 20",
		"  - type: wait_for",
		"    name: the player stands still",
		"    condition: entity @player within 0.5 of 0,64,0",
		"    timeoutMs: 300",
		"    pollIntervalMs: 20",
		"assertions:",
		"  - condition: block 0,64,0 is minecraft:stone",
		"  - condition: entity @player within 0.5 of 0,64,0",
		"  - condition: pullbacks == 0",
		"  - condition: packet C2S move_player >= 1",
		"tolerance:",
		"  position: 0.1",
		"",
	}, "\n")
	path := filepath.Join(t.TempDir(), "fault-probe.yaml")
	if err := os.WriteFile(path, []byte(document), 0o644); err != nil {
		t.Fatalf("write fault probe scenario: %v", err)
	}
	return path
}

// TestPhase2DiffTopNAndFullReport checks that the compact result is capped
// while the stored report keeps every count.
func TestPhase2DiffTopNAndFullReport(t *testing.T) {
	fixture := newDiffFixture(t)
	t.Setenv(bloodcraftFaultEnv, faultFlood)
	const top = 3
	result := fixture.runDiff(t, cli.DiffParams{Scenario: "block-place-break", Top: top})
	if result.Passed || result.Verdict != diff.VerdictFail {
		t.Fatalf("diff = %+v, want a failure", result)
	}
	if len(result.TopDiffs) != top {
		t.Fatalf("top diffs = %d, want %d", len(result.TopDiffs), top)
	}
	if !result.Truncated {
		t.Fatal("the compact result must be marked truncated")
	}
	if result.Counts.Total <= top || result.Counts.Blocks < floodBlocks {
		t.Fatalf("counts = %+v, want more than the top %d differences", result.Counts, top)
	}
	stored, err := diff.ReadReport(result.ReportPath)
	if err != nil {
		t.Fatalf("read report: %v", err)
	}
	if stored.Counts.Total != result.Counts.Total || stored.Counts.Blocks != result.Counts.Blocks {
		t.Fatalf("stored counts = %+v, want %+v", stored.Counts, result.Counts)
	}
	if len(stored.TopDiffs) != top || !stored.Truncated {
		t.Fatalf("stored top diffs = %d, truncated = %t", len(stored.TopDiffs), stored.Truncated)
	}
}

// TestPhase2DiffCLIAndMCPAgree checks that the CLI JSON output and the MCP
// dev_serve_diff tool return the same structured result.
func TestPhase2DiffCLIAndMCPAgree(t *testing.T) {
	fixture := newDiffFixture(t)
	t.Setenv(bloodcraftFaultEnv, faultPullback)
	const scenarioName = "block-place-break"

	cliDocument := runDiffCLIJSON(t, fixture.daemon.URL,
		"diff", "--oracle", "paper-1", "--target", "pumpkin-1",
		"--scenario", scenarioName, "--top", "5", "--out", t.TempDir(),
		"--bloodcraft-bin", fixture.script)
	mcpDocument := runMCPTool(t, fixture.daemon.URL, mcp.ToolDiff, map[string]any{
		"oracle": "paper-1", "target": "pumpkin-1", "scenario": scenarioName,
		"top": 5, "out": t.TempDir(), "bloodcraftBin": fixture.script,
	})

	if len(cliDocument) != len(mcpDocument) {
		t.Fatalf("cli keys %v and mcp keys %v differ", sortedKeys(cliDocument), sortedKeys(mcpDocument))
	}
	for key := range cliDocument {
		if _, ok := mcpDocument[key]; !ok {
			t.Fatalf("the MCP result is missing %q: %v", key, sortedKeys(mcpDocument))
		}
	}
	for _, key := range []string{"scenario", "verdict", "passed", "truncated", "counts", "oracle", "target"} {
		left, _ := json.Marshal(cliDocument[key])
		right, _ := json.Marshal(mcpDocument[key])
		if string(left) != string(right) {
			t.Fatalf("field %s differs: cli %s, mcp %s", key, left, right)
		}
	}
	cliDiffs, _ := cliDocument["topDiffs"].([]any)
	mcpDiffs, _ := mcpDocument["topDiffs"].([]any)
	if len(cliDiffs) == 0 || len(cliDiffs) != len(mcpDiffs) {
		t.Fatalf("topDiffs = %d in the cli result and %d in the MCP result", len(cliDiffs), len(mcpDiffs))
	}
	for i := range cliDiffs {
		left, _ := json.Marshal(cliDiffs[i])
		right, _ := json.Marshal(mcpDiffs[i])
		if string(left) != string(right) {
			t.Fatalf("top diff %d differs: cli %s, mcp %s", i, left, right)
		}
	}
	if cliDocument["verdict"] != diff.VerdictFail {
		t.Fatalf("verdict = %v, want a failure from the injected pullback", cliDocument["verdict"])
	}
	for _, key := range []string{"reportPath", "oracleTracePath", "targetTracePath"} {
		path, _ := cliDocument[key].(string)
		if path == "" {
			t.Fatalf("the cli result carries no %s", key)
		}
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("stat %s: %v", path, err)
		}
	}
}

// runDiffCLIJSON runs one CLI command with --json. A failing verdict exits
// with code 1 while still printing the report, so both codes are accepted.
func runDiffCLIJSON(t *testing.T, daemonURL string, args ...string) map[string]any {
	t.Helper()
	var out, errOut strings.Builder
	full := append(append([]string{}, args...), "--daemon-url", daemonURL, "--json")
	code := cli.Run(context.Background(), full, cli.Options{Version: "e2e", Stdout: &out, Stderr: &errOut})
	if code != 0 && code != 1 {
		t.Fatalf("cli %v exit code = %d, stderr: %s", args, code, errOut.String())
	}
	if errOut.Len() != 0 {
		t.Fatalf("cli %v wrote to stderr: %q", args, errOut.String())
	}
	var document map[string]any
	if err := json.Unmarshal([]byte(out.String()), &document); err != nil {
		t.Fatalf("cli %v printed invalid JSON %q: %v", args, out.String(), err)
	}
	return document
}

// sortedKeys returns the keys of a document in a stable order.
func sortedKeys(document map[string]any) []string {
	keys := make([]string, 0, len(document))
	for key := range document {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
