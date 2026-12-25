package api

import (
	"encoding/json"
	"testing"
)

func TestInstancePathBuilders(t *testing.T) {
	if got := InstancePath("paper-1"); got != "/api/v1/instances/paper-1" {
		t.Fatalf("InstancePath = %q", got)
	}
	if got := InstanceActionPath("paper-1", InstanceResetAction); got != "/api/v1/instances/paper-1/reset" {
		t.Fatalf("InstanceActionPath = %q", got)
	}
	if got := InstanceActionPath("paper-1", InstanceDeployAction); got != "/api/v1/instances/paper-1/deploy" {
		t.Fatalf("InstanceActionPath = %q", got)
	}
	if got := InstanceActionPath("paper-1", InstanceStopAction); got != "/api/v1/instances/paper-1/stop" {
		t.Fatalf("InstanceActionPath = %q", got)
	}
}

func TestNormalizeAction(t *testing.T) {
	if got := NormalizeAction("  Deploy "); got != InstanceDeployAction {
		t.Fatalf("NormalizeAction = %q", got)
	}
	if got := NormalizeAction(""); got != "" {
		t.Fatalf("NormalizeAction = %q", got)
	}
}

func TestInstanceViewJSONRoundTrip(t *testing.T) {
	view := InstanceView{
		ID:            "paper-1",
		Core:          "paper",
		Version:       "1.21.4",
		State:         InstanceStateRunning,
		Port:          25565,
		RconPort:      25575,
		Directory:     "/work/paper-1",
		Seed:          "123456789",
		PID:           4242,
		Quota:         ResourceQuota{MemoryMB: 1024, CPUs: 2, JVMArgs: []string{"-Xmx1024M"}},
		Metrics:       InstanceMetrics{PID: 4242, CPUPercent: 1.5, RAMBytes: 1024, RAMMB: 0.001},
		LastRestoreMs: 12.5,
	}
	data, err := json.Marshal(view)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var decoded InstanceView
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if decoded.ID != view.ID || decoded.Quota.MemoryMB != 1024 || decoded.Quota.CPUs != 2 {
		t.Fatalf("decoded = %+v", decoded)
	}
	if decoded.LastRestoreMs != 12.5 || decoded.Metrics.PID != 4242 {
		t.Fatalf("decoded = %+v", decoded)
	}

	// The request keeps the deterministic overrides optional.
	online := true
	req := StartInstanceRequest{Core: "paper", World: &WorldOptions{OnlineMode: &online}}
	data, err = json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	var decodedReq StartInstanceRequest
	if err := json.Unmarshal(data, &decodedReq); err != nil {
		t.Fatalf("unmarshal request: %v", err)
	}
	if decodedReq.World == nil || decodedReq.World.OnlineMode == nil || !*decodedReq.World.OnlineMode {
		t.Fatalf("decoded request = %+v", decodedReq)
	}
}
