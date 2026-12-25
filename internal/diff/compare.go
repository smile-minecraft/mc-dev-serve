package diff

import (
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/smile-minecraft/mc-dev-serve/internal/scenario"
)

// Diff kinds reported by the comparator.
const (
	DiffBlock     = "block"
	DiffEntity    = "entity"
	DiffPullback  = "pullback"
	DiffPacket    = "packet"
	DiffCondition = "condition"
)

// payloadEpsilon is the numeric tolerance used when two packet payloads are
// compared, so a float that survives a JSON round trip does not read as a
// difference.
const payloadEpsilon = 1e-6

// BlockDiff is one block state that differs between the two servers.
type BlockDiff struct {
	Position scenario.Vec3 `json:"position"`
	Oracle   string        `json:"oracle"`
	Target   string        `json:"target"`
}

// EntityDiff is one entity whose state differs between the two servers.
type EntityDiff struct {
	ID             string         `json:"id"`
	Type           string         `json:"type,omitempty"`
	OraclePosition *scenario.Vec3 `json:"oraclePosition,omitempty"`
	TargetPosition *scenario.Vec3 `json:"targetPosition,omitempty"`
	Distance       float64        `json:"distance"`
	Tolerance      float64        `json:"tolerance"`
	Reason         string         `json:"reason"`
}

// PullbackDiff compares how often each server pulled the client back.
type PullbackDiff struct {
	Oracle int `json:"oracle"`
	Target int `json:"target"`
	Delta  int `json:"delta"`
}

// PacketDiff is one difference in the C2S or S2C packet stream.
type PacketDiff struct {
	Direction     string         `json:"direction,omitempty"`
	Packet        string         `json:"packet,omitempty"`
	Tick          int            `json:"tick,omitempty"`
	Reason        string         `json:"reason"`
	OracleCount   int            `json:"oracleCount,omitempty"`
	TargetCount   int            `json:"targetCount,omitempty"`
	OraclePayload map[string]any `json:"oraclePayload,omitempty"`
	TargetPayload map[string]any `json:"targetPayload,omitempty"`
	Detail        string         `json:"detail,omitempty"`
}

// ConditionDiff is one scenario condition the two servers did not satisfy.
type ConditionDiff struct {
	Source          string `json:"source"`
	Condition       string `json:"condition"`
	Step            string `json:"step,omitempty"`
	OracleSatisfied bool   `json:"oracleSatisfied"`
	TargetSatisfied bool   `json:"targetSatisfied"`
	Reason          string `json:"reason"`
}

// Diff is one entry of the ranked difference list. Exactly one of the typed
// fields is set, which keeps the JSON report readable and the summary line
// self-contained.
type Diff struct {
	Kind      string         `json:"kind"`
	Summary   string         `json:"summary"`
	Block     *BlockDiff     `json:"block,omitempty"`
	Entity    *EntityDiff    `json:"entity,omitempty"`
	Pullback  *PullbackDiff  `json:"pullback,omitempty"`
	Packet    *PacketDiff    `json:"packet,omitempty"`
	Condition *ConditionDiff `json:"condition,omitempty"`
}

// Counts is the number of differences per category.
type Counts struct {
	Blocks     int `json:"blocks"`
	Entities   int `json:"entities"`
	Pullbacks  int `json:"pullbacks"`
	Packets    int `json:"packets"`
	Conditions int `json:"conditions"`
	Total      int `json:"total"`
}

// Add accumulates one counts value into another.
func (c *Counts) Add(other Counts) {
	c.Blocks += other.Blocks
	c.Entities += other.Entities
	c.Pullbacks += other.Pullbacks
	c.Packets += other.Packets
	c.Conditions += other.Conditions
	c.Total += other.Total
}

