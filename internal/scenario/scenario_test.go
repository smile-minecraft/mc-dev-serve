package scenario

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// jsonMarshal encodes one value the way the diff engine hands a scenario to a
// runner.
func jsonMarshal(value any) ([]byte, error) { return json.Marshal(value) }

// jsonUnmarshal decodes one JSON document.
func jsonUnmarshal(data []byte, out any) error { return json.Unmarshal(data, out) }

// testState is a fixed observable state used to evaluate conditions.
type testState struct {
	blocks    map[string]string
	entities  map[string]Entity
	pullbacks int
	tick      int
	packets   map[string]int
}

func newTestState() *testState {
	return &testState{
		blocks:   map[string]string{},
		entities: map[string]Entity{},
		packets:  map[string]int{},
	}
}

func (s *testState) Block(pos Vec3) (string, bool) {
	block, ok := s.blocks[pos.String()]
	return block, ok
}

func (s *testState) Entity(id string) (Entity, bool) {
	entity, ok := s.entities[id]
	return entity, ok
}

func (s *testState) PullbackCount() int { return s.pullbacks }

func (s *testState) MaxTick() int { return s.tick }

func (s *testState) PacketCount(direction, name string) int {
	return s.packets[direction+" "+name]
}

// sampleYAML exercises every construct the YAML subset supports.
var sampleYAML = strings.Join([]string{
	"# A comment line is ignored.",
	"name: sample-scenario",
	"description: Sample scenario with every supported construct.",
	"",
	"setupCommands:",
	"  - gamerule doDaylightCycle false   # trailing comment",
	"  - time set 6000",
	"",
	"steps:",
	"  - type: server_command",
	"    command: tick freeze",
	"  - type: bot_action",
	"    action: place_block",
	"    position: [0, 64, 0]",
	"    block: minecraft:stone",
	"  - type: tick_step",
	"    ticks: 4",
	"  - type: wait_for",
	"    name: the block shows up",
	"    condition: block 0,64,0 is minecraft:stone",
	"",
	"assertions:",
	"  - condition: pullbacks == 0",
	"    description: No pullback happened.",
	"",
	"tolerance:",
	"  position: 0.25",
	"  packets: 2",
	"",
}, "\n")

// sampleJSON is the same scenario written as JSON.
var sampleJSON = strings.Join([]string{
	"{",
	"  \"name\": \"sample-scenario\",",
	"  \"description\": \"Sample scenario with every supported construct.\",",
	"  \"setupCommands\": [\"gamerule doDaylightCycle false\", \"time set 6000\"],",
	"  \"steps\": [",
	"    {\"type\": \"server_command\", \"command\": \"tick freeze\"},",
	"    {\"type\": \"bot_action\", \"action\": \"place_block\", \"position\": [0, 64, 0], \"block\": \"minecraft:stone\"},",
	"    {\"type\": \"tick_step\", \"ticks\": 4},",
	"    {\"type\": \"wait_for\", \"name\": \"the block shows up\", \"condition\": \"block 0,64,0 is minecraft:stone\"}",
	"  ],",
	"  \"assertions\": [{\"condition\": \"pullbacks == 0\", \"description\": \"No pullback happened.\"}],",
	"  \"tolerance\": {\"position\": 0.25, \"packets\": 2}",
	"}",
}, "\n")

