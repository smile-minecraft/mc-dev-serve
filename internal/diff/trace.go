// Package diff implements the dual-server parity diff engine of mc-dev-serve:
// two BloodCraft clients replay one declarative scenario against an oracle and
// a target server in the same container, record their packet traces and
// compare the resulting block state, entity positions, pullbacks and packet
// streams. No proxy sits between the client and the server: everything is
// derived from the structured trace the BloodCraft client records itself.
package diff

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"strings"

	"github.com/smile-minecraft/mc-dev-serve/internal/scenario"
)

// maxTraceLineBytes bounds one JSONL trace line. A packet payload is small,
// so the limit only guards against a corrupted trace flooding the parser.
const maxTraceLineBytes = 1 << 20

// pullbackEpsilon is the position error, in blocks, above which a server
// position sync counts as a pullback of the client prediction.
const pullbackEpsilon = 0.01

// PacketRecord is one JSONL entry of a BloodCraft packet trace.
type PacketRecord struct {
	Direction string         `json:"direction"`
	Packet    string         `json:"packet"`
	Tick      int            `json:"tick"`
	Payload   map[string]any `json:"payload,omitempty"`
	// Pullback marks a record where the server overrode the position the
	// client predicted. It is derived while parsing and may also be set by
	// the client itself.
	Pullback bool `json:"pullback,omitempty"`
}

// Key returns the direction and name pair used to compare packet streams.
func (r PacketRecord) Key() string {
	return r.Direction + " " + r.Packet
}

// ParsePacketTrace parses a JSONL packet trace and detects the pullback
// events inside it.
func ParsePacketTrace(data []byte) ([]PacketRecord, error) {
	records := []PacketRecord{}
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, 0, 64*1024), maxTraceLineBytes)
	line := 0
	for scanner.Scan() {
		line++
		text := strings.TrimSpace(scanner.Text())
		if text == "" {
			continue
		}
		var record PacketRecord
		if err := json.Unmarshal([]byte(text), &record); err != nil {
			return nil, fmt.Errorf("trace line %d: %w", line, err)
		}
		direction, err := scenario.NormalizeDirection(record.Direction)
		if err != nil {
			return nil, fmt.Errorf("trace line %d: %w", line, err)
		}
		record.Direction = direction
		record.Packet = strings.TrimSpace(record.Packet)
		if record.Packet == "" {
			return nil, fmt.Errorf("trace line %d: packet name is empty", line)
		}
		records = append(records, record)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read trace: %w", err)
	}
	markPullbacks(records)
	return records, nil
}

// markPullbacks flags the records where the server corrected the client. An
// explicit pullback record is trusted as it is; a position sync that disagrees
// with the last client move is a pullback too, because that is exactly how a
// desynced server drags the client back.
func markPullbacks(records []PacketRecord) {
	var lastClient scenario.Vec3
	hasClient := false
	for i := range records {
		record := &records[i]
		if isExplicitPullback(record.Packet, record.Payload) {
			record.Pullback = true
			continue
		}
		if record.Direction == scenario.DirectionC2S {
			if isMovementPacket(record.Packet) {
				if position, ok := payloadPosition(record.Payload); ok {
					lastClient, hasClient = position, true
				}
			}
			continue
		}
		if !hasClient || !isPositionSyncPacket(record.Packet) {
			continue
		}
		position, ok := payloadPosition(record.Payload)
		if !ok {
			continue
		}
		if position.Distance(lastClient) > pullbackEpsilon {
			record.Pullback = true
		}
	}
}

// isExplicitPullback reports whether a record announces a pullback by name or
// by payload flag.
func isExplicitPullback(packet string, payload map[string]any) bool {
	name := strings.ToLower(packet)
	if strings.Contains(name, "pullback") || strings.Contains(name, "pull_back") {
		return true
	}
	if flag, ok := payload["pullback"].(bool); ok && flag {
		return true
	}
	if reason, ok := payload["reason"].(string); ok && strings.EqualFold(strings.TrimSpace(reason), "pullback") {
		return true
	}
	return false
}