// Compare diffs the observable state of the target server against the oracle.
// The tolerance bounds what is still reported as a difference: a block state
// must match exactly, an entity may drift by Tolerance.Position blocks, the
// pullback counts may differ by Tolerance.Pullbacks and the packet stream may
// carry up to Tolerance.Packets differences before any of them is reported.
func Compare(oracle, target *Snapshot, tolerance scenario.Tolerance) ([]Diff, Counts) {
	diffs := []Diff{}
	counts := Counts{}
	if oracle == nil {
		oracle = &Snapshot{Blocks: map[blockPos]string{}, Entities: map[string]scenario.Entity{}}
	}
	if target == nil {
		target = &Snapshot{Blocks: map[blockPos]string{}, Entities: map[string]scenario.Entity{}}
	}

	for _, diff := range compareBlocks(oracle, target) {
		diffs = append(diffs, diff)
		counts.Blocks++
	}
	for _, diff := range compareEntities(oracle, target, tolerance) {
		diffs = append(diffs, diff)
		counts.Entities++
	}
	if diff, ok := comparePullbacks(oracle, target, tolerance); ok {
		diffs = append(diffs, diff)
		counts.Pullbacks++
	}
	packetDiffs := comparePackets(oracle.Packets, target.Packets)
	if len(packetDiffs) > tolerance.Packets {
		for _, diff := range packetDiffs {
			diffs = append(diffs, diff)
			counts.Packets++
		}
	}
	counts.Total = counts.Blocks + counts.Entities + counts.Pullbacks + counts.Packets + counts.Conditions
	return diffs, counts
}

// compareBlocks reports every block position whose state differs.
func compareBlocks(oracle, target *Snapshot) []Diff {
	positions := map[blockPos]bool{}
	for position := range oracle.Blocks {
		positions[position] = true
	}
	for position := range target.Blocks {
		positions[position] = true
	}
	ordered := make([]blockPos, 0, len(positions))
	for position := range positions {
		ordered = append(ordered, position)
	}
	sort.Slice(ordered, func(i, j int) bool {
		left, right := ordered[i], ordered[j]
		if left.x != right.x {
			return left.x < right.x
		}
		if left.y != right.y {
			return left.y < right.y
		}
		return left.z < right.z
	})

	diffs := []Diff{}
	for _, position := range ordered {
		oracleBlock, oracleOK := oracle.Blocks[position]
		targetBlock, targetOK := target.Blocks[position]
		if oracleOK == targetOK && oracleBlock == targetBlock {
			continue
		}
		if !oracleOK && !targetOK {
			continue
		}
		diff := BlockDiff{
			Position: scenario.Vec3{X: float64(position.x), Y: float64(position.y), Z: float64(position.z)},
			Oracle:   blockLabel(oracleBlock, oracleOK),
			Target:   blockLabel(targetBlock, targetOK),
		}
		diffs = append(diffs, Diff{
			Kind:    DiffBlock,
			Summary: fmt.Sprintf("block %s differs: oracle %s, target %s", diff.Position, diff.Oracle, diff.Target),
			Block:   &diff,
		})
	}
	return diffs
}

// blockLabel renders a block state, marking a position the server never
// reported.
func blockLabel(block string, ok bool) string {
	if !ok {
		return "<missing>"
	}
	return block
}

// compareEntities reports every entity whose position or type differs.
func compareEntities(oracle, target *Snapshot, tolerance scenario.Tolerance) []Diff {
	ids := map[string]bool{}
	for id := range oracle.Entities {
		ids[id] = true
	}
	for id := range target.Entities {
		ids[id] = true
	}
	ordered := make([]string, 0, len(ids))
	for id := range ids {
		ordered = append(ordered, id)
	}
	sort.Strings(ordered)

	diffs := []Diff{}
	for _, id := range ordered {
		oracleEntity, oracleOK := oracle.Entities[id]
		targetEntity, targetOK := target.Entities[id]
		switch {
		case !oracleOK:
			position := targetEntity.Position
			diff := EntityDiff{
				ID: id, Type: targetEntity.Type, TargetPosition: &position,
				Tolerance: tolerance.Position, Reason: "missing-in-oracle",
			}
			diffs = append(diffs, Diff{
				Kind:    DiffEntity,
				Summary: fmt.Sprintf("entity %s is missing in the oracle (target %s)", id, position),
				Entity:  &diff,
			})
		case !targetOK:
			position := oracleEntity.Position
			diff := EntityDiff{
				ID: id, Type: oracleEntity.Type, OraclePosition: &position,
				Tolerance: tolerance.Position, Reason: "missing-in-target",
			}
			diffs = append(diffs, Diff{
				Kind:    DiffEntity,
				Summary: fmt.Sprintf("entity %s is missing in the target (oracle %s)", id, position),
				Entity:  &diff,
			})
		default:
			if oracleEntity.Type != targetEntity.Type {
				oraclePosition, targetPosition := oracleEntity.Position, targetEntity.Position
				diff := EntityDiff{
					ID: id, Type: oracleEntity.Type,
					OraclePosition: &oraclePosition, TargetPosition: &targetPosition,
					Distance:  oraclePosition.Distance(targetPosition),
					Tolerance: tolerance.Position, Reason: "type-mismatch",
				}
				diffs = append(diffs, Diff{
					Kind: DiffEntity,
					Summary: fmt.Sprintf("entity %s has type %s on the oracle and %s on the target",
						id, oracleEntity.Type, targetEntity.Type),
					Entity: &diff,
				})
				continue
			}
			distance := oracleEntity.Position.Distance(targetEntity.Position)
			if distance <= tolerance.Position {
				continue
			}
			oraclePosition, targetPosition := oracleEntity.Position, targetEntity.Position
			diff := EntityDiff{
				ID: id, Type: oracleEntity.Type,
				OraclePosition: &oraclePosition, TargetPosition: &targetPosition,
				Distance: distance, Tolerance: tolerance.Position, Reason: "position-drift",
			}
			diffs = append(diffs, Diff{
				Kind: DiffEntity,
				Summary: fmt.Sprintf("entity %s drifted %.3f blocks (oracle %s, target %s, tolerance %.3f)",
					id, distance, oraclePosition, targetPosition, tolerance.Position),
				Entity: &diff,
			})
		}
	}
	return diffs
}

