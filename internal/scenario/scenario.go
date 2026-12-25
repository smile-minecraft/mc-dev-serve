// Package scenario defines the declarative dual-server test scenarios of
// mc-dev-serve. A scenario is a small, dependency-free document (JSON or a
// YAML subset) that an oracle server and a target server replay before their
// observable state is compared. Only the Go standard library is used, so the
// binary keeps building with CGO_ENABLED=0 and an empty go.mod.
package scenario

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Step types of the scenario language.
const (
	StepServerCommand = "server_command"
	StepTickStep      = "tick_step"
	StepBotAction     = "bot_action"
	StepWaitFor       = "wait_for"
)

// Bot actions a scenario may ask the BloodCraft client to perform.
const (
	ActionMove       = "move"
	ActionLook       = "look"
	ActionJump       = "jump"
	ActionSprint     = "sprint"
	ActionSneak      = "sneak"
	ActionPlaceBlock = "place_block"
	ActionBreakBlock = "break_block"
	ActionInteract   = "interact"
	ActionSelectSlot = "select_slot"
	ActionMoveItem   = "move_item"
	ActionDropItem   = "drop_item"
)

// Defaults applied to a scenario that leaves a value out.
const (
	DefaultTickStep       = 1
	DefaultTimeoutMs      = 5000
	DefaultPollIntervalMs = 100
	// DefaultPositionTolerance is the position error, in blocks, a scenario
	// accepts before an entity is reported as a difference.
	DefaultPositionTolerance = 0.1
)

// builtinPrefix selects a builtin scenario explicitly.
const builtinPrefix = "builtin:"

// Vec3 is a position or block coordinate. It accepts both the compact JSON
// array form [x, y, z] and the object form {"x":..,"y":..,"z":..} so a YAML
// flow sequence and a verbose JSON document decode to the same value.
type Vec3 struct {
	X float64
	Y float64
	Z float64
}

// String renders the vector as "x,y,z".
func (v Vec3) String() string {
	return fmt.Sprintf("%s,%s,%s", formatCoord(v.X), formatCoord(v.Y), formatCoord(v.Z))
}

// Distance returns the Euclidean distance between two positions.
func (v Vec3) Distance(other Vec3) float64 {
	dx, dy, dz := v.X-other.X, v.Y-other.Y, v.Z-other.Z
	return math.Sqrt(dx*dx + dy*dy + dz*dz)
}

// MarshalJSON encodes the vector as the compact array form.
func (v Vec3) MarshalJSON() ([]byte, error) {
	return json.Marshal([]float64{v.X, v.Y, v.Z})
}

// UnmarshalJSON decodes the array form and the object form.
func (v *Vec3) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return nil
	}
	if trimmed[0] == '[' {
		var values []float64
		if err := json.Unmarshal(trimmed, &values); err != nil {
			return fmt.Errorf("invalid position %s: %w", trimmed, err)
		}
		if len(values) != 3 {
			return fmt.Errorf("invalid position %s: expected exactly three coordinates", trimmed)
		}
		v.X, v.Y, v.Z = values[0], values[1], values[2]
		return nil
	}
	var object struct {
		X float64 `json:"x"`
		Y float64 `json:"y"`
		Z float64 `json:"z"`
	}
	if err := json.Unmarshal(trimmed, &object); err != nil {
		return fmt.Errorf("invalid position %s: %w", trimmed, err)
	}
	v.X, v.Y, v.Z = object.X, object.Y, object.Z
	return nil
}