func TestParseYAMLDocument(t *testing.T) {
	scenario, err := Parse([]byte(sampleYAML), "yaml")
	if err != nil {
		t.Fatalf("parse yaml: %v", err)
	}
	if scenario.Name != "sample-scenario" {
		t.Fatalf("name = %q", scenario.Name)
	}
	if len(scenario.SetupCommands) != 2 || scenario.SetupCommands[0] != "gamerule doDaylightCycle false" {
		t.Fatalf("setupCommands = %v", scenario.SetupCommands)
	}
	if len(scenario.Steps) != 4 {
		t.Fatalf("steps = %d, want 4", len(scenario.Steps))
	}
	if scenario.Steps[0].Type != StepServerCommand || scenario.Steps[0].Command != "tick freeze" {
		t.Fatalf("step 0 = %+v", scenario.Steps[0])
	}
	place := scenario.Steps[1]
	if place.Type != StepBotAction || place.Action != ActionPlaceBlock {
		t.Fatalf("step 1 = %+v", place)
	}
	if place.Position == nil || place.Position.X != 0 || place.Position.Y != 64 || place.Position.Z != 0 {
		t.Fatalf("step 1 position = %+v", place.Position)
	}
	if place.Block != "minecraft:stone" {
		t.Fatalf("step 1 block = %q", place.Block)
	}
	if scenario.Steps[2].Ticks != 4 {
		t.Fatalf("step 2 ticks = %d", scenario.Steps[2].Ticks)
	}
	waitFor := scenario.Steps[3]
	if waitFor.Condition != "block 0,64,0 is minecraft:stone" {
		t.Fatalf("step 3 condition = %q", waitFor.Condition)
	}
	if waitFor.TimeoutMs != DefaultTimeoutMs || waitFor.PollIntervalMs != DefaultPollIntervalMs {
		t.Fatalf("step 3 defaults = %d/%d", waitFor.TimeoutMs, waitFor.PollIntervalMs)
	}
	if len(scenario.Assertions) != 1 || scenario.Assertions[0].Condition != "pullbacks == 0" {
		t.Fatalf("assertions = %+v", scenario.Assertions)
	}
	if scenario.Tolerance.Position != 0.25 || scenario.Tolerance.Packets != 2 {
		t.Fatalf("tolerance = %+v", scenario.Tolerance)
	}
}

func TestParseJSONDocumentMatchesYAML(t *testing.T) {
	fromYAML, err := Parse([]byte(sampleYAML), "yaml")
	if err != nil {
		t.Fatalf("parse yaml: %v", err)
	}
	fromJSON, err := Parse([]byte(sampleJSON), "json")
	if err != nil {
		t.Fatalf("parse json: %v", err)
	}
	if fromJSON.Name != fromYAML.Name || len(fromJSON.Steps) != len(fromYAML.Steps) {
		t.Fatalf("json and yaml disagree: %+v vs %+v", fromJSON, fromYAML)
	}
	for i := range fromYAML.Steps {
		if fromYAML.Steps[i].Type != fromJSON.Steps[i].Type || fromYAML.Steps[i].Command != fromJSON.Steps[i].Command {
			t.Fatalf("step %d differs: %+v vs %+v", i, fromYAML.Steps[i], fromJSON.Steps[i])
		}
	}
	if fromJSON.Tolerance != fromYAML.Tolerance {
		t.Fatalf("tolerance differs: %+v vs %+v", fromJSON.Tolerance, fromYAML.Tolerance)
	}
}

func TestParseDetectsFormat(t *testing.T) {
	document := strings.Join([]string{"name: auto", "steps:", "  - type: tick_step", "    ticks: 2", ""}, "\n")
	scenario, err := Parse([]byte(document), "")
	if err != nil {
		t.Fatalf("auto detect: %v", err)
	}
	if scenario.Name != "auto" {
		t.Fatalf("name = %q", scenario.Name)
	}
	if _, err := Parse([]byte(`{"name":"auto","steps":[{"type":"tick_step","ticks":2}]}`), ""); err != nil {
		t.Fatalf("auto detect json: %v", err)
	}
}

