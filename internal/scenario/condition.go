package scenario

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Condition kinds. Each one names a small predicate over the observable state
// of one server, which is what makes a scenario assertable without parsing
// free-form text.
const (
	ConditionBlock    = "block"
	ConditionEntity   = "entity"
	ConditionPullback = "pullbacks"
	ConditionPacket   = "packet"
	ConditionTicks    = "ticks"
)

// Entity is the observable state of one entity on a server.
type Entity struct {
	ID       string
	Type     string
	Position Vec3
}

// State is the observable state a condition is evaluated against. The diff
// engine builds it from the recorded packet trace, so a condition never talks
// to a server directly.
type State interface {
	// Block returns the block state recorded at one block position.
	Block(pos Vec3) (string, bool)
	// Entity returns the recorded state of one entity.
	Entity(id string) (Entity, bool)
	// PullbackCount returns how many position pullbacks the client observed.
	PullbackCount() int
	// MaxTick returns the highest tick the trace recorded.
	MaxTick() int
	// PacketCount returns how many packets of one direction and name the
	// trace recorded.
	PacketCount(direction, name string) int
}

// Condition is one parsed state predicate. The grammar is deliberately tiny so
// a scenario author can write it in one line of YAML:
//
//	block <x,y,z> is <block state>
//	block <x,y,z> is not <block state>
//	entity <id> exists | absent
//	entity <id> within <radius> of <x,y,z>
//	pullbacks <op> <n>
//	packet <C2S|S2S> <name> <op> <n>
//	ticks <op> <n>
type Condition struct {
	text string

	kind string

	// block
	pos    Vec3
	block  string
	negate bool

	// entity
	entityID string
	radius   float64
	want     bool

	// numeric comparison shared by pullbacks, packet and ticks
	op    string
	value int

	// packet
	direction string
	packet    string
}

// ParseCondition parses one condition string.
func ParseCondition(text string) (Condition, error) {
	trimmed := strings.TrimSpace(text)
	tokens := strings.Fields(trimmed)
	if len(tokens) == 0 {
		return Condition{}, fmt.Errorf("condition is empty")
	}
	condition := Condition{text: trimmed, kind: strings.ToLower(tokens[0])}
	switch condition.kind {
	case ConditionBlock:
		return parseBlockCondition(condition, tokens)
	case ConditionEntity:
		return parseEntityCondition(condition, tokens)
	case ConditionPullback:
		if len(tokens) != 3 {
			return Condition{}, fmt.Errorf("condition %q: expected \"pullbacks <op> <n>\"", trimmed)
		}
		op, value, err := parseComparison(tokens[1], tokens[2])
		if err != nil {
			return Condition{}, fmt.Errorf("condition %q: %w", trimmed, err)
		}
		condition.op, condition.value = op, value
		return condition, nil
	case ConditionPacket:
		if len(tokens) != 5 {
			return Condition{}, fmt.Errorf("condition %q: expected \"packet <C2S|S2C> <name> <op> <n>\"", trimmed)
		}
		direction, err := NormalizeDirection(tokens[1])
		if err != nil {
			return Condition{}, fmt.Errorf("condition %q: %w", trimmed, err)
		}
		op, value, err := parseComparison(tokens[3], tokens[4])
		if err != nil {
			return Condition{}, fmt.Errorf("condition %q: %w", trimmed, err)
		}
		condition.direction, condition.packet = direction, tokens[2]
		condition.op, condition.value = op, value
		return condition, nil
	case ConditionTicks:
		if len(tokens) != 3 {
			return Condition{}, fmt.Errorf("condition %q: expected \"ticks <op> <n>\"", trimmed)
		}
		op, value, err := parseComparison(tokens[1], tokens[2])
		if err != nil {
			return Condition{}, fmt.Errorf("condition %q: %w", trimmed, err)
		}
		condition.op, condition.value = op, value
		return condition, nil
	default:
		return Condition{}, fmt.Errorf("condition %q: unknown subject %q", trimmed, tokens[0])
	}
}

// parseBlockCondition parses "block <x,y,z> is [not] <state>".
func parseBlockCondition(condition Condition, tokens []string) (Condition, error) {
	if len(tokens) != 4 && len(tokens) != 5 {
		return Condition{}, fmt.Errorf("condition %q: expected \"block <x,y,z> is [not] <state>\"", condition.text)
	}
	pos, err := ParseVec3(tokens[1])
	if err != nil {
		return Condition{}, fmt.Errorf("condition %q: %w", condition.text, err)
	}
	if strings.ToLower(tokens[2]) != "is" {
		return Condition{}, fmt.Errorf("condition %q: expected \"is\" after the position", condition.text)
	}
	condition.pos = pos
	if len(tokens) == 5 {
		if strings.ToLower(tokens[3]) != "not" {
			return Condition{}, fmt.Errorf("condition %q: expected \"is not <state>\"", condition.text)
		}
		condition.negate = true
		condition.block = tokens[4]
		return condition, nil
	}
	if strings.ToLower(tokens[3]) == "not" {
		return Condition{}, fmt.Errorf("condition %q: expected \"block <x,y,z> is not <state>\"", condition.text)
	}
	condition.block = tokens[3]
	return condition, nil
}