// comparePullbacks reports a pullback count difference beyond tolerance.
func comparePullbacks(oracle, target *Snapshot, tolerance scenario.Tolerance) (Diff, bool) {
	delta := target.Pullbacks - oracle.Pullbacks
	if absolute(delta) <= tolerance.Pullbacks {
		return Diff{}, false
	}
	diff := PullbackDiff{Oracle: oracle.Pullbacks, Target: target.Pullbacks, Delta: delta}
	return Diff{
		Kind: DiffPullback,
		Summary: fmt.Sprintf("pullbacks differ: oracle %d, target %d (delta %+d, tolerance %d)",
			diff.Oracle, diff.Target, diff.Delta, tolerance.Pullbacks),
		Pullback: &diff,
	}, true
}

// comparePackets diffs the C2S and S2C streams of both servers.
func comparePackets(oracle, target []PacketRecord) []Diff {
	diffs := []Diff{}
	oracleCounts := map[string]int{}
	targetCounts := map[string]int{}
	for _, record := range oracle {
		oracleCounts[record.Key()]++
	}
	for _, record := range target {
		targetCounts[record.Key()]++
	}

	keys := map[string]bool{}
	for key := range oracleCounts {
		keys[key] = true
	}
	for key := range targetCounts {
		keys[key] = true
	}
	ordered := make([]string, 0, len(keys))
	for key := range keys {
		ordered = append(ordered, key)
	}
	sort.Strings(ordered)

	balanced := true
	for _, key := range ordered {
		direction, packet, _ := strings.Cut(key, " ")
		oracleCount, targetCount := oracleCounts[key], targetCounts[key]
		switch {
		case oracleCount > targetCount:
			balanced = false
			diff := PacketDiff{
				Direction: direction, Packet: packet, Reason: "missing-in-target",
				OracleCount: oracleCount, TargetCount: targetCount,
			}
			diffs = append(diffs, Diff{
				Kind: DiffPacket,
				Summary: fmt.Sprintf("packet %s %s: oracle sent %d, target sent %d",
					direction, packet, oracleCount, targetCount),
				Packet: &diff,
			})
		case targetCount > oracleCount:
			balanced = false
			diff := PacketDiff{
				Direction: direction, Packet: packet, Reason: "extra-in-target",
				OracleCount: oracleCount, TargetCount: targetCount,
			}
			diffs = append(diffs, Diff{
				Kind: DiffPacket,
				Summary: fmt.Sprintf("packet %s %s: oracle sent %d, target sent %d",
					direction, packet, oracleCount, targetCount),
				Packet: &diff,
			})
		}
	}

	// Payload comparison only pairs the records of packets both servers sent
	// the same number of times, so a count difference is not reported twice.
	oracleByKey := map[string][]PacketRecord{}
	targetByKey := map[string][]PacketRecord{}
	for _, record := range oracle {
		oracleByKey[record.Key()] = append(oracleByKey[record.Key()], record)
	}
	for _, record := range target {
		targetByKey[record.Key()] = append(targetByKey[record.Key()], record)
	}
	for _, key := range ordered {
		if oracleCounts[key] != targetCounts[key] || oracleCounts[key] == 0 {
			continue
		}
		direction, packet, _ := strings.Cut(key, " ")
		if statePacket(packet) {
			// The payload of a state packet is compared by the block, entity
			// or pullback comparator, which knows the scenario tolerance, so
			// the stream comparator would only repeat the same difference.
			continue
		}
		oracleRecords, targetRecords := oracleByKey[key], targetByKey[key]
		for i := range oracleRecords {
			if payloadEqual(oracleRecords[i].Payload, targetRecords[i].Payload) {
				continue
			}
			diff := PacketDiff{
				Direction: direction, Packet: packet, Tick: targetRecords[i].Tick,
				Reason:        "payload-mismatch",
				OracleCount:   oracleCounts[key],
				TargetCount:   targetCounts[key],
				OraclePayload: oracleRecords[i].Payload,
				TargetPayload: targetRecords[i].Payload,
			}
			diffs = append(diffs, Diff{
				Kind: DiffPacket,
				Summary: fmt.Sprintf("packet %s %s carries a different payload at tick %d",
					direction, packet, targetRecords[i].Tick),
				Packet: &diff,
			})
		}
	}

	if balanced {
		if index := firstSequenceDifference(oracle, target); index >= 0 {
			oracleRecord := oracle[index]
			targetRecord := target[index]
			diff := PacketDiff{
				Direction: oracleRecord.Direction, Packet: oracleRecord.Packet, Tick: oracleRecord.Tick,
				Reason: "sequence-mismatch",
				Detail: fmt.Sprintf("position %d: oracle %s, target %s", index, oracleRecord.Key(), targetRecord.Key()),
			}
			diffs = append(diffs, Diff{
				Kind: DiffPacket,
				Summary: fmt.Sprintf("packet sequence differs at position %d: oracle %s, target %s",
					index, oracleRecord.Key(), targetRecord.Key()),
				Packet: &diff,
			})
		}
	}
	return diffs
}