func TestParseRejectsInvalidDocuments(t *testing.T) {
	cases := map[string]struct {
		document string
		format   string
		want     string
	}{
		"empty":          {"   ", "yaml", "empty"},
		"unknown format": {"name: x", "toml", "unsupported scenario format"},
		"missing name":   {strings.Join([]string{"steps:", "  - type: tick_step", "    ticks: 1"}, "\n"), "yaml", "name is required"},
		"no steps":       {"name: empty-scenario", "yaml", "neither steps nor assertions"},
		"unknown step":   {strings.Join([]string{"name: x", "steps:", "  - type: teleport"}, "\n"), "yaml", "unknown step type"},
		"unknown action": {strings.Join([]string{"name: x", "steps:", "  - type: bot_action", "    action: fly"}, "\n"), "yaml", "unknown bot action"},
		"empty command":  {strings.Join([]string{"name: x", "steps:", "  - type: server_command"}, "\n"), "yaml", "needs a command"},
		"bad condition": {
			strings.Join([]string{"name: x", "steps:", "  - type: wait_for", "    condition: block 0,0,0 equals stone"}, "\n"),
			"yaml", "condition",
		},
		"unknown field": {
			strings.Join([]string{"name: x", "steps:", "  - type: tick_step", "    ticks: 1", "stepsExtra: 1"}, "\n"),
			"yaml", "unknown field",
		},
		"tabs":            {strings.Join([]string{"name: x", "steps:", "\t- type: tick_step"}, "\n"), "yaml", "tabs"},
		"bad indentation": {strings.Join([]string{"name: x", "  steps: 1"}, "\n"), "yaml", "unexpected indentation"},
		"unterminated":    {strings.Join([]string{"name: \"x", "steps:", "  - type: tick_step"}, "\n"), "yaml", "unterminated quoted scalar"},
		"block scalar": {
			strings.Join([]string{"name: x", "steps:", "  - type: tick_step", "    ticks: 1", "    command: |"}, "\n"),
			"yaml", "block scalars",
		},
		"json syntax error": {"{", "json", "scenario"},
		"negative ticks":    {strings.Join([]string{"name: x", "steps:", "  - type: tick_step", "    ticks: -3"}, "\n"), "yaml", "positive tick count"},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Parse([]byte(testCase.document), testCase.format); err == nil {
				t.Fatal("expected an error")
			} else if !strings.Contains(err.Error(), testCase.want) {
				t.Fatalf("error = %v, want it to mention %q", err, testCase.want)
			}
		})
	}
}

func TestParseYAMLNestedSequences(t *testing.T) {
	document := strings.Join([]string{
		"name: nested", "steps:", "  - type: bot_action", "    action: move",
		"    position:", "      - 1", "      - 2", "      - 3",
	}, "\n")
	scenario, err := Parse([]byte(document), "yaml")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	position := scenario.Steps[0].Position
	if position == nil || position.X != 1 || position.Y != 2 || position.Z != 3 {
		t.Fatalf("position = %+v", position)
	}
}

func TestParseYAMLQuotedScalars(t *testing.T) {
	document := strings.Join([]string{
		"name: quoted", "steps:", "  - type: server_command", "    command: 'say hello: world'",
	}, "\n")
	scenario, err := Parse([]byte(document), "yaml")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if scenario.Steps[0].Command != "say hello: world" {
		t.Fatalf("command = %q", scenario.Steps[0].Command)
	}
}

func TestLoadFileAndResolve(t *testing.T) {
	dir := t.TempDir()
	yamlPath := filepath.Join(dir, "custom.yaml")
	yamlDocument := strings.Join([]string{"name: custom-file", "steps:", "  - type: tick_step", "    ticks: 2"}, "\n")
	if err := os.WriteFile(yamlPath, []byte(yamlDocument), 0o644); err != nil {
		t.Fatalf("write yaml: %v", err)
	}
	jsonPath := filepath.Join(dir, "custom.json")
	jsonDocument := `{"name":"custom-json","steps":[{"type":"tick_step","ticks":2}]}`
	if err := os.WriteFile(jsonPath, []byte(jsonDocument), 0o644); err != nil {
		t.Fatalf("write json: %v", err)
	}

	loaded, err := LoadFile(yamlPath)
	if err != nil || loaded.Name != "custom-file" {
		t.Fatalf("LoadFile yaml = %+v, %v", loaded, err)
	}
	if _, err := LoadFile(jsonPath); err != nil {
		t.Fatalf("LoadFile json: %v", err)
	}
	if _, err := LoadFile(filepath.Join(dir, "missing.yaml")); err == nil {
		t.Fatal("expected an error for a missing file")
	}

	byPath, err := Resolve(yamlPath)
	if err != nil || byPath.Name != "custom-file" {
		t.Fatalf("Resolve path = %+v, %v", byPath, err)
	}
	byName, err := Resolve("movement-zero-pullback")
	if err != nil || byName.Name != "movement-zero-pullback" {
		t.Fatalf("Resolve builtin name = %+v, %v", byName, err)
	}
	byPrefix, err := Resolve("builtin:block-place-break")
	if err != nil || byPrefix.Name != "block-place-break" {
		t.Fatalf("Resolve builtin prefix = %+v, %v", byPrefix, err)
	}
	if _, err := Resolve("nope-not-a-scenario"); err == nil {
		t.Fatal("expected an error for an unknown scenario")
	}
	if _, err := Resolve(""); err == nil {
		t.Fatal("expected an error for an empty scenario")
	}
}