// ParseVec3 parses "x,y,z" and also accepts a space separated or bracketed
// form, so conditions and command lines can carry the same coordinates.
func ParseVec3(text string) (Vec3, error) {
	cleaned := strings.NewReplacer("[", "", "]", "", "(", "", ")", "", ",", " ").Replace(strings.TrimSpace(text))
	fields := strings.Fields(cleaned)
	if len(fields) != 3 {
		return Vec3{}, fmt.Errorf("invalid position %q: expected three coordinates", text)
	}
	var values [3]float64
	for i, field := range fields {
		parsed, err := strconv.ParseFloat(field, 64)
		if err != nil || math.IsNaN(parsed) || math.IsInf(parsed, 0) {
			return Vec3{}, fmt.Errorf("invalid position %q: %q is not a number", text, field)
		}
		values[i] = parsed
	}
	return Vec3{X: values[0], Y: values[1], Z: values[2]}, nil
}

// formatCoord renders one coordinate without a trailing ".0".
func formatCoord(value float64) string {
	return strconv.FormatFloat(value, 'f', -1, 64)
}

// Tolerance bounds the differences a scenario accepts before it fails.
type Tolerance struct {
	// Position is the maximum entity position error, in blocks.
	Position float64 `json:"position,omitempty"`
	// Pullbacks is the maximum allowed difference in pullback counts.
	Pullbacks int `json:"pullbacks,omitempty"`
	// Packets is the maximum allowed number of packet differences.
	Packets int `json:"packets,omitempty"`
}

// Step is one action of a scenario.
type Step struct {
	// Type selects the step kind: server_command, tick_step, bot_action or
	// wait_for.
	Type string `json:"type"`
	// Name is an optional label used in reports.
	Name string `json:"name,omitempty"`
	// Command is the console command of a server_command step and overrides
	// the default command of a tick_step.
	Command string `json:"command,omitempty"`
	// Ticks is how many ticks a tick_step advances the server.
	Ticks int `json:"ticks,omitempty"`
	// Action is the bot action of a bot_action step.
	Action string `json:"action,omitempty"`
	// Position is the block or target coordinate of a bot action.
	Position *Vec3 `json:"position,omitempty"`
	// Block is the block state a bot action places or expects.
	Block string `json:"block,omitempty"`
	// Item is the item a bot action selects.
	Item string `json:"item,omitempty"`
	// Target is the entity or container a bot action interacts with.
	Target string `json:"target,omitempty"`
	// Slot is the inventory slot a bot action uses.
	Slot int `json:"slot,omitempty"`
	// Count is how many items a bot action moves.
	Count int `json:"count,omitempty"`
	// Condition is the state predicate of a wait_for step.
	Condition string `json:"condition,omitempty"`
	// TimeoutMs bounds how long a wait_for step polls.
	TimeoutMs int `json:"timeoutMs,omitempty"`
	// PollIntervalMs is how often a wait_for step re-reads the state.
	PollIntervalMs int `json:"pollIntervalMs,omitempty"`
}

// Assertion is a condition both servers must satisfy when the scenario ends.
type Assertion struct {
	Condition   string `json:"condition"`
	Description string `json:"description,omitempty"`
}

// Scenario is one declarative dual-server test.
type Scenario struct {
	Name          string      `json:"name"`
	Description   string      `json:"description,omitempty"`
	SetupCommands []string    `json:"setupCommands,omitempty"`
	Steps         []Step      `json:"steps,omitempty"`
	Assertions    []Assertion `json:"assertions,omitempty"`
	Tolerance     Tolerance   `json:"tolerance,omitempty"`
}