// parseEntityCondition parses the entity predicates.
func parseEntityCondition(condition Condition, tokens []string) (Condition, error) {
	if len(tokens) < 3 {
		return Condition{}, fmt.Errorf("condition %q: expected \"entity <id> exists|absent|within\"", condition.text)
	}
	condition.entityID = tokens[1]
	switch strings.ToLower(tokens[2]) {
	case "exists":
		if len(tokens) != 3 {
			return Condition{}, fmt.Errorf("condition %q: \"exists\" takes no argument", condition.text)
		}
		condition.want = true
		return condition, nil
	case "absent":
		if len(tokens) != 3 {
			return Condition{}, fmt.Errorf("condition %q: \"absent\" takes no argument", condition.text)
		}
		return condition, nil
	case "within":
		if len(tokens) != 6 || strings.ToLower(tokens[4]) != "of" {
			return Condition{}, fmt.Errorf("condition %q: expected \"entity <id> within <radius> of <x,y,z>\"", condition.text)
		}
		radius, err := strconv.ParseFloat(tokens[3], 64)
		if err != nil || radius < 0 || math.IsNaN(radius) {
			return Condition{}, fmt.Errorf("condition %q: invalid radius %q", condition.text, tokens[3])
		}
		pos, err := ParseVec3(tokens[5])
		if err != nil {
			return Condition{}, fmt.Errorf("condition %q: %w", condition.text, err)
		}
		condition.radius, condition.pos = radius, pos
		condition.op = "within"
		return condition, nil
	default:
		return Condition{}, fmt.Errorf("condition %q: unknown entity predicate %q", condition.text, tokens[2])
	}
}

// parseComparison parses one operator and its integer operand.
func parseComparison(op, value string) (string, int, error) {
	switch op {
	case "==", "!=", "<=", ">=", "<", ">":
	default:
		return "", 0, fmt.Errorf("unsupported operator %q", op)
	}
	number, err := strconv.Atoi(value)
	if err != nil {
		return "", 0, fmt.Errorf("invalid operand %q: expected an integer", value)
	}
	return op, number, nil
}

// NormalizeDirection normalizes a packet direction to C2S or S2C.
func NormalizeDirection(direction string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(direction)) {
	case "c2s", "client_to_server", "client->server":
		return DirectionC2S, nil
	case "s2c", "server_to_client", "server->client":
		return DirectionS2C, nil
	default:
		return "", fmt.Errorf("invalid packet direction %q: use C2S or S2C", direction)
	}
}

// Packet directions.
const (
	DirectionC2S = "C2S"
	DirectionS2C = "S2C"
)

// String returns the condition as it was written.
func (c Condition) String() string { return c.text }

// Kind returns the condition kind.
func (c Condition) Kind() string { return c.kind }

// Block returns the block state a block condition compares against.
func (c Condition) Block() string { return c.block }

// Position returns the coordinate a block or entity condition refers to.
func (c Condition) Position() Vec3 { return c.pos }

// EntityID returns the entity an entity condition refers to.
func (c Condition) EntityID() string { return c.entityID }

// EntityExists reports whether an entity condition expects the entity to be
// there.
func (c Condition) EntityExists() bool { return c.want }

// Radius returns the distance an entity "within" condition allows.
func (c Condition) Radius() float64 { return c.radius }

// Packet returns the direction and the name a packet condition counts.
func (c Condition) Packet() (direction, name string) { return c.direction, c.packet }

// Operator returns the comparison operator of a numeric condition, or "within"
// for an entity distance condition.
func (c Condition) Operator() string { return c.op }

// Value returns the integer operand of a numeric condition.
func (c Condition) Value() int { return c.value }

// Negate reports whether a block condition is inverted.
func (c Condition) Negate() bool { return c.negate }

// Match evaluates the condition against one recorded state.
func (c Condition) Match(state State) bool {
	if state == nil {
		return false
	}
	switch c.kind {
	case ConditionBlock:
		block, ok := state.Block(c.pos)
		matched := ok && block == c.block
		if c.negate {
			return !matched
		}
		return matched
	case ConditionEntity:
		entity, ok := state.Entity(c.entityID)
		switch {
		case c.op == "within":
			return ok && entity.Position.Distance(c.pos) <= c.radius
		case c.want:
			return ok
		default:
			return !ok
		}
	case ConditionPullback:
		return compareInt(state.PullbackCount(), c.op, c.value)
	case ConditionPacket:
		return compareInt(state.PacketCount(c.direction, c.packet), c.op, c.value)
	case ConditionTicks:
		return compareInt(state.MaxTick(), c.op, c.value)
	default:
		return false
	}
}

// compareInt applies one comparison operator.
func compareInt(actual int, op string, want int) bool {
	switch op {
	case "==":
		return actual == want
	case "!=":
		return actual != want
	case "<=":
		return actual <= want
	case ">=":
		return actual >= want
	case "<":
		return actual < want
	case ">":
		return actual > want
	default:
		return false
	}
}