func TestBuiltinScenarios(t *testing.T) {
	names := ListBuiltins()
	if len(names) < 5 {
		t.Fatalf("builtin count = %d, want at least 5", len(names))
	}
	want := []string{
		"movement-zero-pullback",
		"block-place-break",
		"redstone-piston-pulse",
		"fluid-water-flow",
		"inventory-container-sync",
	}
	available := map[string]bool{}
	for _, name := range names {
		available[name] = true
	}
	for _, name := range want {
		if !available[name] {
			t.Fatalf("builtin %q is missing from %v", name, names)
		}
	}

	for _, name := range names {
		scenario, err := Builtin(name)
		if err != nil {
			t.Fatalf("builtin %q: %v", name, err)
		}
		if scenario.Name != name {
			t.Fatalf("builtin %q parsed as %q", name, scenario.Name)
		}
		if scenario.Description == "" {
			t.Fatalf("builtin %q has no description", name)
		}
		if len(scenario.SetupCommands) == 0 || len(scenario.Steps) == 0 || len(scenario.Assertions) == 0 {
			t.Fatalf("builtin %q is incomplete: %+v", name, scenario)
		}
		kinds := map[string]bool{}
		for _, step := range scenario.Steps {
			kinds[step.Type] = true
		}
		if !kinds[StepServerCommand] || !kinds[StepBotAction] || !kinds[StepTickStep] || !kinds[StepWaitFor] {
			t.Fatalf("builtin %q uses the step kinds %v, want all four", name, kinds)
		}
		// A builtin must survive a JSON round trip, because that is how the
		// diff engine hands it to a runner.
		encoded, err := jsonMarshal(scenario)
		if err != nil {
			t.Fatalf("builtin %q encode: %v", name, err)
		}
		roundTripped, err := Parse(encoded, "json")
		if err != nil {
			t.Fatalf("builtin %q round trip: %v", name, err)
		}
		if len(roundTripped.Steps) != len(scenario.Steps) {
			t.Fatalf("builtin %q lost steps on the round trip", name)
		}
	}
	if _, err := Builtin("missing-builtin"); err == nil {
		t.Fatal("expected an error for an unknown builtin")
	}
}

func TestResolveAllDefaultsToEveryBuiltin(t *testing.T) {
	scenarios, err := ResolveAll(nil)
	if err != nil {
		t.Fatalf("ResolveAll: %v", err)
	}
	if len(scenarios) != len(ListBuiltins()) {
		t.Fatalf("ResolveAll = %d scenarios, want %d", len(scenarios), len(ListBuiltins()))
	}
	duplicates, err := ResolveAll([]string{"block-place-break", "builtin:block-place-break"})
	if err != nil {
		t.Fatalf("ResolveAll duplicates: %v", err)
	}
	if len(duplicates) != 1 {
		t.Fatalf("ResolveAll deduplicated to %d scenarios, want 1", len(duplicates))
	}
}

func TestParseConditionAndMatch(t *testing.T) {
	state := newTestState()
	state.blocks["0,64,0"] = "minecraft:stone"
	state.entities["@player"] = Entity{ID: "@player", Type: "minecraft:player", Position: Vec3{X: 8, Y: 64, Z: 16}}
	state.pullbacks = 2
	state.tick = 40
	state.packets["C2S move_player"] = 3

	cases := []struct {
		condition string
		want      bool
	}{
		{"block 0,64,0 is minecraft:stone", true},
		{"block 0,64,0 is minecraft:air", false},
		{"block 0,64,0 is not minecraft:air", true},
		{"block 1,64,0 is minecraft:stone", false},
		{"block 1,64,0 is not minecraft:stone", true},
		{"entity @player exists", true},
		{"entity @zombie exists", false},
		{"entity @zombie absent", true},
		{"entity @player within 0.5 of 8,64,16", true},
		{"entity @player within 0.5 of 0,64,0", false},
		{"pullbacks == 2", true},
		{"pullbacks <= 1", false},
		{"pullbacks > 0", true},
		{"packet C2S move_player >= 3", true},
		{"packet c2s move_player == 3", true},
		{"packet S2C move_player == 0", true},
		{"ticks >= 40", true},
		{"ticks < 40", false},
	}
	for _, testCase := range cases {
		condition, err := ParseCondition(testCase.condition)
		if err != nil {
			t.Fatalf("ParseCondition(%q): %v", testCase.condition, err)
		}
		if got := condition.Match(state); got != testCase.want {
			t.Fatalf("Match(%q) = %t, want %t", testCase.condition, got, testCase.want)
		}
		if condition.String() != testCase.condition {
			t.Fatalf("String() = %q, want %q", condition.String(), testCase.condition)
		}
	}
	if (Condition{}).Match(nil) {
		t.Fatal("an empty condition must not match a nil state")
	}
}

