package diff

import (
	"strings"
	"testing"

	"github.com/smile-minecraft/mc-dev-serve/internal/scenario"
)

// snapshotOf builds a snapshot from JSONL trace lines.
func snapshotOf(t *testing.T, lines ...string) *Snapshot {
	t.Helper()
	records, err := ParsePacketTrace([]byte(strings.Join(lines, "\n")))
	if err != nil {
		t.Fatalf("ParsePacketTrace: %v", err)
	}
	return BuildSnapshot(records)
}

// strictTolerance accepts no drift at all.
func strictTolerance() scenario.Tolerance {
	return scenario.Tolerance{Position: 0.1, Pullbacks: 0, Packets: 0}
}

func TestCompareIdenticalTraces(t *testing.T) {
	lines := []string{
		`{"direction":"C2S","packet":"move_player","tick":1,"payload":{"position":[0,64,0]}}`,
		`{"direction":"S2C","packet":"player_position","tick":1,"payload":{"position":[0,64,0]}}`,
		`{"direction":"S2C","packet":"block_update","tick":2,"payload":{"position":[0,64,0],"block":"minecraft:stone"}}`,
	}
	oracle := snapshotOf(t, lines...)
	target := snapshotOf(t, lines...)
	diffs, counts := Compare(oracle, target, strictTolerance())
	if len(diffs) != 0 || counts.Total != 0 {
		t.Fatalf("diffs = %v, counts = %+v", diffs, counts)
	}
}

func TestCompareBlocks(t *testing.T) {
	oracle := snapshotOf(t,
		`{"direction":"S2C","packet":"block_update","tick":1,"payload":{"position":[0,64,0],"block":"minecraft:stone"}}`,
	)
	target := snapshotOf(t,
		`{"direction":"S2C","packet":"block_update","tick":1,"payload":{"position":[0,64,0],"block":"minecraft:air"}}`,
	)
	diffs, counts := Compare(oracle, target, strictTolerance())
	if counts.Blocks != 1 || counts.Total != 1 {
		t.Fatalf("counts = %+v", counts)
	}
	if diffs[0].Kind != DiffBlock || diffs[0].Block == nil {
		t.Fatalf("diff = %+v", diffs[0])
	}
	if diffs[0].Block.Oracle != "minecraft:stone" || diffs[0].Block.Target != "minecraft:air" {
		t.Fatalf("block diff = %+v", diffs[0].Block)
	}
	if diffs[0].Block.Position != (scenario.Vec3{Y: 64}) {
		t.Fatalf("block position = %+v", diffs[0].Block.Position)
	}
	if !strings.Contains(diffs[0].Summary, "block 0,64,0 differs") {
		t.Fatalf("summary = %q", diffs[0].Summary)
	}

	// A block only one server reported is a difference too.
	twoBlocks := snapshotOf(t,
		`{"direction":"S2C","packet":"block_update","tick":1,"payload":{"position":[0,64,0],"block":"minecraft:stone"}}`,
		`{"direction":"S2C","packet":"block_update","tick":1,"payload":{"position":[1,64,0],"block":"minecraft:stone"}}`,
	)
	diffs, counts = Compare(twoBlocks, oracle, strictTolerance())
	if counts.Blocks != 1 || diffs[0].Block.Target != "<missing>" || diffs[0].Block.Oracle != "minecraft:stone" {
		t.Fatalf("counts = %+v, diffs = %v", counts, diffs)
	}
}

func TestCompareEntityPositionDrift(t *testing.T) {
	oracle := snapshotOf(t,
		`{"direction":"S2C","packet":"entity_position","tick":1,"payload":{"id":"zombie-1","type":"minecraft:zombie","position":[0,64,0]}}`,
	)
	close := snapshotOf(t,
		`{"direction":"S2C","packet":"entity_position","tick":1,"payload":{"id":"zombie-1","type":"minecraft:zombie","position":[0.05,64,0]}}`,
	)
	if diffs, counts := Compare(oracle, close, strictTolerance()); counts.Entities != 0 || len(diffs) != 0 {
		t.Fatalf("a drift inside the tolerance must not be reported: %v", diffs)
	}

	far := snapshotOf(t,
		`{"direction":"S2C","packet":"entity_position","tick":1,"payload":{"id":"zombie-1","type":"minecraft:zombie","position":[0.5,64,0]}}`,
	)
	diffs, counts := Compare(oracle, far, strictTolerance())
	if counts.Entities != 1 {
		t.Fatalf("counts = %+v", counts)
	}
	if diffs[0].Kind != DiffEntity || diffs[0].Entity.Reason != "position-drift" {
		t.Fatalf("diff = %+v", diffs[0])
	}
	if diffs[0].Entity.Distance < 0.49 || diffs[0].Entity.Distance > 0.51 {
		t.Fatalf("distance = %v, want 0.5", diffs[0].Entity.Distance)
	}
}

