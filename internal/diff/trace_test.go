package diff

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smile-minecraft/mc-dev-serve/internal/scenario"
)

const sampleTrace = `{"direction":"C2S","packet":"move_player","tick":1,"payload":{"position":[0,64,0]}}
{"direction":"S2C","packet":"player_position","tick":1,"payload":{"position":[0,64,0]}}
{"direction":"C2S","packet":"move_player","tick":2,"payload":{"position":[1,64,0]}}
{"direction":"S2C","packet":"player_position","tick":2,"payload":{"position":[0.5,64,0]}}
{"direction":"C2S","packet":"use_item_on","tick":3,"payload":{"position":[0,64,0],"block":"minecraft:stone"}}
{"direction":"S2C","packet":"block_update","tick":3,"payload":{"position":[0,64,0],"block":"minecraft:stone"}}
{"direction":"S2C","packet":"block_update","tick":4,"payload":{"position":{"x":0,"y":64,"z":0},"block":"minecraft:air"}}
{"direction":"S2C","packet":"entity_position","tick":5,"payload":{"id":"zombie-1","type":"minecraft:zombie","position":"4,64,4"}}
{"direction":"S2C","packet":"player_position","tick":6,"payload":{"position":[1,64,0]}}
{"direction":"S2C","packet":"pullback","tick":7,"payload":{"position":[1,64,0]}}
`

func TestParsePacketTrace(t *testing.T) {
	records, err := ParsePacketTrace([]byte(sampleTrace))
	if err != nil {
		t.Fatalf("ParsePacketTrace: %v", err)
	}
	if len(records) != 10 {
		t.Fatalf("records = %d, want 10", len(records))
	}
	if records[0].Direction != scenario.DirectionC2S || records[0].Packet != "move_player" || records[0].Tick != 1 {
		t.Fatalf("record 0 = %+v", records[0])
	}
	if records[0].Pullback {
		t.Fatalf("record 0 must not be a pullback: %+v", records[0])
	}
	if !records[3].Pullback {
		t.Fatalf("a position sync that disagrees with the client move must be a pullback: %+v", records[3])
	}
	if records[1].Pullback {
		t.Fatalf("an echo of the client position must not be a pullback: %+v", records[1])
	}
	if !records[9].Pullback {
		t.Fatalf("an explicit pullback packet must be flagged: %+v", records[9])
	}
	if records[8].Pullback {
		t.Fatalf("the sync back to the client position must not be a pullback: %+v", records[8])
	}
}

func TestParsePacketTraceRejectsBadLines(t *testing.T) {
	cases := map[string]string{
		"{": "trace line 1",
		`{"direction":"sideways","packet":"move"}`: "invalid packet direction",
		`{"direction":"C2S","packet":""}`:          "packet name is empty",
		`{"packet":"move"}`:                        "invalid packet direction",
	}
	for line, want := range cases {
		_, err := ParsePacketTrace([]byte(line))
		if err == nil {
			t.Fatalf("ParsePacketTrace(%q) should fail", line)
		}
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("ParsePacketTrace(%q) error = %v, want it to mention %q", line, err, want)
		}
	}
	if records, err := ParsePacketTrace([]byte("\n\n   \n")); err != nil || len(records) != 0 {
		t.Fatalf("blank trace = %v, %v", records, err)
	}
}

