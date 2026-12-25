package api

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestConsoleRoutePaths(t *testing.T) {
	if got := InstanceActionPath("paper-1", InstanceExecAction); got != "/api/v1/instances/paper-1/exec" {
		t.Fatalf("exec path = %q", got)
	}
	if got := InstanceActionPath("paper-1", InstanceLogsAction); got != "/api/v1/instances/paper-1/logs" {
		t.Fatalf("logs path = %q", got)
	}
	if DiagnosticsParsePath != "/api/v1/diagnostics/parse" {
		t.Fatalf("parse path = %q", DiagnosticsParsePath)
	}
}

func TestExecRequestDecodesTransportAndTimeout(t *testing.T) {
	var req ExecRequest
	if err := json.Unmarshal([]byte(`{"command":"tick step 5","transport":"msmp","timeout":"3s"}`), &req); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if req.Command != "tick step 5" || req.Transport != TransportMSMP || req.Timeout != "3s" {
		t.Fatalf("request = %+v", req)
	}
}

func TestLogsResponseCarriesCompactDiagnostics(t *testing.T) {
	resp := LogsResponse{
		Instance:   "paper-1",
		RawLogPath: "/work/paper-1/logs/console.log",
		Diagnostics: []Diagnostic{{
			Kind:      "java-stacktrace",
			Severity:  "error",
			Summary:   "java.lang.IllegalStateException: boom",
			File:      "TickHandler.java",
			Line:      42,
			Frames:    []DiagnosticFrame{{Class: "com.example.TickHandler", Method: "run", File: "TickHandler.java", Line: 42}},
			Count:     2,
			FirstLine: 7,
		}},
		TotalDiagnostics: 2,
		Truncated:        true,
	}
	raw, err := json.Marshal(resp)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	body := string(raw)
	for _, want := range []string{`"rawLogPath"`, `"diagnostics"`, `"totalDiagnostics"`, `"truncated"`, `"line":42`} {
		if !strings.Contains(body, want) {
			t.Fatalf("encoded logs response %s misses %s", body, want)
		}
	}
	// Raw tail lines stay out of the default payload.
	if strings.Contains(body, `"tail"`) {
		t.Fatalf("encoded logs response carries a tail: %s", body)
	}
}

func TestDiagnosticsParseResponseRoundTrip(t *testing.T) {
	raw, err := json.Marshal(DiagnosticsParseResponse{
		SourcePath: "/work/build.log",
		Diagnostics: []Diagnostic{{
			Kind:     "cargo-compile",
			Severity: "error",
			Summary:  "mismatched types",
			File:     "src/main.rs",
			Line:     42,
			Column:   13,
			Count:    1,
		}},
		TotalDiagnostics: 1,
		TotalLines:       4,
		Truncated:        false,
	})
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	var decoded DiagnosticsParseResponse
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if decoded.SourcePath != "/work/build.log" || len(decoded.Diagnostics) != 1 {
		t.Fatalf("decoded = %+v", decoded)
	}
	diag := decoded.Diagnostics[0]
	if diag.Kind != "cargo-compile" || diag.File != "src/main.rs" || diag.Line != 42 || diag.Column != 13 {
		t.Fatalf("diagnostic = %+v", diag)
	}
}