// Normalize fills in the defaults of every step and lowers the identifiers
// that are matched case-insensitively.
func (s *Scenario) Normalize() {
	s.Name = strings.TrimSpace(s.Name)
	s.Description = strings.TrimSpace(s.Description)
	for i := range s.SetupCommands {
		s.SetupCommands[i] = strings.TrimSpace(s.SetupCommands[i])
	}
	for i := range s.Steps {
		step := &s.Steps[i]
		step.Type = strings.ToLower(strings.TrimSpace(step.Type))
		step.Action = strings.ToLower(strings.TrimSpace(step.Action))
		step.Command = strings.TrimSpace(step.Command)
		step.Condition = strings.TrimSpace(step.Condition)
		switch step.Type {
		case StepTickStep:
			if step.Ticks == 0 {
				step.Ticks = DefaultTickStep
			}
		case StepWaitFor:
			if step.TimeoutMs == 0 {
				step.TimeoutMs = DefaultTimeoutMs
			}
			if step.PollIntervalMs == 0 {
				step.PollIntervalMs = DefaultPollIntervalMs
			}
		}
	}
	for i := range s.Assertions {
		s.Assertions[i].Condition = strings.TrimSpace(s.Assertions[i].Condition)
		s.Assertions[i].Description = strings.TrimSpace(s.Assertions[i].Description)
	}
	if s.Tolerance.Position == 0 {
		s.Tolerance.Position = DefaultPositionTolerance
	}
	if s.Tolerance.Position < 0 {
		s.Tolerance.Position = 0
	}
	if s.Tolerance.Pullbacks < 0 {
		s.Tolerance.Pullbacks = 0
	}
	if s.Tolerance.Packets < 0 {
		s.Tolerance.Packets = 0
	}
}

// Validate reports the first problem that would make the scenario
// unrunnable.
func (s *Scenario) Validate() error {
	if s.Name == "" {
		return errors.New("scenario name is required")
	}
	if len(s.Steps) == 0 && len(s.Assertions) == 0 {
		return fmt.Errorf("scenario %q has neither steps nor assertions", s.Name)
	}
	for i, command := range s.SetupCommands {
		if command == "" {
			return fmt.Errorf("scenario %q: setup command %d is empty", s.Name, i+1)
		}
	}
	for i, step := range s.Steps {
		if err := step.Validate(); err != nil {
			return fmt.Errorf("scenario %q: step %d: %w", s.Name, i+1, err)
		}
	}
	for i, assertion := range s.Assertions {
		if _, err := ParseCondition(assertion.Condition); err != nil {
			return fmt.Errorf("scenario %q: assertion %d: %w", s.Name, i+1, err)
		}
	}
	return nil
}

// Validate reports the first problem of one step.
func (s Step) Validate() error {
	switch s.Type {
	case StepServerCommand:
		if s.Command == "" {
			return errors.New("server_command needs a command")
		}
	case StepTickStep:
		if s.Ticks < 1 {
			return fmt.Errorf("tick_step needs a positive tick count, got %d", s.Ticks)
		}
	case StepBotAction:
		if s.Action == "" {
			return errors.New("bot_action needs an action")
		}
		if !knownAction(s.Action) {
			return fmt.Errorf("unknown bot action %q", s.Action)
		}
	case StepWaitFor:
		if _, err := ParseCondition(s.Condition); err != nil {
			return fmt.Errorf("wait_for: %w", err)
		}
		if s.TimeoutMs < 0 {
			return fmt.Errorf("wait_for timeoutMs must not be negative, got %d", s.TimeoutMs)
		}
		if s.PollIntervalMs < 0 {
			return fmt.Errorf("wait_for pollIntervalMs must not be negative, got %d", s.PollIntervalMs)
		}
	default:
		return fmt.Errorf("unknown step type %q", s.Type)
	}
	return nil
}

// knownAction reports whether a bot action is part of the language.
func knownAction(action string) bool {
	switch action {
	case ActionMove, ActionLook, ActionJump, ActionSprint, ActionSneak,
		ActionPlaceBlock, ActionBreakBlock, ActionInteract, ActionSelectSlot,
		ActionMoveItem, ActionDropItem:
		return true
	default:
		return false
	}
}