// isMovementPacket reports whether a client packet carries a new position.
func isMovementPacket(packet string) bool {
	switch strings.ToLower(packet) {
	case "move_player", "player_move", "move", "position", "player_position", "vehicle_move":
		return true
	default:
		return false
	}
}

// isPositionSyncPacket reports whether a server packet re-synchronizes the
// position of the client.
func isPositionSyncPacket(packet string) bool {
	switch strings.ToLower(packet) {
	case "player_position", "position", "synchronize_player_position", "player_position_look":
		return true
	default:
		return false
	}
}

// blockPos is the comparable key of one block position.
type blockPos struct {
	x int
	y int
	z int
}

// toBlockPos rounds a position onto the block grid.
func toBlockPos(position scenario.Vec3) blockPos {
	return blockPos{
		x: int(math.Round(position.X)),
		y: int(math.Round(position.Y)),
		z: int(math.Round(position.Z)),
	}
}

// Snapshot is the observable state of one server, reconstructed from its
// packet trace. It implements the state a scenario condition is evaluated
// against.
type Snapshot struct {
	Blocks     map[blockPos]string
	Entities   map[string]scenario.Entity
	Pullbacks  int
	Tick       int
	Packets    []PacketRecord
	packetHits map[string]int
}

// BuildSnapshot folds a packet trace into the observable state of one server.
func BuildSnapshot(records []PacketRecord) *Snapshot {
	snapshot := &Snapshot{
		Blocks:     map[blockPos]string{},
		Entities:   map[string]scenario.Entity{},
		Packets:    records,
		packetHits: map[string]int{},
	}
	for _, record := range records {
		if record.Pullback {
			snapshot.Pullbacks++
		}
		if record.Tick > snapshot.Tick {
			snapshot.Tick = record.Tick
		}
		snapshot.packetHits[record.Key()]++
		if record.Direction != scenario.DirectionS2C {
			continue
		}
		if position, block, ok := blockUpdate(record); ok {
			snapshot.Blocks[toBlockPos(position)] = block
		}
		if id, entity, ok := entityUpdate(record); ok {
			snapshot.Entities[id] = entity
		}
	}
	return snapshot
}

// Block returns the block state recorded at one block position.
func (s *Snapshot) Block(position scenario.Vec3) (string, bool) {
	block, ok := s.Blocks[toBlockPos(position)]
	return block, ok
}

// Entity returns the recorded state of one entity.
func (s *Snapshot) Entity(id string) (scenario.Entity, bool) {
	entity, ok := s.Entities[id]
	return entity, ok
}

// PullbackCount returns how many pullbacks the client observed.
func (s *Snapshot) PullbackCount() int { return s.Pullbacks }

// MaxTick returns the highest tick the trace recorded.
func (s *Snapshot) MaxTick() int { return s.Tick }

// PacketCount returns how many packets of one direction and name the trace
// recorded.
func (s *Snapshot) PacketCount(direction, name string) int {
	normalized, err := scenario.NormalizeDirection(direction)
	if err != nil {
		normalized = strings.ToUpper(strings.TrimSpace(direction))
	}
	return s.packetHits[normalized+" "+name]
}

// ParseTraceFile reads one JSONL trace file and folds it into a snapshot. A
// missing file is an error; an empty file is an empty snapshot, which is what
// a scenario without bot actions produces.
func ParseTraceFile(path string) (*Snapshot, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read packet trace %s: %w", path, err)
	}
	records, err := ParsePacketTrace(data)
	if err != nil {
		return nil, fmt.Errorf("packet trace %s: %w", path, err)
	}
	return BuildSnapshot(records), nil
}

// blockUpdate extracts a block state update from one record.
func blockUpdate(record PacketRecord) (scenario.Vec3, string, bool) {
	switch strings.ToLower(record.Packet) {
	case "block_update", "block_change", "block_state", "block_set":
	default:
		return scenario.Vec3{}, "", false
	}
	position, ok := payloadPosition(record.Payload)
	if !ok {
		return scenario.Vec3{}, "", false
	}
	block, ok := payloadString(record.Payload, "block", "state", "blockState", "block_state")
	if !ok {
		return scenario.Vec3{}, "", false
	}
	return position, block, true
}