func TestCompareEntityMissingAndTypeMismatch(t *testing.T) {
	oracle := snapshotOf(t,
		`{"direction":"S2C","packet":"entity_position","tick":1,"payload":{"id":"zombie-1","type":"minecraft:zombie","position":[0,64,0]}}`,
	)
	target := snapshotOf(t,
		`{"direction":"S2C","packet":"entity_position","tick":1,"payload":{"id":"skeleton-1","type":"minecraft:skeleton","position":[0,64,0]}}`,
	)
	diffs, counts := Compare(oracle, target, strictTolerance())
	if counts.Entities != 2 {
		t.Fatalf("counts = %+v", counts)
	}
	reasons := map[string]bool{}
	for _, diff := range diffs {
		reasons[diff.Entity.Reason] = true
	}
	if !reasons["missing-in-target"] || !reasons["missing-in-oracle"] {
		t.Fatalf("reasons = %v", reasons)
	}

	otherType := snapshotOf(t,
		`{"direction":"S2C","packet":"entity_position","tick":1,"payload":{"id":"zombie-1","type":"minecraft:skeleton","position":[0,64,0]}}`,
	)
	diffs, counts = Compare(oracle, otherType, strictTolerance())
	if counts.Entities != 1 || diffs[0].Entity.Reason != "type-mismatch" {
		t.Fatalf("counts = %+v, diffs = %v", counts, diffs)
	}
}

func TestComparePullbacks(t *testing.T) {
	oracle := snapshotOf(t,
		`{"direction":"C2S","packet":"move_player","tick":1,"payload":{"position":[0,64,0]}}`,
		`{"direction":"S2C","packet":"pullback","tick":2,"payload":{"position":[0,64,0]}}`,
	)
	target := snapshotOf(t,
		`{"direction":"C2S","packet":"move_player","tick":1,"payload":{"position":[0,64,0]}}`,
		`{"direction":"S2C","packet":"pullback","tick":2,"payload":{"position":[0,64,0]}}`,
		`{"direction":"S2C","packet":"pullback","tick":3,"payload":{"position":[0,64,0]}}`,
	)
	diffs, counts := Compare(oracle, target, strictTolerance())
	if counts.Pullbacks != 1 {
		t.Fatalf("counts = %+v", counts)
	}
	if diffs[0].Kind != DiffPullback || diffs[0].Pullback.Delta != 1 || diffs[0].Pullback.Oracle != 1 {
		t.Fatalf("diff = %+v", diffs[0].Pullback)
	}

	// A tolerance of one pullback absorbs the difference.
	if _, counts := Compare(oracle, target, scenario.Tolerance{Position: 0.1, Pullbacks: 1}); counts.Pullbacks != 0 {
		t.Fatalf("counts = %+v, want the pullback difference to be absorbed", counts)
	}
}

func TestComparePacketStreams(t *testing.T) {
	oracle := snapshotOf(t,
		`{"direction":"C2S","packet":"move_player","tick":1}`,
		`{"direction":"S2C","packet":"set_slot","tick":2,"payload":{"slot":5,"item":"minecraft:stone"}}`,
	)
	missing := snapshotOf(t,
		`{"direction":"C2S","packet":"move_player","tick":1}`,
	)
	diffs, counts := Compare(oracle, missing, strictTolerance())
	if counts.Packets != 1 {
		t.Fatalf("counts = %+v", counts)
	}
	if diffs[0].Packet.Reason != "missing-in-target" || diffs[0].Packet.Packet != "set_slot" {
		t.Fatalf("diff = %+v", diffs[0].Packet)
	}

	extra := snapshotOf(t,
		`{"direction":"C2S","packet":"move_player","tick":1}`,
		`{"direction":"S2C","packet":"set_slot","tick":2,"payload":{"slot":5,"item":"minecraft:stone"}}`,
		`{"direction":"S2C","packet":"keep_alive","tick":3}`,
	)
	diffs, counts = Compare(oracle, extra, strictTolerance())
	if counts.Packets != 1 || diffs[0].Packet.Reason != "extra-in-target" {
		t.Fatalf("counts = %+v, diffs = %v", counts, diffs)
	}

	// The tolerance absorbs a small number of packet differences.
	if _, counts := Compare(oracle, extra, scenario.Tolerance{Position: 0.1, Packets: 1}); counts.Packets != 0 {
		t.Fatalf("counts = %+v, want the packet difference to be absorbed", counts)
	}
}