func TestBuildSnapshot(t *testing.T) {
	records, err := ParsePacketTrace([]byte(sampleTrace))
	if err != nil {
		t.Fatalf("ParsePacketTrace: %v", err)
	}
	snapshot := BuildSnapshot(records)
	if snapshot.PullbackCount() != 2 {
		t.Fatalf("pullbacks = %d, want 2", snapshot.PullbackCount())
	}
	if snapshot.MaxTick() != 7 {
		t.Fatalf("max tick = %d, want 7", snapshot.MaxTick())
	}
	if block, ok := snapshot.Block(scenario.Vec3{X: 0, Y: 64, Z: 0}); !ok || block != "minecraft:air" {
		t.Fatalf("block 0,64,0 = %q (%t), want the last update", block, ok)
	}
	entity, ok := snapshot.Entity("zombie-1")
	if !ok || entity.Type != "minecraft:zombie" || entity.Position != (scenario.Vec3{X: 4, Y: 64, Z: 4}) {
		t.Fatalf("zombie-1 = %+v (%t)", entity, ok)
	}
	player, ok := snapshot.Entity("@player")
	if !ok || player.Type != "minecraft:player" || player.Position != (scenario.Vec3{X: 1, Y: 64, Z: 0}) {
		t.Fatalf("@player = %+v (%t)", player, ok)
	}
	if got := snapshot.PacketCount(scenario.DirectionC2S, "move_player"); got != 2 {
		t.Fatalf("C2S move_player count = %d, want 2", got)
	}
	if got := snapshot.PacketCount("s2c", "block_update"); got != 2 {
		t.Fatalf("S2C block_update count = %d, want 2", got)
	}
	if got := snapshot.PacketCount(scenario.DirectionS2C, "nope"); got != 0 {
		t.Fatalf("unknown packet count = %d, want 0", got)
	}
}

func TestParseTraceFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "trace.jsonl")
	if err := os.WriteFile(path, []byte(sampleTrace), 0o644); err != nil {
		t.Fatalf("write trace: %v", err)
	}
	snapshot, err := ParseTraceFile(path)
	if err != nil {
		t.Fatalf("ParseTraceFile: %v", err)
	}
	if snapshot.PullbackCount() != 2 {
		t.Fatalf("pullbacks = %d, want 2", snapshot.PullbackCount())
	}
	if _, err := ParseTraceFile(filepath.Join(dir, "missing.jsonl")); err == nil {
		t.Fatal("expected an error for a missing trace")
	}
	empty := filepath.Join(dir, "empty.jsonl")
	if err := os.WriteFile(empty, nil, 0o644); err != nil {
		t.Fatalf("write empty trace: %v", err)
	}
	snapshot, err = ParseTraceFile(empty)
	if err != nil || len(snapshot.Packets) != 0 {
		t.Fatalf("empty trace = %+v, %v", snapshot, err)
	}
}

func TestDecodePositionShapes(t *testing.T) {
	cases := []struct {
		payload map[string]any
		want    scenario.Vec3
		ok      bool
	}{
		{map[string]any{"position": []any{1.0, 2.0, 3.0}}, scenario.Vec3{X: 1, Y: 2, Z: 3}, true},
		{map[string]any{"pos": []float64{1, 2, 3}}, scenario.Vec3{X: 1, Y: 2, Z: 3}, true},
		{map[string]any{"position": "1,2,3"}, scenario.Vec3{X: 1, Y: 2, Z: 3}, true},
		{map[string]any{"position": map[string]any{"x": 1.0, "y": 2.0, "z": 3.0}}, scenario.Vec3{X: 1, Y: 2, Z: 3}, true},
		{map[string]any{"position": []any{1.0, 2.0}}, scenario.Vec3{}, false},
		{map[string]any{"position": 7.0}, scenario.Vec3{}, false},
		{map[string]any{}, scenario.Vec3{}, false},
	}
	for _, testCase := range cases {
		got, ok := payloadPosition(testCase.payload)
		if ok != testCase.ok || got != testCase.want {
			t.Fatalf("payloadPosition(%v) = %+v (%t), want %+v (%t)", testCase.payload, got, ok, testCase.want, testCase.ok)
		}
	}
}

func TestIsExplicitPullback(t *testing.T) {
	cases := []struct {
		packet  string
		payload map[string]any
		want    bool
	}{
		{"player_pullback", nil, true},
		{"position", map[string]any{"pullback": true}, true},
		{"position", map[string]any{"reason": "pullback"}, true},
		{"position", map[string]any{"pullback": false}, false},
		{"position", map[string]any{"reason": "teleport"}, false},
		{"move_player", nil, false},
	}
	for _, testCase := range cases {
		if got := isExplicitPullback(testCase.packet, testCase.payload); got != testCase.want {
			t.Fatalf("isExplicitPullback(%q, %v) = %t, want %t", testCase.packet, testCase.payload, got, testCase.want)
		}
	}
}