func TestParseConditionRejectsInvalidText(t *testing.T) {
	cases := map[string]string{
		"":                                 "empty",
		"blocks 0,64,0 is stone":           "unknown subject",
		"block 0,64,0 equals stone":        "expected",
		"block 0,64 is stone":              "invalid position",
		"block 0,64,0 is not":              "expected",
		"entity @player":                   "expected",
		"entity @player within 1 of":       "expected",
		"entity @player within x of 0,0,0": "invalid radius",
		"entity @player walks":             "unknown entity predicate",
		"pullbacks == many":                "invalid operand",
		"pullbacks ==":                     "expected",
		"packet sideways move == 1":        "invalid packet direction",
		"packet C2S move == 1 extra":       "expected",
		"ticks ~ 4":                        "unsupported operator",
	}
	for condition, want := range cases {
		_, err := ParseCondition(condition)
		if err == nil {
			t.Fatalf("ParseCondition(%q) should fail", condition)
		}
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("ParseCondition(%q) error = %v, want it to mention %q", condition, err, want)
		}
	}
}

func TestVec3JSONAndParsing(t *testing.T) {
	arrayForm := Vec3{X: 1.5, Y: 64, Z: -2}
	encoded, err := jsonMarshal(arrayForm)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	if string(encoded) != "[1.5,64,-2]" {
		t.Fatalf("encoded = %s", encoded)
	}
	var decoded Vec3
	if err := jsonUnmarshal(encoded, &decoded); err != nil {
		t.Fatalf("decode array: %v", err)
	}
	if decoded != arrayForm {
		t.Fatalf("decoded = %+v, want %+v", decoded, arrayForm)
	}
	var objectForm Vec3
	if err := jsonUnmarshal([]byte(`{"x":1,"y":2,"z":3}`), &objectForm); err != nil {
		t.Fatalf("decode object: %v", err)
	}
	if objectForm != (Vec3{X: 1, Y: 2, Z: 3}) {
		t.Fatalf("object form = %+v", objectForm)
	}
	if err := jsonUnmarshal([]byte("[1,2]"), &decoded); err == nil {
		t.Fatal("expected an error for a short position")
	}

	parsed, err := ParseVec3("8, 64, 16")
	if err != nil || parsed != (Vec3{X: 8, Y: 64, Z: 16}) {
		t.Fatalf("ParseVec3 = %+v, %v", parsed, err)
	}
	if _, err := ParseVec3("8,64"); err == nil {
		t.Fatal("expected an error for a short position")
	}
	if _, err := ParseVec3("8,64,x"); err == nil {
		t.Fatal("expected an error for a non numeric position")
	}
	if distance := (Vec3{}).Distance(Vec3{X: 3, Y: 4}); distance != 5 {
		t.Fatalf("distance = %v, want 5", distance)
	}
	if parsed.String() != "8,64,16" {
		t.Fatalf("String() = %q", parsed.String())
	}
}

func TestNormalizeAppliesDefaults(t *testing.T) {
	scenario := &Scenario{
		Name:  "  spaced  ",
		Steps: []Step{{Type: "TICK_STEP"}, {Type: "wait_for", Condition: "ticks >= 1"}},
	}
	scenario.Normalize()
	if scenario.Name != "spaced" {
		t.Fatalf("name = %q", scenario.Name)
	}
	if scenario.Steps[0].Ticks != DefaultTickStep {
		t.Fatalf("tick step ticks = %d", scenario.Steps[0].Ticks)
	}
	if scenario.Steps[1].TimeoutMs != DefaultTimeoutMs || scenario.Steps[1].PollIntervalMs != DefaultPollIntervalMs {
		t.Fatalf("wait_for defaults = %+v", scenario.Steps[1])
	}
	if scenario.Tolerance.Position != DefaultPositionTolerance {
		t.Fatalf("tolerance = %+v", scenario.Tolerance)
	}
	if err := scenario.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
}
