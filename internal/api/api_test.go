package api

import (
	"encoding/json"
	"testing"
)

func TestHealthResponseFieldNames(t *testing.T) {
	payload, err := json.Marshal(HealthResponse{
		Status:        StatusOK,
		Version:       "1.0.0",
		GoVersion:     "go1.27.1",
		OS:            "linux",
		Arch:          "arm64",
		UptimeSeconds: 7,
		Mounts: Mounts{
			Cache: MountStatus{Path: "/cache", Exists: true, Writable: true},
			Work:  MountStatus{Path: "/work", Exists: true, Writable: true, IsTmpfs: true},
		},
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	var got map[string]any
	if err := json.Unmarshal(payload, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	for _, key := range []string{"status", "version", "goVersion", "os", "arch", "uptimeSeconds", "mounts"} {
		if _, ok := got[key]; !ok {
			t.Fatalf("missing key %q in %s", key, payload)
		}
	}
	mounts := got["mounts"].(map[string]any)
	for _, section := range []string{"cache", "work"} {
		entry, ok := mounts[section].(map[string]any)
		if !ok {
			t.Fatalf("missing mount section %q in %s", section, payload)
		}
		for _, key := range []string{"path", "exists", "writable", "isTmpfs"} {
			if _, ok := entry[key]; !ok {
				t.Fatalf("missing key %q in mount %q", key, section)
			}
		}
	}
}

func TestInfoAndErrorFieldNames(t *testing.T) {
	infoPayload, err := json.Marshal(InfoResponse{
		Version:   "1.0.0",
		GoVersion: "go1.27.1",
		OS:        "linux",
		Arch:      "amd64",
		Addr:      ":7777",
		CacheDir:  "/cache",
		WorkDir:   "/work",
		StartedAt: "2026-01-01T00:00:00Z",
	})
	if err != nil {
		t.Fatalf("marshal info: %v", err)
	}
	var info map[string]any
	if err := json.Unmarshal(infoPayload, &info); err != nil {
		t.Fatalf("unmarshal info: %v", err)
	}
	for _, key := range []string{"version", "goVersion", "os", "arch", "addr", "cacheDir", "workDir", "startedAt"} {
		if _, ok := info[key]; !ok {
			t.Fatalf("missing key %q in %s", key, infoPayload)
		}
	}

	errPayload, err := json.Marshal(ErrorResponse{Code: "bad_request", Message: "nope"})
	if err != nil {
		t.Fatalf("marshal error: %v", err)
	}
	var errResp map[string]any
	if err := json.Unmarshal(errPayload, &errResp); err != nil {
		t.Fatalf("unmarshal error: %v", err)
	}
	for _, key := range []string{"code", "message"} {
		if _, ok := errResp[key]; !ok {
			t.Fatalf("missing key %q in %s", key, errPayload)
		}
	}
}

func TestRouteConstants(t *testing.T) {
	if HealthPath != "/healthz" || InfoPath != "/api/v1/info" {
		t.Fatalf("unexpected routes: %q %q", HealthPath, InfoPath)
	}
	if StatusOK != "ok" || StatusDegraded != "degraded" {
		t.Fatalf("unexpected statuses: %q %q", StatusOK, StatusDegraded)
	}
}