// statePackets are the packets whose payload carries observable world state.
// Their payloads are compared by the dedicated block, entity and pullback
// comparators, so the packet stream comparator only reports their counts and
// their position in the stream.
var statePackets = map[string]bool{
	"block_update":    true,
	"entity_position": true,
	"pullback":        true,
}

// statePacket reports whether a packet name carries observable world state.
func statePacket(packet string) bool { return statePackets[packet] }

// firstSequenceDifference returns the first index where two traces diverge, or
// -1 when they carry the same packets in the same order.
func firstSequenceDifference(oracle, target []PacketRecord) int {
	limit := len(oracle)
	if len(target) < limit {
		limit = len(target)
	}
	for i := 0; i < limit; i++ {
		if oracle[i].Key() != target[i].Key() {
			return i
		}
	}
	if len(oracle) != len(target) {
		return limit
	}
	return -1
}

// payloadEqual compares two packet payloads with a numeric epsilon.
func payloadEqual(left, right map[string]any) bool {
	if len(left) != len(right) {
		return false
	}
	for key, leftValue := range left {
		rightValue, ok := right[key]
		if !ok || !valueEqual(leftValue, rightValue) {
			return false
		}
	}
	return true
}

// valueEqual compares two decoded JSON values.
func valueEqual(left, right any) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	if leftNumber, ok := decodeNumber(left); ok {
		rightNumber, ok := decodeNumber(right)
		if !ok {
			return false
		}
		return math.Abs(leftNumber-rightNumber) <= payloadEpsilon
	}
	switch leftValue := left.(type) {
	case string:
		rightValue, ok := right.(string)
		return ok && leftValue == rightValue
	case bool:
		rightValue, ok := right.(bool)
		return ok && leftValue == rightValue
	case []any:
		rightValue, ok := right.([]any)
		if !ok || len(rightValue) != len(leftValue) {
			return false
		}
		for i := range leftValue {
			if !valueEqual(leftValue[i], rightValue[i]) {
				return false
			}
		}
		return true
	case map[string]any:
		rightValue, ok := right.(map[string]any)
		return ok && payloadEqual(leftValue, rightValue)
	default:
		return false
	}
}

// absolute returns the magnitude of an integer.
func absolute(value int) int {
	if value < 0 {
		return -value
	}
	return value
}