func TestComparePacketPayloads(t *testing.T) {
	// The payload of a protocol packet is compared field by field. The payload
	// of a state packet belongs to the block, entity and pullback comparators.
	oracle := snapshotOf(t,
		`{"direction":"S2C","packet":"set_slot","tick":2,"payload":{"slot":5,"item":"minecraft:stone"}}`,
	)
	target := snapshotOf(t,
		`{"direction":"S2C","packet":"set_slot","tick":2,"payload":{"slot":5,"item":"minecraft:cobblestone"}}`,
	)
	diffs, counts := Compare(oracle, target, strictTolerance())
	if counts.Packets != 1 || diffs[0].Packet.Reason != "payload-mismatch" {
		t.Fatalf("counts = %+v, diffs = %v", counts, diffs)
	}
	if diffs[0].Packet.OraclePayload["item"] != "minecraft:stone" {
		t.Fatalf("oracle payload = %v", diffs[0].Packet.OraclePayload)
	}

	// Numeric noise below the epsilon is not a difference.
	position := snapshotOf(t,
		`{"direction":"S2C","packet":"player_position","tick":3,"payload":{"position":[0,64,0]}}`,
	)
	noisy := snapshotOf(t,
		`{"direction":"S2C","packet":"player_position","tick":3,"payload":{"position":[0.0000001,64,0]}}`,
	)
	if _, counts := Compare(position, noisy, strictTolerance()); counts.Packets != 0 {
		t.Fatalf("counts = %+v, want the payload noise to be ignored", counts)
	}

	// A state packet whose payload differs is reported by its own comparator,
	// not by the packet stream.
	stone := snapshotOf(t,
		`{"direction":"S2C","packet":"block_update","tick":2,"payload":{"position":[0,64,0],"block":"minecraft:stone"}}`,
	)
	cobble := snapshotOf(t,
		`{"direction":"S2C","packet":"block_update","tick":2,"payload":{"position":[0,64,0],"block":"minecraft:cobblestone"}}`,
	)
	if _, counts := Compare(stone, cobble, strictTolerance()); counts.Packets != 0 || counts.Blocks != 1 {
		t.Fatalf("counts = %+v, want only the block difference", counts)
	}
}

func TestComparePacketSequence(t *testing.T) {
	oracle := snapshotOf(t,
		`{"direction":"C2S","packet":"alpha","tick":1}`,
		`{"direction":"C2S","packet":"beta","tick":2}`,
	)
	target := snapshotOf(t,
		`{"direction":"C2S","packet":"beta","tick":2}`,
		`{"direction":"C2S","packet":"alpha","tick":1}`,
	)
	diffs, counts := Compare(oracle, target, strictTolerance())
	if counts.Packets != 1 || diffs[0].Packet.Reason != "sequence-mismatch" {
		t.Fatalf("counts = %+v, diffs = %v", counts, diffs)
	}
	if !strings.Contains(diffs[0].Summary, "sequence differs at position 0") {
		t.Fatalf("summary = %q", diffs[0].Summary)
	}
}

func TestCompareCountsEveryCategory(t *testing.T) {
	oracle := snapshotOf(t,
		`{"direction":"C2S","packet":"move_player","tick":1,"payload":{"position":[0,64,0]}}`,
		`{"direction":"S2C","packet":"block_update","tick":1,"payload":{"position":[0,64,0],"block":"minecraft:stone"}}`,
		`{"direction":"S2C","packet":"entity_position","tick":1,"payload":{"id":"zombie-1","type":"minecraft:zombie","position":[0,64,0]}}`,
	)
	target := snapshotOf(t,
		`{"direction":"C2S","packet":"move_player","tick":1,"payload":{"position":[0,64,0]}}`,
		`{"direction":"S2C","packet":"block_update","tick":1,"payload":{"position":[0,64,0],"block":"minecraft:air"}}`,
		`{"direction":"S2C","packet":"entity_position","tick":1,"payload":{"id":"zombie-1","type":"minecraft:zombie","position":[4,64,0]}}`,
		`{"direction":"S2C","packet":"pullback","tick":2,"payload":{"position":[0,64,0]}}`,
	)
	diffs, counts := Compare(oracle, target, strictTolerance())
	// The block state, the entity position and the pullback count each get
	// their own difference, and the packet stream reports the extra pullback
	// packet the oracle never sent.
	if counts.Blocks != 1 || counts.Entities != 1 || counts.Pullbacks != 1 || counts.Packets != 1 {
		t.Fatalf("counts = %+v", counts)
	}
	if counts.Total != len(diffs) {
		t.Fatalf("total = %d, diffs = %d", counts.Total, len(diffs))
	}
}

func TestCountsAdd(t *testing.T) {
	counts := Counts{Blocks: 1, Packets: 2, Total: 3}
	counts.Add(Counts{Blocks: 2, Conditions: 1, Total: 3})
	if counts.Blocks != 3 || counts.Packets != 2 || counts.Conditions != 1 || counts.Total != 6 {
		t.Fatalf("counts = %+v", counts)
	}
}