// Parse decodes one scenario document. The format is "json", "yaml" (or
// "yml"); an empty format detects JSON by its opening brace.
func Parse(data []byte, format string) (*Scenario, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, errors.New("scenario document is empty")
	}
	normalized := strings.ToLower(strings.TrimSpace(format))
	switch normalized {
	case "", "auto":
		if trimmed[0] == '{' {
			normalized = "json"
		} else {
			normalized = "yaml"
		}
	case "yml":
		normalized = "yaml"
	case "json", "yaml":
	default:
		return nil, fmt.Errorf("unsupported scenario format %q: use json or yaml", format)
	}

	payload := trimmed
	if normalized == "yaml" {
		node, err := parseYAML(string(trimmed))
		if err != nil {
			return nil, err
		}
		encoded, err := json.Marshal(node)
		if err != nil {
			return nil, fmt.Errorf("yaml: encode document: %w", err)
		}
		payload = encoded
	}

	var scenario Scenario
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&scenario); err != nil {
		return nil, fmt.Errorf("scenario: %w", err)
	}
	scenario.Normalize()
	if err := scenario.Validate(); err != nil {
		return nil, err
	}
	return &scenario, nil
}

// FormatOf selects the parser of one scenario file from its extension.
func FormatOf(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".json":
		return "json"
	case ".yaml", ".yml":
		return "yaml"
	default:
		return ""
	}
}

// LoadFile reads and parses one scenario file.
func LoadFile(path string) (*Scenario, error) {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return nil, errors.New("scenario path is required")
	}
	data, err := os.ReadFile(trimmed)
	if err != nil {
		return nil, fmt.Errorf("read scenario %s: %w", path, err)
	}
	scenario, err := Parse(data, FormatOf(trimmed))
	if err != nil {
		return nil, fmt.Errorf("scenario %s: %w", path, err)
	}
	return scenario, nil
}

// Resolve loads a scenario from a file path, a "builtin:<name>" reference or a
// bare builtin name.
func Resolve(spec string) (*Scenario, error) {
	trimmed := strings.TrimSpace(spec)
	if trimmed == "" {
		return nil, errors.New("scenario is required")
	}
	if name, ok := strings.CutPrefix(trimmed, builtinPrefix); ok {
		return Builtin(name)
	}
	if scenario, err := Builtin(trimmed); err == nil {
		return scenario, nil
	}
	info, err := os.Stat(trimmed)
	if err != nil {
		return nil, fmt.Errorf("unknown scenario %q: not a builtin (%s) and not a readable file",
			trimmed, strings.Join(ListBuiltins(), ", "))
	}
	if info.IsDir() {
		return nil, fmt.Errorf("scenario %q is a directory, not a scenario file", trimmed)
	}
	return LoadFile(trimmed)
}

// ResolveAll loads every scenario of one specification list. An empty list
// resolves to every builtin scenario.
func ResolveAll(specs []string) ([]*Scenario, error) {
	if len(specs) == 0 {
		names := ListBuiltins()
		scenarios := make([]*Scenario, 0, len(names))
		for _, name := range names {
			scenario, err := Builtin(name)
			if err != nil {
				return nil, err
			}
			scenarios = append(scenarios, scenario)
		}
		return scenarios, nil
	}
	scenarios := make([]*Scenario, 0, len(specs))
	seen := map[string]bool{}
	for _, spec := range specs {
		scenario, err := Resolve(spec)
		if err != nil {
			return nil, err
		}
		if seen[scenario.Name] {
			continue
		}
		seen[scenario.Name] = true
		scenarios = append(scenarios, scenario)
	}
	return scenarios, nil
}

// ListBuiltins returns the names of the builtin scenarios in a stable order.
func ListBuiltins() []string {
	names := make([]string, 0, len(builtinDocuments))
	for name := range builtinDocuments {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Builtin loads one builtin scenario by name.
func Builtin(name string) (*Scenario, error) {
	normalized := strings.ToLower(strings.TrimSpace(name))
	document, ok := builtinDocuments[normalized]
	if !ok {
		return nil, fmt.Errorf("unknown builtin scenario %q: available: %s", name, strings.Join(ListBuiltins(), ", "))
	}
	scenario, err := Parse([]byte(document), "yaml")
	if err != nil {
		return nil, fmt.Errorf("builtin scenario %q: %w", name, err)
	}
	return scenario, nil
}