// entityUpdate extracts an entity position update from one record.
func entityUpdate(record PacketRecord) (string, scenario.Entity, bool) {
	switch strings.ToLower(record.Packet) {
	case "entity_position", "entity_move", "spawn_entity", "entity_teleport", "player_position":
	default:
		return "", scenario.Entity{}, false
	}
	position, ok := payloadPosition(record.Payload)
	if !ok {
		return "", scenario.Entity{}, false
	}
	id, ok := payloadString(record.Payload, "id", "entity", "entityId", "uuid")
	if !ok {
		if strings.EqualFold(record.Packet, "player_position") {
			id = "@player"
		} else {
			return "", scenario.Entity{}, false
		}
	}
	entityType, ok := payloadString(record.Payload, "type", "entityType")
	if !ok {
		if strings.EqualFold(record.Packet, "player_position") || id == "@player" {
			entityType = "minecraft:player"
		}
	}
	return id, scenario.Entity{ID: id, Type: entityType, Position: position}, true
}

// payloadPosition reads the position out of a packet payload. BloodCraft
// records it as an array, a "x,y,z" string or an object; all three decode to
// the same vector.
func payloadPosition(payload map[string]any) (scenario.Vec3, bool) {
	for _, key := range []string{"position", "pos", "location"} {
		raw, ok := payload[key]
		if !ok {
			continue
		}
		if position, ok := decodePosition(raw); ok {
			return position, true
		}
	}
	return scenario.Vec3{}, false
}

// decodePosition decodes one position value of any supported shape.
func decodePosition(raw any) (scenario.Vec3, bool) {
	switch value := raw.(type) {
	case []any:
		return decodePositionSlice(value)
	case []float64:
		if len(value) != 3 {
			return scenario.Vec3{}, false
		}
		return scenario.Vec3{X: value[0], Y: value[1], Z: value[2]}, true
	case string:
		position, err := scenario.ParseVec3(value)
		if err != nil {
			return scenario.Vec3{}, false
		}
		return position, true
	case map[string]any:
		x, okX := decodeNumber(value["x"])
		y, okY := decodeNumber(value["y"])
		z, okZ := decodeNumber(value["z"])
		if !okX || !okY || !okZ {
			return scenario.Vec3{}, false
		}
		return scenario.Vec3{X: x, Y: y, Z: z}, true
	default:
		return scenario.Vec3{}, false
	}
}

// decodePositionSlice decodes the array form of a position.
func decodePositionSlice(values []any) (scenario.Vec3, bool) {
	if len(values) != 3 {
		return scenario.Vec3{}, false
	}
	coordinates := make([]float64, 3)
	for i, value := range values {
		number, ok := decodeNumber(value)
		if !ok {
			return scenario.Vec3{}, false
		}
		coordinates[i] = number
	}
	return scenario.Vec3{X: coordinates[0], Y: coordinates[1], Z: coordinates[2]}, true
}

// decodeNumber decodes one JSON number.
func decodeNumber(raw any) (float64, bool) {
	switch value := raw.(type) {
	case float64:
		return value, true
	case float32:
		return float64(value), true
	case int:
		return float64(value), true
	case int64:
		return float64(value), true
	case json.Number:
		parsed, err := value.Float64()
		if err != nil {
			return 0, false
		}
		return parsed, true
	default:
		return 0, false
	}
}

// payloadString returns the first string field a payload carries.
func payloadString(payload map[string]any, keys ...string) (string, bool) {
	for _, key := range keys {
		raw, ok := payload[key]
		if !ok {
			continue
		}
		text, ok := raw.(string)
		if !ok || strings.TrimSpace(text) == "" {
			continue
		}
		return text, true
	}
	return "", false
}

// ErrMissingTrace reports a side that produced no trace at all.
var ErrMissingTrace = errors.New("packet trace is missing")
